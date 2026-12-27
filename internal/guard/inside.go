package guard

import (
	"path/filepath"

	"gemfingers/internal/pathid"
)

// SensitiveInside returns a check for paths relative to workspace: does this
// path belong to a credential place? The credential places are looked up once,
// so the check is cheap enough for every file of a project.
func SensitiveInside(workspace string) func(rel string) bool {
	workspace = pathid.Canonical(workspace)
	var roots []string
	for _, root := range sensitiveRoots() {
		if pathid.MaybeSame(root, workspace) || pathid.MaybeWithin(root, workspace) || pathid.MaybeWithin(workspace, root) {
			roots = append(roots, root)
		}
	}
	return func(rel string) bool {
		for _, root := range roots {
			path := filepath.Join(workspace, filepath.FromSlash(rel))
			if pathid.MaybeSame(path, root) || pathid.MaybeWithin(path, root) {
				return true
			}
		}
		return false
	}
}
