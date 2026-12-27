package runtime

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"slices"
	"strings"

	"gemfingers/internal/pathid"
)

const maxProjectedConfigBytes = 256 * 1024

var (
	safeSSHFileNames  = []string{"config", "known_hosts", "known_hosts2"}
	personalHomeDirs  = []string{"Documents", "Desktop", "Downloads"}
	personalHomeFiles = []string{".zsh_history", ".bash_history", ".python_history"}
)

// sandboxDirs are the folders that a sandboxed command can write to besides the
// workspace. They are inside the data folder of this server, so commands never
// need the temporary folders that other programs share.
type sandboxDirs struct {
	root  string // One folder for each server run. It goes away when the server stops.
	home  string // $HOME
	tmp   string // $TMPDIR
	bin   string // Programs of ours that commands find first and can only read. Empty except on macOS.
	cache string // Package caches. They stay, one folder for each workspace.
	lock  *os.File
	look  *sandboxDirs // The folders of commands in the level look, once there was one.
}

// nohupScript replaces /usr/bin/nohup, which stops in the sandbox: it asks launchd
// to move it to another session, and that needs the right to read the process
// information of all programs. Commands have no terminal, so nothing else of it is
// necessary.
const nohupScript = "#!/bin/sh\ntrap '' HUP\nexec \"$@\"\n"

// prepareSandboxDirs makes the folders and cleans up after servers that did not
// stop cleanly. A server holds a lock on its folder for as long as it
// runs, so the folder of a live server is never removed.
func prepareSandboxDirs(dataDir, workspace, realHome string) (*sandboxDirs, error) {
	runs := filepath.Join(dataDir, "run")
	if err := os.MkdirAll(runs, 0o700); err != nil {
		return nil, err
	}
	turn, err := lockFile(filepath.Join(runs, "lock"), true)
	if err != nil {
		return nil, err
	}
	defer turn.Close()
	if err := endStaleRuns(runs); err != nil {
		fmt.Fprintln(os.Stderr, "WARNING: "+err.Error())
	}

	root, err := os.MkdirTemp(runs, "")
	if err != nil {
		return nil, err
	}
	d := &sandboxDirs{root: Canonical(root)}
	if d.lock, err = lockFile(filepath.Join(d.root, "lock"), false); err != nil {
		return nil, err
	}
	d.home = filepath.Join(d.root, "home")
	d.tmp = filepath.Join(d.root, "tmp")
	d.cache = filepath.Join(Canonical(dataDir), "cache", cacheName(workspace))
	dirs := []string{d.home, d.tmp}
	if goruntime.GOOS == "darwin" {
		d.bin = filepath.Join(d.root, "bin")
		dirs = append(dirs, d.bin)
	}
	if err := d.make(dirs...); err != nil {
		d.remove()
		return nil, err
	}
	if d.bin != "" {
		if err := os.WriteFile(filepath.Join(d.bin, "nohup"), []byte(nohupScript), 0o700); err != nil {
			d.remove()
			return nil, err
		}
	}
	projectGitConfig(realHome, d.home)
	return d, nil
}

// make makes these folders and those of the caches.
func (d *sandboxDirs) make(dirs ...string) error {
	for _, name := range cacheVariables {
		dirs = append(dirs, filepath.Join(d.cache, name))
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	return nil
}

func (d *sandboxDirs) remove() {
	if d == nil {
		return
	}
	removeTree(d.root)
	_ = d.lock.Close()
}

// removeTree also removes folders without write permission, such as the ones
// that Go makes for modules.
func removeTree(root string) {
	if os.RemoveAll(root) == nil {
		return
	}
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})
	_ = os.RemoveAll(root)
}

func cacheName(workspace string) string {
	sum := sha256.Sum256([]byte(pathid.Key(Canonical(workspace))))
	return hex.EncodeToString(sum[:8])
}

// cacheVariables name the caches that package managers fill, and their folders.
var cacheVariables = map[string]string{
	"GOCACHE":          "go-build",
	"GOMODCACHE":       "go-mod",
	"CARGO_HOME":       "cargo",
	"npm_config_cache": "npm",
	"PIP_CACHE_DIR":    "pip",
	"UV_CACHE_DIR":     "uv",
}

