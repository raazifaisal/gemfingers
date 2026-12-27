package tools

import (
	"context"
	"path/filepath"

	"gemfingers/internal/guard"
	"gemfingers/internal/runtime"
)

// askStarter lets the owner decide about a change of a file that starts programs
// by itself, such as .envrc. text is the whole change.
func askStarter(ctx context.Context, rt *runtime.Runtime, sessionID, path string, text func() string) (runtime.Approval, error) {
	rel, err := filepath.Rel(rt.Root(), path)
	if err != nil || !guard.StartsPrograms(rel) {
		return runtime.Approval{}, err
	}
	return rt.ApproveFile(ctx, sessionID, rel, rel+"\n"+text())
}

func (in WriteFileIn) forOwner() string {
	what := "write_file, the whole new file:\n"
	if in.Append {
		what = "write_file, added at the end:\n"
	}
	return what + in.Content
}

func (in EditFileIn) forOwner() string {
	what := "edit_file, one place"
	if in.ReplaceAll {
		what = "edit_file, every place"
	}
	return what + " with this text:\n" + in.Target + "\ngets this text:\n" + in.Replacement
}
