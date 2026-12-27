package runtime

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gemfingers/internal/config"
)

type bwrapMaskKind int

const (
	maskNone bwrapMaskKind = iota
	maskDir
	maskFile
	maskReadOnly // readable bind of the same path; writes fail
)

type bwrapMask struct {
	path string
	kind bwrapMaskKind
}

// linuxServices are sockets of programs that can act outside the sandbox:
// container engines, and the session bus, which can start programs.
var linuxServices = []string{"/run/user", "/run/dbus", "/run/docker.sock", "/run/podman", "/run/containerd"}

func collectBwrapMasks(workspace string, denyPaths []string, statFn func(string) (os.FileInfo, error)) []bwrapMask {
	ws := Canonical(workspace)
	if statFn == nil {
		statFn = os.Stat
	}
	var out []bwrapMask
	seen := map[string]struct{}{}
	addCandidate := func(raw string) {
		p := strings.TrimSpace(raw)
		if p == "" {
			return
		}
		for _, cand := range []string{filepath.Clean(p), Canonical(p)} {
			if cand == "" || cand == "/" {
				continue
			}
			if _, ok := seen[cand]; ok {
				continue
			}
			seen[cand] = struct{}{}
			if cand == ws || Within(ws, cand) {
				continue
			}
			info, err := statFn(cand)
			if err != nil {
				continue
			}
			if info.IsDir() {
				out = append(out, bwrapMask{path: cand, kind: maskDir})
			} else {
				out = append(out, bwrapMask{path: cand, kind: maskFile})
			}
		}
	}
	for _, p := range denyPaths {
		addCandidate(p)
	}
	return out
}

// collectBwrapReadOnly returns read-only binds for paths that stay readable.
// Missing paths, "/", the workspace itself, and folders above it are skipped.
func collectBwrapReadOnly(workspace string, paths []string, statFn func(string) (os.FileInfo, error)) []bwrapMask {
	if statFn == nil {
		statFn = os.Stat
	}
	ws := Canonical(workspace)
	var out []bwrapMask
	for _, raw := range paths {
		path := Canonical(raw)
		if path == "/" || path == ws || Within(ws, path) {
			continue
		}
		if _, err := statFn(path); err == nil {
			out = append(out, bwrapMask{path: path, kind: maskReadOnly})
		}
	}
	return out
}

// bwrapMasks lists what is covered or reopened. Later entries win.
func bwrapMasks(box sandbox) []bwrapMask {
	masks := collectBwrapReadOnly(box.workspace, box.readable, os.Stat)
	masks = append(masks, collectBwrapMasks(box.workspace, slices.Concat(box.credentialPaths(), linuxServices), os.Stat)...)
	readOnly := box.readOnly
	if box.policy.AllowSSH {
		readOnly = slices.Concat(readOnly, safeSSHFiles(box.home))
		if agent := os.Getenv("SSH_AUTH_SOCK"); agent != "" {
			readOnly = append(readOnly, agent)
		}
	}
	// A bind cannot protect a hooks folder that does not exist yet.
	readOnly = append(readOnly, filepath.Join(box.workspace, ".git", "hooks"))
	masks = append(masks, collectBwrapReadOnly(box.workspace, readOnly, os.Stat)...)
	return append(masks, collectBwrapMasks(box.workspace, box.denied, os.Stat)...)
}

func buildBwrapArgs(box sandbox, masks []bwrapMask, cmdPath string, cmdArgs []string) []string {
	ws := Canonical(box.workspace)
	args := []string{
		"--ro-bind", "/", "/",
		"--dev", "/dev",
		"--proc", "/proc",
		"--tmpfs", "/tmp",
	}
	if box.policy.Network != config.NetworkOpen {
		args = append(args, "--unshare-net")
	}
	args = append(args, wslBwrapArgs(nil)...)
	// Cover the real home before the workspace bind so a workspace inside
	// the home (or under /mnt on WSL) is mounted back on top and stays usable.
	hiddenHome := ""
	if !box.policy.ShowHome {
		hiddenHome = bwrapHiddenHome(ws, box.home)
	}
	if hiddenHome != "" && !homeCoveredByWSLMnt(hiddenHome) {
		args = append(args, "--tmpfs", hiddenHome)
	}
	var reopened []string
	for _, m := range masks {
		if m.kind == maskReadOnly {
			reopened = append(reopened, m.path)
		}
	}
	covered := func(path string) bool {
		return hiddenHome != "" && coveredByHiddenHome(path, hiddenHome, ws) &&
			!slices.ContainsFunc(reopened, func(dir string) bool { return Within(path, dir) })
	}
	bind := "--bind"
	if box.look {
		bind = "--ro-bind"
	}
	args = append(args, bind, ws, ws)
	for _, m := range masks {
		switch {
		case m.kind == maskReadOnly:
			args = append(args, "--ro-bind", m.path, m.path)
		case covered(m.path):
			// Already empty.
		case m.kind == maskDir:
			args = append(args, "--tmpfs", m.path)
		case m.kind == maskFile:
			args = append(args, "--ro-bind", "/dev/null", m.path)
		}
	}
	// After the masks, because these folders are inside the masked data folder.
	for _, dir := range []string{box.dirs.home, box.dirs.tmp, box.dirs.cache} {
		args = append(args, "--bind", dir, dir)
	}
	args = append(args, "--chdir", ws, "--die-with-parent", "--", cmdPath)
	return append(args, cmdArgs...)
}
