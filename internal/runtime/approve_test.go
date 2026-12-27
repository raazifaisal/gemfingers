//go:build unix

package runtime

import (
	"strings"
	"testing"

	"gemfingers/internal/guard"
)

// The two new questions are there for the input of a running shell too.
func TestInputForAShellAsksBeforeAPush(t *testing.T) {
	rt := newTestRuntime(t, 500)
	rt.SetWebApproval(true, "/web")
	rt.SetChangeHooks(ChangeHooks{Uncovered: func(guard.Loss) string { return "" }})
	mustRunFor(t, rt, "mkdir dist; touch a dist/out.js", CommandOptions{WaitMs: 2000})
	s := rt.Session("s1")
	id := taskIDIn(t, mustRunFor(t, rt, "/bin/sh", CommandOptions{NeedsInput: true, WaitMs: 500}))
	for _, input := range []string{"git push\n", "cd x && git push origin main\n", "echo x > .envrc\n", "git reset --hard\n",
		"rm -rf node_modules\n", "rm out.js\n", "rm " + rt.Root() + "/a\n", "git restore .\n", "ls && rm -rf dist\n"} { // Nobody knows the folder of the shell.
		if _, err := ManageTask(rt, s, "send_input", id, &input); err == nil || !strings.Contains(err.Error(), "Approve once") {
			t.Errorf("%q: %v", input, err)
		}
	}
	for _, input := range []string{"y\n", "echo it is fine\n", "cd dist\n", "git status\n"} {
		if _, err := ManageTask(rt, s, "send_input", id, &input); err != nil {
			t.Errorf("%q: %v", input, err)
		}
	}
}

// Without the hook nobody knows what a checkpoint holds.
func TestWithoutCheckpointsALossAsks(t *testing.T) {
	rt := newTestRuntime(t, 500)
	if !rt.SandboxActive() {
		t.Skip("without a sandbox the older rules count")
	}
	rt.SetWebApproval(true, "/web")
	run := func(command string) error {
		_, err := RunCommandWith(t.Context(), rt, rt.Session("s1"), command, CommandOptions{WaitMs: 2000})
		return err
	}
	mustRunFor(t, rt, "touch a b c", CommandOptions{WaitMs: 2000})
	if err := run("rm a"); err == nil || !strings.Contains(err.Error(), "Approve once") {
		t.Errorf("no hook: %v", err)
	}
	asked := guard.Loss{}
	rt.SetChangeHooks(ChangeHooks{Uncovered: func(loss guard.Loss) string {
		asked = loss
		if strings.HasSuffix(loss.Files[0], "/b") {
			return "b is not there"
		}
		return ""
	}})
	if err := run("rm b"); err == nil || !strings.Contains(err.Error(), "b is not there") {
		t.Errorf("not covered: %v", err)
	}
	if err := run("rm c"); err != nil || len(asked.Files) != 1 {
		t.Errorf("covered: %v", err)
	}
	// The owner's yes is good for one run, also when the question came after the checkpoint.
	for _, item := range rt.PendingApprovals() {
		rt.DecideApproval(item.ID, true)
	}
	if err := run("rm b"); err != nil {
		t.Errorf("after the approval: %v", err)
	}
	mustRunFor(t, rt, "touch b", CommandOptions{WaitMs: 2000})
	if err := run("rm b"); err == nil {
		t.Error("one approval was good for two runs")
	}
}
