package runtime

import (
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"

	"gemfingers/internal/config"
)

func TestCommandEnvIsAnAllowlist(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "TOP_SECRET")
	t.Setenv("DATABASE_URL", "TOP_SECRET")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/agent.sock")
	t.Setenv("LANG", "en_US.UTF-8")
	t.Setenv("HOME", "/home/me")
	t.Setenv("USERPROFILE", "/home/me") // The same on Windows.

	env := commandEnv("/work", config.Policy{}, map[string]string{"HOME": "/private"})
	for _, want := range []string{"PWD=/work", "LANG=en_US.UTF-8", "HOME=/private", "PAGER=cat"} {
		if !slices.Contains(env, want) {
			t.Fatalf("%s is missing: %v", want, env)
		}
	}
	for _, name := range []string{"OPENAI_API_KEY", "DATABASE_URL", "SSH_AUTH_SOCK"} {
		if envHasKey(env, name) {
			t.Fatalf("%s must not reach a command: %v", name, env)
		}
	}
	env = commandEnv("/work", config.Policy{PassEnv: []string{"DATABASE_URL"}, AllowSSH: true}, nil)
	if !envHasKey(env, "DATABASE_URL") || !envHasKey(env, "SSH_AUTH_SOCK") || envHasKey(env, "OPENAI_API_KEY") {
		t.Fatalf("the policy decides about more variables: %v", env)
	}
}

func TestToolchainDirsLeaveOutPrivateFolders(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("commands have no sandbox on Windows")
	}
	home := Canonical(t.TempDir())
	for _, tool := range toolchains {
		if tool.env != "" {
			t.Setenv(tool.env, "")
		}
	}
	for _, dir := range []string{".nvm", ".cargo/bin", ".cargo/registry", ".local/bin", ".local/share/keyrings", "sdk/go/bin", "sdk/go/pkg/tool", "app/bin", "app/lib", "app/data"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, "sdk/go/VERSION"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	in := func(names ...string) (out []string) {
		for _, name := range names {
			out = append(out, filepath.Join(home, name))
		}
		return out
	}
	path := append(in(".cargo/bin", ".local/bin", "sdk/go/bin", "app/bin", "missing/bin", ""), "relative/bin", "/")
	env, readable := toolchainDirs(home, strings.Join(path, string(os.PathListSeparator)))
	want := in(".cargo/bin", ".local/bin", ".nvm", "app/bin", "app/lib", "sdk/go", "sdk/go/bin")
	if !slices.Equal(readable, want) {
		t.Fatalf("readable:\n got %q\nwant %q", readable, want)
	}
	if len(env) != 1 || env["NVM_DIR"] != filepath.Join(home, ".nvm") {
		t.Fatalf("unexpected variables: %v", env)
	}
}

func envHasKey(env []string, key string) bool {
	return slices.ContainsFunc(env, func(kv string) bool { return len(kv) > len(key) && kv[:len(key)+1] == key+"=" })
}
