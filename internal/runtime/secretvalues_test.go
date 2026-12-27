//go:build unix

package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gemfingers/internal/secretfile"
)

const randomValue = "aB3xK9mQ2wE7rT5yU8iO1pL4sD6f"

// withSecrets is a runtime that knows the values of .env and .env.local.
func withSecrets(t *testing.T, env string) *Runtime {
	t.Helper()
	rt := newTestRuntime(t, 10_000)
	if err := os.WriteFile(filepath.Join(rt.Workspace, ".env"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	values := secretfile.For(rt.Workspace)
	values.SetSources(secretfile.Sources{Files: func() []string { return []string{".env", ".env.local"} }})
	rt.SetHide(values.HideBytes)
	return rt
}

// A placeholder in a command would be written where the value belongs. The
// command is refused before the owner is asked and before a checkpoint is made.
func TestAPlaceholderIsNoCommandAndNoInput(t *testing.T) {
	rt := withSecrets(t, "API_KEY="+randomValue+"\n")
	s := rt.Session("s1")
	mustRunFor(t, rt, "cat", CommandOptions{WaitMs: 500, NeedsInput: true})
	id := "s1/task-1"
	defer func() { _, _ = ManageTask(rt, s, "kill", id, nil) }()
	hooks := 0
	rt.SetChangeHooks(ChangeHooks{Before: func(string, string) error { hooks++; return nil }})
	rt.SetWebApproval(true, "/web")
	for _, text := range []string{
		"cat > .env <<'X'\nAPI_KEY=[HIDDEN:API_KEY]\nX", "echo [HIDDEN:API_KEY~2e58f9a1] | sort", "rm -rf . # [HIDDEN:x", `sed -i '' 's/A/\[HIDDEN:API_KEY\]/' .env`,
	} {
		if got, err := RunCommand(rt, s, text, false, 1000, true); err == nil || !strings.Contains(err.Error(), "placeholder") || !strings.Contains(err.Error(), "did not run") {
			t.Errorf("%q: %q %v", text, got, err)
		}
		input := text + "\n"
		if got, err := ManageTask(rt, s, "send_input", id, &input); err == nil || !strings.Contains(err.Error(), "placeholder") || !strings.Contains(err.Error(), "Nothing was sent") {
			t.Errorf("input %q: %q %v", text, got, err)
		}
	}
	if list := rt.PendingApprovals(); hooks != 0 || len(list) != 0 {
		t.Errorf("%d checkpoints and %d requests to the owner", hooks, len(list))
	}
	if raw, _ := os.ReadFile(filepath.Join(rt.Workspace, ".env")); string(raw) != "API_KEY="+randomValue+"\n" {
		t.Errorf(".env is now %q", raw)
	}
}

func TestLogsAndListsHaveNoSecretValue(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	rt := withSecrets(t, "PAY="+randomValue+"\n")
	var reasons []string
	rt.SetChangeHooks(ChangeHooks{Before: func(_, reason string) error { reasons = append(reasons, reason); return nil }})
	s := rt.Session("s1")
	long := strings.Repeat("x", 185) // The value lies across the cut of the task list at 200 letters.
	mustRunFor(t, rt, ": "+long+" "+randomValue+"; read answer; cat", CommandOptions{WaitMs: 500, NeedsInput: true})
	input := "pay " + randomValue + "\n"
	if _, err := ManageTask(rt, s, "send_input", "s1/task-1", &input); err != nil {
		t.Fatal(err)
	}
	list, _ := ManageTask(rt, s, "list", "", nil)
	_, wrong := ManageTask(rt, s, "kill", "task-1", nil)
	reasons = append(reasons, list, rt.RunningTasks()[0].Command)
	if wrong != nil {
		reasons = append(reasons, wrong.Error())
	}
	if _, err := ManageTask(rt, s, "kill", "s1/task-1", nil); err != nil {
		t.Fatal(err)
	}
	list, _ = ManageTask(rt, s, "list", "", nil)
	reasons = append(reasons, list)
	rt.PlanSet("goal "+randomValue, []PlanStep{{Title: "step " + randomValue}}, nil, "note "+randomValue)
	saved, err := os.ReadFile(rt.planFile())
	if err != nil {
		t.Fatal(err)
	}
	reasons = append(reasons, string(saved))
	for _, plan := range rt.ActivePlans() {
		reasons = append(reasons, plan.Goal, plan.Steps[0].Title)
	}
	rt.Record("s1", "x", strings.Repeat("a", 490)+" "+randomValue, strings.Repeat("b", 1490)+" "+randomValue, false)
	last := rt.Activity()[len(rt.Activity())-1]
	reasons = append(reasons, last.Args, last.Output)
	if len(reasons) < 9 {
		t.Fatalf("only %d texts: %q", len(reasons), reasons)
	}
	for _, text := range reasons {
		if strings.Contains(text, randomValue[:6]) {
			t.Errorf("shows the value: ...%s", text[max(0, len(text)-60):])
		}
	}
}

// A command that still runs makes a secret file and prints it. No hook runs then.
func TestARunningCommandCannotShowANewValue(t *testing.T) {
	rt := withSecrets(t, "A=1\n")
	rt.HoldMs = 500
	text := mustRunFor(t, rt, "printf 'DB_PASSWORD=hunter\\nNEW="+randomValue+"\\n' > .env.local; cat .env.local; echo ready; sleep 30", CommandOptions{WaitMs: 1500, Daemon: true})
	page, err := TaskOutput(rt, rt.Session("s1"), "s1/task-1", OutputPage{})
	if err != nil {
		t.Fatal(err)
	}
	status := mustManage(t, rt, rt.Session("s1"), "status", "s1/task-1")
	for name, got := range map[string]string{"first reply": text, "output": page, "status": status} {
		if !strings.Contains(got, "ready") || strings.Contains(got, "hunter") || strings.Contains(got, randomValue[:6]) {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// The numbers of the lines are those of the real output.
func TestAHiddenKeyKeepsTheLineNumbers(t *testing.T) {
	rt := withSecrets(t, "A=1\nKEY=\"-----BEGIN PRIVATE KEY-----\n"+strings.Repeat("q8f7Jk2mZx0Rt5Yp1Lc9Vb4Nn6Hj1Qm8Wx2sD\n", 5)+"-----END PRIVATE KEY-----\"\nLAST=2\n")
	mustRunFor(t, rt, "cat .env; seq 9000", CommandOptions{WaitMs: 5000})
	got, err := TaskOutput(rt, rt.Session("s1"), "s1/task-1", OutputPage{StartLine: 1, EndLine: 12})
	if err != nil || !strings.Contains(got, "\n9: LAST=2\n10: 1\n") || strings.Contains(got, "q8f7") {
		t.Errorf("%v\n%s", err, got)
	}
}
