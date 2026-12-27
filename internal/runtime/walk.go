package runtime

import (
	"errors"

	"gemfingers/internal/guard"
)

var errNotAllowed = errors.New("path is not allowed")

// WalkFilter gives the same answer as EnsureAllowed for each path of one
// directory walk: the canonical path, or an error. It reads the workspace and
// the credential list once, because doing that for every file made a search of
// 10,000 files take four seconds.
func (rt *Runtime) WalkFilter() func(path string) (string, error) {
	if err := rt.workspaceProblem(); err != nil {
		return func(string) (string, error) { return "", err }
	}
	credentials, root := guard.NewChecker(), rt.Root()
	return func(path string) (string, error) {
		cleaned := Canonical(path)
		if credentials.Sensitive(cleaned, path) || (!SamePath(cleaned, root) && !Within(cleaned, root)) {
			return "", errNotAllowed
		}
		return cleaned, nil
	}
}
