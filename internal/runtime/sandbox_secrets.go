package runtime

import (
	"os"
	"strings"
)

// realHomeHidePath is the real home directory to cover. It returns false when covering that directory would also cover the
// workspace: the workspace is the home, or the workspace is an ancestor of
// the home. A workspace nested inside the home still hides, and the caller
// re-exposes the workspace afterwards.
func realHomeHidePath(workspace, realHome string) (string, bool) {
	raw := strings.TrimSpace(realHome)
	if raw == "" || raw == "/" || raw == "." {
		return "", false
	}
	home := Canonical(raw)
	if home == "" || home == "/" || home == "." {
		return "", false
	}
	ws := Canonical(workspace)
	if ws == home || Within(home, ws) {
		return "", false
	}
	return home, true
}

// bwrapHiddenHome is the home directory bubblewrap should treat as covered.
// A home under /mnt on WSL is already covered by the /mnt tmpfs, so it is
// returned without a second tmpfs. Other homes are returned only when the
// directory exists, because --tmpfs on a missing path fails the command.
func bwrapHiddenHome(workspace, realHome string) string {
	home, ok := realHomeHidePath(workspace, realHome)
	if !ok {
		return ""
	}
	if homeCoveredByWSLMnt(home) {
		return home
	}
	info, err := os.Stat(home)
	if err != nil || !info.IsDir() {
		return ""
	}
	return home
}

func homeCoveredByWSLMnt(home string) bool {
	if home == "" || !isWSL() {
		return false
	}
	return home == "/mnt" || Within(home, "/mnt")
}

// coveredByHiddenHome reports whether path is inside the covered home and
// outside the workspace. Those paths are already empty after the home (or
// WSL /mnt) tmpfs, so a later mask would only recreate the directory name.
func coveredByHiddenHome(path, home, workspace string) bool {
	if home == "" {
		return false
	}
	p := Canonical(path)
	if p == "" || (p != home && !Within(p, home)) {
		return false
	}
	ws := Canonical(workspace)
	if p == ws || Within(p, ws) {
		return false
	}
	return true
}
