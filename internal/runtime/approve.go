package runtime

import (
	"cmp"
	"context"

	"gemfingers/internal/guard"
	"gemfingers/internal/toolerr"
)

// question is what is still open before the checkpoint: a reason that asks in any
// case, and what the command takes away.
type question struct {
	reason string
	loss   guard.Loss
}

// approveOrLater is approveCommand for a whole command line. When the command takes
// something away, approveLater asks after the checkpoint, also for the other reason:
// the owner reads both in one question.
func approveOrLater(ctx context.Context, rt *Runtime, session *Session, command string, confirm bool) (approval Approval, later question, err error) {
	required, where := rt.WebApproval()
	if rt.Yolo() || !required {
		approval, err = approveCommand(rt, session, command, confirm)
		return approval, later, err
	}
	reason, loss := guard.Judge(command, rt.Workspace, rt.SandboxHome())
	switch {
	case loss.Empty():
	case rt.uncovered() != nil:
		return approval, question{reason, loss}, nil
	case reason == "":
		reason = "it can delete files, and this server has no checkpoints"
	}
	approval, err = askOwner(ctx, rt, session, command, reason, where)
	return approval, later, err
}

// approveLater asks for the reason that was there before the checkpoint, and when no
// checkpoint can bring back what the command takes away.
func approveLater(ctx context.Context, rt *Runtime, session *Session, command string, later question) (Approval, error) {
	reason, lost := later.reason, ""
	if uncovered := rt.uncovered(); uncovered != nil && !later.loss.Empty() {
		lost = uncovered(later.loss)
	}
	if reason != "" && lost != "" {
		reason += ", and "
	}
	_, where := rt.WebApproval()
	return askOwner(ctx, rt, session, command, reason+lost, where)
}

func (rt *Runtime) uncovered() func(guard.Loss) string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.hooks.Uncovered
}

// askOwner uses up the approval of a command, or asks for one. Without a reason
// there is no question. An approval for another reason does not count: the command
// would now take away something that the owner did not read about.
func askOwner(ctx context.Context, rt *Runtime, session *Session, command, reason, where string) (Approval, error) {
	if reason == "" {
		return Approval{}, nil
	}
	if approval, ok := rt.useApproval(ctx, session.ID, KindCommand, command, reason); ok {
		return approval, nil
	}
	if err := rt.denial(session.ID, KindCommand, command); err != nil {
		return Approval{}, err
	}
	if where == "" {
		where = "/web"
	}
	approval, err := rt.request(ctx, session.ID, KindCommand, command, reason)
	if err != nil {
		return Approval{}, err
	}
	return Approval{}, rt.needsOwner(approval.ID, where, "command", "this command ("+reason+")",
		"Refused a destructive command ("+reason+"). Only the owner can allow it; Confirm has no effect here.", " Command: "+command)
}

// maxFileText is the longest change that the owner can be expected to read.
const maxFileText = 20_000

// ApproveFile asks the owner before a file tool changes a file that starts
// programs by itself. text is the whole change, and the approval is good for
// exactly this text, once. When ctx has ended, nobody gets the result, and an
// approval is not used. After the checkpoint, the tool calls FileStarts.
func (rt *Runtime) ApproveFile(ctx context.Context, sessionID, name, text string) (Approval, error) {
	required, where := rt.WebApproval()
	if rt.Yolo() || !required {
		return Approval{}, nil
	}
	if len(text) > maxFileText {
		return Approval{}, toolerr.Newf("Refused to change %s. This file starts programs by itself, so the owner must read the whole change, and this one has more than %d bytes. Make it shorter.", name, maxFileText)
	}
	if err := ctx.Err(); err != nil {
		return Approval{}, err
	}
	reason := "a change of " + name + ", which starts programs by itself"
	if approval, ok := rt.useApproval(ctx, sessionID, KindFile, text, reason); ok {
		rt.noteRun(ctx, nil, true)
		return approval, nil
	}
	if err := rt.denial(sessionID, KindFile, text); err != nil {
		return Approval{}, err
	}
	if where == "" {
		where = "/web"
	}
	item, err := rt.request(ctx, sessionID, KindFile, text, reason)
	if err != nil {
		return Approval{}, err
	}
	return Approval{}, rt.needsOwner(item.ID, where, "call", "the change of "+name,
		"Refused to change "+name+", because this file starts programs by itself, outside the sandbox. Only the owner can allow it.", "")
}

// FileStarts is the last look before a tool changes a file, because the checkpoint can
// take seconds. saved is the error of the checkpoint, and ask is the question for the
// owner. When less was allowed since he approved, he is asked again. When nothing
// changes, his approval stays good for the same call.
func (rt *Runtime) FileStarts(ctx context.Context, tool string, approval Approval, saved error, ask func() (Approval, error)) error {
	err := cmp.Or(saved, ctx.Err(), rt.Gone(ctx))
	if err == nil && rt.fell(approval) {
		if err = rt.MayUse(tool); err == nil {
			_, err = ask()
		}
	}
	if err != nil {
		rt.giveBack(ctx, approval, tool)
	}
	return err
}
