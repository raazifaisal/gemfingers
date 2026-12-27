package runtime

import (
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"

	"gemfingers/internal/config"
)

// inheritedEnv names every variable that a command gets from the server's own
// environment. All others stay out, because no rule can tell from a name
// whether a value is a secret. The owner can add names with passEnv.
var inheritedEnv = []string{
	"HOME", "TMPDIR", "LANG", "TZ", "SHELL", "USER", "LOGNAME",
	// Where toolchains are. None of these holds a secret.
	"JAVA_HOME", "GOROOT", "GOTOOLCHAIN", "SDKROOT", "DEVELOPER_DIR", "ANDROID_HOME", "HOMEBREW_PREFIX",
	// Windows programs do not start without these.
	"SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "COMSPEC", "PATHEXT", "TEMP", "TMP", "OS", "USERPROFILE", "USERNAME",
	"USERDOMAIN", "COMPUTERNAME", "HOMEDRIVE", "HOMEPATH", "APPDATA", "LOCALAPPDATA", "PUBLIC", "PROGRAMDATA",
	"PROGRAMFILES", "PROGRAMFILES(X86)", "PROGRAMW6432", "COMMONPROGRAMFILES", "PSMODULEPATH",
	"NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE",
}

// commandEnv builds the environment of a command. sandbox holds the variables
// that point into the sandbox, and it wins over everything else.
func commandEnv(workspace string, policy config.Policy, sandbox map[string]string) []string {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		name, value, _ := strings.Cut(kv, "=")
		if inheritsEnv(name, policy) {
			env[name] = value
		}
	}
	if path := mergeEnvPath(os.Getenv("PATH")); path != "" {
		env["PATH"] = path
	}
	env["PWD"] = workspace
	env["TERM"] = "dumb"
	env["PAGER"] = "cat"
	env["GIT_PAGER"] = "cat"
	env["COLUMNS"] = "80"
	env["LINES"] = "24"
	for name, value := range sandbox {
		env[name] = value
	}
	out := make([]string, 0, len(env))
	for name, value := range env {
		out = append(out, name+"="+value)
	}
	slices.Sort(out)
	return out
}

func inheritsEnv(name string, policy config.Policy) bool {
	if goruntime.GOOS == "windows" {
		name = strings.ToUpper(name)
	}
	return slices.Contains(inheritedEnv, name) || strings.HasPrefix(name, "LC_") ||
		slices.Contains(policy.PassEnv, name) || (policy.AllowSSH && name == "SSH_AUTH_SOCK")
}

// toolchains live in the home folder. Their programs look for them there, so a
// command with a private home needs the variable, and the folder stays readable.
var toolchains = []struct{ env, rel string }{
	{"RUSTUP_HOME", ".rustup"},
	{"NVM_DIR", ".nvm"},
	{"PYENV_ROOT", ".pyenv"},
	{"RBENV_ROOT", ".rbenv"},
	{"VOLTA_HOME", ".volta"},
	{"ASDF_DATA_DIR", ".asdf"},
	{"SDKMAN_DIR", ".sdkman"},
	{"MISE_DATA_DIR", ".local/share/mise"},
	{"UV_PYTHON_INSTALL_DIR", ".local/share/uv/python"},
	{"", ".local/share/uv/tools"},
	{"", ".local/share/pipx"},
	{"", ".local/pipx"},
	{"", ".local/share/fnm"},
}

// toolchainDirs returns the toolchain folders that exist, by variable name, and
// all folders that must be readable so that the programs on path can run.
func toolchainDirs(home, path string) (env map[string]string, readable []string) {
	env = map[string]string{}
	for _, tool := range toolchains {
		dir := os.Getenv(tool.env)
		if dir == "" {
			dir = filepath.Join(home, filepath.FromSlash(tool.rel))
		}
		if !isDir(dir) || holdsHome(dir, home) {
			continue
		}
		readable = append(readable, Canonical(dir))
		if tool.env != "" {
			env[tool.env] = dir
		}
	}
	for _, entry := range filepath.SplitList(path) {
		dir := Canonical(entry)
		if !filepath.IsAbs(entry) || !isDir(dir) || holdsHome(dir, home) {
			continue
		}
		readable = append(readable, dir)
		prefix := filepath.Dir(dir)
		if filepath.Base(dir) != "bin" || holdsHome(prefix, home) || SamePath(prefix, Canonical(filepath.Join(home, ".local"))) {
			continue
		}
		if isFile(filepath.Join(prefix, "VERSION")) && isDir(filepath.Join(prefix, "pkg", "tool")) {
			readable = append(readable, prefix) // A Go toolchain.
			continue
		}
		// Only the parts that programs load, because some apps keep private data next to their bin folder.
		for _, part := range []string{"lib", "libexec", "include", "share", "ssl"} {
			if sub := filepath.Join(prefix, part); isDir(sub) {
				readable = append(readable, sub)
			}
		}
	}
	slices.Sort(readable)
	return env, slices.Compact(readable)
}

// holdsHome reports whether dir is the home folder or contains it.
func holdsHome(dir, home string) bool {
	dir, home = Canonical(dir), Canonical(home)
	return dir == home || Within(home, dir)
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
