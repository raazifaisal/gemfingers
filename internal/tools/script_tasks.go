package tools

import (
	"context"
	"strings"

	"gemfingers/internal/codemode"
	"gemfingers/internal/runtime"
	"gemfingers/internal/toolerr"
)

// manageAny is ManageContext for commands and for the scripts of execute. A call
// from inside a script does not come here, because a script that waits for itself
// would wait until its time is over.
func manageAny(ctx context.Context, rt *runtime.Runtime, mgr *codemode.Manager, sessionID string, in ManageIn) (string, error) {
	if in.Action == "list" {
		text, err := ManageContext(ctx, rt, sessionID, in)
		scripts := strings.Join(mgr.List(rt, sessionID), "\n")
		switch {
		case err != nil || scripts == "":
			return text, err
		case text == runtime.NoTasks:
			return scripts, nil
		}
		return text + "\n" + scripts, nil
	}
	if in.TaskID == nil || !mgr.Has(rt, sessionID, *in.TaskID) {
		return ManageContext(ctx, rt, sessionID, in)
	}
	switch in.Action {
	case "status":
		return mgr.PollContextFor(ctx, rt, sessionID, *in.TaskID, rt.HoldMs)
	case "output": // What there is now. It is short, so there are no pages.
		return mgr.PollContextFor(ctx, rt, sessionID, *in.TaskID, 0)
	case "kill":
		return mgr.CancelFor(rt, sessionID, *in.TaskID)
	}
	return "", toolerr.Newf("%s is a script of execute. Use status, output, or kill for it. A script takes no input.", *in.TaskID)
}
