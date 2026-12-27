package runtime

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gemfingers/internal/config"
)

// BuildCache is the folder of this workspace that the Go compiler of commands
// fills. It is empty without a sandbox: then they use the owner's own folder.
func (rt *Runtime) BuildCache() string {
	if !rt.SandboxActive() {
		return ""
	}
	return filepath.Join(Canonical(config.Dir()), "cache", cacheName(rt.Workspace), cacheVariables["GOCACHE"])
}

// programFolders are the folders on the PATH of commands without those in the
// workspace, where a command can put a program with any name.
func (rt *Runtime) programFolders() []string {
	var out []string
	workspace := Canonical(rt.Workspace)
	for _, dir := range filepath.SplitList(mergeEnvPath(os.Getenv("PATH"))) {
		if real := Canonical(dir); filepath.IsAbs(dir) && real != workspace && !Within(real, workspace) {
			out = append(out, dir)
		}
	}
	return out
}

// FindProgram returns the full path of a program, or "".
func (rt *Runtime) FindProgram(name string) string {
	for _, dir := range rt.programFolders() {
		if path := filepath.Join(dir, name); isExecutableFile(path) {
			return path
		}
	}
	return ""
}

// NewestPython returns the Python 3 with the highest version, or "". The plain
// python3 of macOS is often much older than the one that the owner installed.
func (rt *Runtime) NewestPython() string {
	best, found := -1, ""
	for _, dir := range rt.programFolders() {
		list, _ := os.ReadDir(dir)
		for _, item := range list {
			minor, ok := strings.CutPrefix(item.Name(), "python3.")
			if n, err := strconv.Atoi(minor); ok && err == nil && n > best {
				if path := filepath.Join(dir, item.Name()); isExecutableFile(path) {
					best, found = n, path
				}
			}
		}
	}
	if found == "" {
		return rt.FindProgram("python3")
	}
	return found
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
}
