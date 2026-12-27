//go:build unix

package runtime

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// These tests cover what the sessions of one OAuth client share, and what
// happens to the programs that commands start.

const owner = "client:gemini"

func mustRun(t *testing.T, rt *Runtime, s *Session, command string) string {
	t.Helper()
	text, err := RunCommand(rt, s, command, true, 500, false)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func mustManage(t *testing.T, rt *Runtime, s *Session, action, id string) string {
	t.Helper()
	text, err := ManageTask(rt, s, action, id, nil)
	if err != nil {
		t.Fatalf("%s %s: %v", action, id, err)
	}
	return text
}

func taskIDIn(t *testing.T, text string) string {
	t.Helper()
	_, rest, ok := strings.Cut(text, "task id: ")
	if !ok {
		t.Fatalf("no task id in %q", text)
	}
	return strings.Fields(rest)[0]
}

// pidIn waits for a command to write its pid to file.
func pidIn(t *testing.T, rt *Runtime, file string) int {
	t.Helper()
	path := filepath.Join(rt.Workspace, file)
	var pid int
	eventually(t, "pid in "+file, func() bool {
		raw, _ := os.ReadFile(path)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		return pid > 0
	})
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	return pid
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func TestSessionsOfOneClientShareTasks(t *testing.T) {
	rt := newTestRuntime(t, 3000)
	first, second := rt.Session("s1", owner), rt.Session("s2", owner)
	a := taskIDIn(t, mustRun(t, rt, first, "sleep 60; : a"))
	b := taskIDIn(t, mustRun(t, rt, second, "sleep 60; : b"))
	if list := mustManage(t, rt, second, "list", ""); !strings.Contains(list, a) || !strings.Contains(list, b) {
		t.Fatalf("list from another session: %s", list)
	}
	if a[strings.LastIndex(a, "/"):] == b[strings.LastIndex(b, "/"):] {
		t.Fatalf("task numbers repeat within a client: %s and %s", a, b)
	}

	stranger, local := rt.Session("s3", "client:other"), rt.Session("s4")
	for _, s := range []*Session{stranger, local} {
		if list := mustManage(t, rt, s, "list", ""); list != "No tasks" {
			t.Fatalf("%s sees tasks of another client: %s", s.ID, list)
		}
		if _, err := ManageTask(rt, s, "kill", a, nil); err == nil {
			t.Fatalf("%s stopped a task of another client", s.ID)
		}
	}

	// Another client's or an older server's id must not fall back to its number.
	if _, err := ManageTask(rt, second, "kill", "gone/task-1", nil); err == nil {
		t.Fatal("an unknown full id selected another task")
	}
	// Session s2 stops the first task by its full id, and only that one.
	if text := mustManage(t, rt, second, "kill", a); !strings.Contains(text, a) {
		t.Fatalf("kill: %s", text)
	}
	if list := mustManage(t, rt, first, "list", ""); !strings.Contains(list, a+" CANCELED") || !strings.Contains(list, b+" RUNNING") {
		t.Fatalf("wrong task stopped: %s", list)
	}
	// After a restart, a bare number can mean a new command. It must not be
	// stopped, and the error must name the full id.
	for _, action := range []string{"kill", "send_input"} {
		input := "x"
		if _, err := ManageTask(rt, first, action, "task-2", &input); err == nil || !strings.Contains(err.Error(), b) {
			t.Fatalf("%s with a bare number: %v", action, err)
		}
	}
	if list := mustManage(t, rt, first, "list", ""); !strings.Contains(list, b+" RUNNING") {
		t.Fatalf("a bare number stopped a task: %s", list)
	}
}

func TestClientStateOutlivesItsSession(t *testing.T) {
	rt := newTestRuntime(t, 3000)
	first := rt.Session("s1", owner)
	id := taskIDIn(t, mustRun(t, rt, first, "sleep 0.8; echo built"))
	running := taskIDIn(t, mustRun(t, rt, first, "sleep 60"))
	if _, err := rt.MemorySet("s1", "k", json.RawMessage(`1`)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "first task ends", func() bool { return len(rt.RunningTasks()) == 1 })
	rt.mu.Lock()
	first.lastSeen = time.Now().Add(-3 * time.Hour)
	rt.mu.Unlock()

	second := rt.Session("s2", owner)
	rt.mu.Lock()
	_, still := rt.sessions["s1"]
	rt.mu.Unlock()
	if still {
		t.Fatal("an idle session must be dropped, also while a task runs")
	}
	if notices := rt.TakeNotices("s2", ""); !strings.Contains(notices, id+" finished with code 0") {
		t.Fatalf("notice did not reach the next session: %q", notices)
	}
	if notices := rt.TakeNotices("s2", ""); notices != "" {
		t.Fatalf("notice came twice: %q", notices)
	}
	if text := mustManage(t, rt, second, "status", id); !strings.Contains(text, "built") {
		t.Fatalf("output of the finished task: %s", text)
	}
	mustManage(t, rt, second, "kill", running)
	if _, ok := rt.MemoryGet("s2", "k"); !ok {
		t.Fatal("memory was lost")
	}
}

func TestApprovalIsForTheClientAndOneRun(t *testing.T) {
	rt := newTestRuntime(t, 5000)
	rt.SetWebApproval(true, "https://example.test/web")
	mustRun(t, rt, rt.Session("s0", owner), "git init -q .")
	const command = "git reset --hard; echo done"
	refused := func(session, client, command string, confirm bool) {
		t.Helper()
		if _, err := RunCommand(rt, rt.Session(session, client), command, false, 5000, confirm); err == nil {
			t.Fatalf("%s ran %q without an approval", session, command)
		}
	}
	refused("s1", owner, command, false)
	refused("s2", owner, command, true) // Confirm from the model is not an approval
	pending := rt.PendingApprovals()
	if len(pending) != 1 {
		t.Fatalf("one command made %d requests", len(pending))
	}
	rt.DecideApproval(pending[0].ID, true)

	refused("s3", "client:other", command, true)
	refused("s4", "", command, true)
	refused("s3", owner, command+" ", true)
	// The schema tells the model that Confirm is for another case, so a retry
	// from a new session often comes without it.
	text, err := RunCommand(rt, rt.Session("s5", owner), command, false, 5000, false)
	if err != nil || !strings.Contains(text, "done") {
		t.Fatalf("approved command: %q %v", text, err)
	}
	refused("s5", owner, command, true) // one use
}

func TestApprovalExpires(t *testing.T) {
	rt := newTestRuntime(t, 1000)
	rt.SetWebApproval(true, "")
	s := rt.Session("s1", owner)
	_, _ = RunCommand(rt, s, "git reset --hard", false, 500, true)
	id := rt.PendingApprovals()[0].ID
	rt.DecideApproval(id, true)
	rt.mu.Lock()
	item := rt.approvals[id]
	if left := time.Until(item.Expires); left > 5*time.Minute || left < 4*time.Minute {
		t.Errorf("approval is good for %s", left)
	}
	if strings.Contains(item.Expires.String(), "m=") {
		t.Error("the limit uses the monotonic clock, which stands still while a Mac sleeps")
	}
	item.Expires = time.Now().Add(-time.Second)
	rt.approvals[id] = item
	rt.mu.Unlock()
	if _, err := RunCommand(rt, s, "git reset --hard", false, 500, true); err == nil {
		t.Fatal("an expired approval was accepted")
	}
}

func TestHooksRunAroundCommands(t *testing.T) {
	rt := newTestRuntime(t, 3000)
	rt.SetWebApproval(true, "")
	s := rt.Session("s1", owner)
	mustRun(t, rt, s, "git init -q .")
	var reasons []string
	fail := errors.New("no space for a checkpoint")
	rt.SetChangeHooks(ChangeHooks{
		Before: func(_, reason string) error {
			reasons = append(reasons, reason)
			return fail
		},
		After: func(_, command string) string { return "after: " + command[:5] },
	})
	const command = "git reset --hard; API_KEY=hunter2 touch ran"
	if _, err := RunCommand(rt, s, command, false, 5000, false); err == nil || len(reasons) != 0 {
		t.Fatalf("the hook must run after the approval: %v %v", err, reasons)
	}
	rt.DecideApproval(rt.PendingApprovals()[0].ID, true)
	if _, err := RunCommand(rt, s, command, false, 5000, false); !errors.Is(err, fail) {
		t.Fatalf("error of the hook: %v", err)
	}
	if _, err := os.Stat(filepath.Join(rt.Workspace, "ran")); err == nil {
		t.Fatal("the command ran without a checkpoint")
	}
	if len(reasons) != 1 || !strings.HasPrefix(reasons[0], "run_command: git reset") || strings.Contains(reasons[0], "hunter2") {
		t.Fatalf("reasons: %q", reasons)
	}

	// The command did not run, so the owner's approval is still good.
	fail = nil
	text, err := RunCommand(rt, s, command, false, 5000, false)
	if err != nil || !strings.Contains(text, "code 0") || !strings.Contains(text, "after: git r") {
		t.Fatalf("result: %q %v", text, err)
	}
	id := taskIDIn(t, mustRun(t, rt, s, "sleep 0.8"))
	var notice string
	eventually(t, "notice", func() bool { notice = rt.TakeNotices("s1", ""); return notice != "" })
	if !strings.Contains(notice, id) || !strings.Contains(notice, "after: sleep") {
		t.Fatalf("notice: %q", notice)
	}
}

func TestLeftoverProgramsAreFoundAndStopped(t *testing.T) {
	python := `import os,sys,time
if os.fork(): os._exit(0)
os.setsid()
if os.fork(): os._exit(0)
open("pid","w").write(str(os.getpid()))
n=os.open("/dev/null",os.O_RDWR)
for i in 0,1,2: os.dup2(n,i)
time.sleep(60)`
	tests := []struct{ name, command string }{
		{"background with a log", "sleep 60 > log 2>&1 & echo $! > pid"},
		{"nohup", "nohup sleep 60 > log 2>&1 & echo $! > pid"},
		{"daemon with its own session", "/usr/bin/python3 -c '" + strings.ReplaceAll(python, "'", `"`) + "'; sleep 0.3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if strings.Contains(tt.command, "python3") && exec.Command("/usr/bin/python3", "-c", "").Run() != nil {
				t.Skip("no python3")
			}
			rt := newTestRuntime(t, 5000)
			s := rt.Session("s1", owner)
			text, err := RunCommand(rt, s, tt.command, false, 5000, false)
			if err != nil || !strings.Contains(text, "code 0") {
				t.Fatalf("%q %v", text, err)
			}
			pid := pidIn(t, rt, "pid")
			id := taskIDIn(t, text)
			later := rt.Session("s2", owner)
			if list := mustManage(t, rt, later, "list", ""); !strings.Contains(list, id+" RUNNING left running by task-1") {
				t.Fatalf("list: %s", list)
			}
			mustManage(t, rt, later, "kill", id)
			if alive(pid) {
				t.Fatal("the program still runs after kill")
			}

			// The same program must also stop with the server.
			_ = os.Remove(filepath.Join(rt.Workspace, "pid"))
			mustRun(t, rt, s, tt.command)
			pid = pidIn(t, rt, "pid")
			rt.KillAll()
			if alive(pid) {
				t.Fatal("the program still runs after the server stopped")
			}
		})
	}
}