// env points programs at the private folders.
func (d *sandboxDirs) env() map[string]string {
	env := map[string]string{
		"HOME":            d.home,
		"TMPDIR":          d.tmp,
		"TMPPREFIX":       filepath.Join(d.tmp, "zsh"), // zsh writes here documents to /tmp without it.
		"XDG_CONFIG_HOME": filepath.Join(d.home, ".config"),
		"XDG_DATA_HOME":   filepath.Join(d.home, ".local", "share"),
		"XDG_STATE_HOME":  filepath.Join(d.home, ".local", "state"),
		"XDG_CACHE_HOME":  d.cache,
		// Git copies its template into each new repository, and that includes
		// hooks, which commands may not write. An empty name means no template.
		"GIT_TEMPLATE_DIR": "",

		// npm looks for its own updates on every run, and the proxy would report that.
		"npm_config_update_notifier": "false",
	}
	if goruntime.GOOS == "darwin" {
		// The file watch service of macOS shows the names of all files on the
		// disk, so commands go without it, and these watchers must poll.
		env["CHOKIDAR_USEPOLLING"], env["CHOKIDAR_INTERVAL"], env["WATCHPACK_POLLING"] = "1", "1000", "1000"
		// uvicorn --reload. Without the first, it sees no changes and gives no
		// error. Without the second, it reads the whole tree three times a second.
		env["WATCHFILES_FORCE_POLLING"], env["WATCHFILES_POLL_DELAY_MS"] = "1", "1000"
	}
	for variable, name := range cacheVariables {
		env[variable] = filepath.Join(d.cache, name)
	}
	return env
}

// safeGitSections are the parts of a git config that hold no secrets and need
// no keys. [url] and [http] can hold tokens. [credential], [gpg], and [commit]
// can name programs and keys that commands do not have.
var (
	safeGitSections = []string{
		"user", "init", "core", "alias", "advice", "color", "diff", "merge", "pull", "push", "fetch",
		"rebase", "rerere", "status", "log", "branch",
	}
	gitSection = regexp.MustCompile(`^\s*\[\s*([A-Za-z0-9-]+)`)
)

// projectGitConfig gives commands the harmless part of the owner's git setup.
func projectGitConfig(realHome, home string) {
	if strings.TrimSpace(realHome) == "" {
		return
	}
	for _, rel := range []string{".gitconfig", ".gitignore_global", ".config/git/config", ".config/git/ignore", ".config/git/attributes"} {
		source := filepath.Join(realHome, filepath.FromSlash(rel))
		info, err := os.Stat(source)
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxProjectedConfigBytes {
			continue
		}
		data, err := os.ReadFile(source)
		if err != nil {
			continue
		}
		if strings.HasSuffix(rel, "config") {
			data = safeGitConfig(data)
		}
		target := filepath.Join(home, filepath.FromSlash(rel))
		if os.MkdirAll(filepath.Dir(target), 0o700) == nil {
			_ = os.WriteFile(target, data, 0o600)
		}
	}
}

func safeGitConfig(data []byte) []byte {
	var out bytes.Buffer
	keep := false
	lines := bufio.NewScanner(bytes.NewReader(data))
	lines.Buffer(nil, maxProjectedConfigBytes+1)
	for lines.Scan() {
		if match := gitSection.FindStringSubmatch(lines.Text()); match != nil {
			keep = slices.Contains(safeGitSections, strings.ToLower(match[1]))
		}
		if keep {
			out.Write(lines.Bytes())
			out.WriteByte('\n')
		}
	}
	return out.Bytes()
}

// safeSSHFiles are the files in ~/.ssh that hold no key.
func safeSSHFiles(home string) []string {
	var out []string
	for _, name := range safeSSHFileNames {
		if path := filepath.Join(home, ".ssh", name); isFile(path) {
			out = append(out, Canonical(path))
		}
	}
	return out
}

// personalPaths are the folders and files that stay closed even when the owner
// shows the home folder to commands.
func personalPaths(home string) []string {
	var out []string
	for _, rel := range slices.Concat(personalHomeDirs, personalHomeFiles) {
		out = append(out, filepath.Join(home, rel))
	}
	return out
}

func normalizeReadOnlyPaths(paths []string) []string {
	home, _ := os.UserHomeDir()
	var out []string
	seen := map[string]struct{}{}
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if p == "~" && home != "" {
			p = home
		} else if strings.HasPrefix(p, "~/") && home != "" {
			p = filepath.Join(home, p[2:])
		}
		if !filepath.IsAbs(p) {
			if abs, err := filepath.Abs(p); err == nil {
				p = abs
			}
		}
		clean := filepath.Clean(p)
		if clean == "" || clean == "/" {
			continue
		}
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	return out
}
