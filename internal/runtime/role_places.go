package runtime

import (
	"fmt"
	"path/filepath"

	"gemfingers/internal/pathid"
	"gemfingers/internal/toolerr"
)

// hasPlaces reports whether the role limits where files can change.
func (x *RoleLimits) hasPlaces() bool { return x != nil && len(x.Folders)+len(x.Keep) > 0 }

// rolePlace is the place of a role path on the disk. A link on the way is an
// error: it leads somewhere else, and the owner has read only the name.
func rolePlace(workspace, rel string) (string, error) {
	named := filepath.Join(workspace, filepath.FromSlash(rel))
	path := Canonical(named)
	if !pathid.MaybeSame(path, named) {
		return "", toolerr.Newf("%s in the role is a link, or a link is on the way to it. A role must name the real place.", rel)
	}
	return path, nil
}

// limit adds the places of the role to what a command may write. In Look nothing
// in the workspace can change, so they are not necessary there.
func (box *sandbox) limit(may rights) error {
	if may.level == Look || !may.role.hasPlaces() {
		return nil
	}
	if !sandboxSharesLocalhost {
		return errNoPlaces
	}
	box.role = may.role
	for _, rel := range may.role.Folders {
		path, err := rolePlace(box.workspace, rel)
		if err != nil {
			return err
		}
		box.only = append(box.only, path)
	}
	for _, rel := range may.role.Keep {
		path, err := rolePlace(box.workspace, rel)
		if err != nil {
			return err
		}
		box.keep = append(box.keep, path) // The sandbox ignores letter case and the Unicode form, as the disk does.
	}
	return nil
}

// errNoPlaces: the write rules exist only for the sandbox of macOS.
var errNoPlaces = toolerr.New("a role with \"folders\" or \"do not change\" needs the sandbox of macOS, because without it commands could still change every file")

// above lists the folders between the workspace and these paths.
func (box sandbox) above(paths []string) []string {
	var out []string
	for _, path := range paths {
		for dir := filepath.Dir(path); pathid.Within(dir, box.workspace); dir = filepath.Dir(dir) {
			out = append(out, dir)
		}
	}
	return out
}

func inPlaces(o outcome) bool { return o.box.role != nil }

// rolePlaces explains the "Operation not permitted" of a file.
func rolePlaces(o outcome) string {
	return fmt.Sprintf("The role %q limits where a command can change files (%s). Work inside these limits, or tell the owner what the task needs.", o.box.role.Name, *o.box.role)
}