func TestLeftoverProgramThatEndsGivesANotice(t *testing.T) {
	rt := newTestRuntime(t, 3000)
	s := rt.Session("s1", owner)
	id := taskIDIn(t, mustRun(t, rt, s, "sleep 1 > /dev/null 2>&1 &"))
	var notice string
	eventually(t, "notice", func() bool { notice = rt.TakeNotices("s1", ""); return notice != "" })
	if !strings.Contains(notice, id+" has ended") {
		t.Fatalf("notice: %q", notice)
	}
}

func TestProgramThatKeepsTheOutputDoesNotHoldTheCall(t *testing.T) {
	rt := newTestRuntime(t, 20_000)
	s := rt.Session("s1", owner)
	start := time.Now()
	text, err := RunCommand(rt, s, "(sleep 1; echo late; sleep 60) & echo early", false, 5000, false)
	if err != nil || !strings.Contains(text, "early") {
		t.Fatalf("%q %v", text, err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the call waited %s for a program in the background", took)
	}
	id := taskIDIn(t, text)
	eventually(t, "later output", func() bool {
		rt.mu.Lock()
		task := rt.clients[owner].find(id)
		rt.mu.Unlock()
		text, _ := task.outputTail(0)
		return strings.Contains(text, "late")
	})
	mustManage(t, rt, s, "kill", id)
	if text := mustManage(t, rt, s, "status", id); !strings.Contains(text, "canceled") || !strings.Contains(text, "late") {
		t.Fatalf("status after kill: %s", text)
	}
}
