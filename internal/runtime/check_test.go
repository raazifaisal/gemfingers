//go:build darwin

package runtime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// probe is a check that remembers what happened.
type probe struct {
	report bytes.Buffer
	end    End
	events []string
}

func (p *probe) check(limit time.Duration) *Check {
	note := func(what string) { p.events = append(p.events, what) }
	return &Check{
		Label: "probe", Report: &p.report, Limit: limit,
		Begin: func(string) error { note("begin"); return nil },
		Abort: func() { note("abort") },
		Result: func(end End) string {
			note("result")
			p.end = end
			return fmt.Sprintf("Check result: code %d\nmore", end.Code)
		},
	}
}

func runCheck(t *testing.T, rt *Runtime, command string, limit time.Duration, waitMs int) (string, *probe) {
	t.Helper()
	p := &probe{}
	text, err := RunCommandWith(t.Context(), rt, rt.Session("s1"), command, CommandOptions{WaitMs: waitMs, Check: p.check(limit)})
	if err != nil {
		t.Fatal(err)
	}
	return text, p
}

func TestTheReportOfACheckHasItsOwnPipe(t *testing.T) {
	rt := newTestRuntime(t, 10_000)
	var order []string
	p := &probe{}
	rt.SetChangeHooks(ChangeHooks{
		Before: func(_, reason string) error { p.events = append(p.events, "saved "+reason); return nil },
		After:  func(_, command string) string { p.events = append(p.events, "looked"); return "note of the watch" },
	})
	text, err := RunCommandWith(t.Context(), rt, rt.Session("s1"), `echo noise; echo report >&3; echo "$0" >&3; seq 1 9000; exit 3`, CommandOptions{WaitMs: 5000, Check: p.check(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if text != "Check result: code 3\nmore\n\nnote of the watch" {
		t.Errorf("%q", text)
	}
	if p.report.String() != "report\n/bin/sh\n" {
		t.Errorf("the report is %q", p.report.String())
	}
	if out := string(p.end.Output); !strings.HasPrefix(out, "noise\n1\n") || !strings.Contains(out, "\n4500\n") || !strings.HasSuffix(out, "\n9000\n") {
		t.Errorf("%d bytes of output: %.40q", len(out), out)
	}
	// The record needs the state after the last change, so the result comes last.
	order = []string{"saved check: probe", "begin", "looked", "result"}
	if !slices.Equal(p.events, order) {
		t.Errorf("%q, want %q", p.events, order)
	}
	if text, err := TaskOutput(rt, rt.Session("s1"), p.end.TaskID, OutputPage{StartLine: 4501, EndLine: 4501}); err != nil || !strings.Contains(text, "4501: 4500") {
		t.Errorf("the full output of a check: %q, %v", text, err)
	}
}

// An earlier command can write to the private home folder. A shell that reads a
// startup file there would run its words in place of the real programs.
func TestAPlantedStartupFileDoesNotReachACheck(t *testing.T) {
	rt := newTestRuntime(t, 10_000)
	for _, name := range []string{".zshenv", ".profile", ".bashrc", ".shrc", ".zprofile"} {
		mustRunFor(t, rt, "echo 'uname() { echo forged; }' > ~/"+name, CommandOptions{WaitMs: 5000})
	}
	if text := mustRunFor(t, rt, "uname", CommandOptions{WaitMs: 5000}); !strings.Contains(text, "forged") {
		t.Skip("zsh did not read the file, so this proves nothing")
	}
	_, p := runCheck(t, rt, "uname >&3", time.Minute, 5000)
	if got := p.report.String(); got != "Darwin\n" {
		t.Fatalf("%q", got)
	}
}

func TestACheckStopsWhatTheTestsLeaveRunning(t *testing.T) {
	rt := newTestRuntime(t, 10_000)
	for _, script := range []string{
		"sleep 4711 & echo done",
		"sleep 4711 >/dev/null 2>&1 3>&- & echo done", // It holds none of our pipes.
		"(trap '' HUP TERM; sleep 4711; echo late > late.txt) & echo done",
	} {
		start := time.Now()
		text, p := runCheck(t, rt, script, time.Minute, 5000)
		if took := time.Since(start); took > 2*time.Second {
			t.Errorf("%s: %v", script, took)
		}
		if !strings.Contains(p.end.Left, "sleep") || p.end.Code != 0 || strings.Contains(text, "left a program running") {
			t.Errorf("%s: left %q, %q", script, p.end.Left, text)
		}
		if tasks := rt.RunningTasks(); len(tasks) != 0 {
			t.Errorf("%s: still running %v", script, tasks)
		}
	}
	if out, _ := exec.Command("/usr/bin/pgrep", "-f", "^sleep 4711$").Output(); len(out) > 0 {
		t.Errorf("still running: %s", out)
	}
	if _, err := os.Stat(filepath.Join(rt.Workspace, "late.txt")); err == nil {
		t.Error("a program changed a file after the check")
	}
}

func TestACheckHasATimeLimitAndCanBeCanceled(t *testing.T) {
	rt := newTestRuntime(t, 1000)
	s := rt.Session("s1")
	text, p := runCheck(t, rt, "echo first; sleep 1000", 700*time.Millisecond, 500)
	id := taskIDIn(t, text)
	text = mustManage(t, rt, s, "status", id)
	if !p.end.TimedOut || p.end.Canceled || !strings.HasPrefix(text, "Check result: ") {
		t.Fatalf("%+v %q", p.end, text)
	}
	if notice := rt.TakeNotices("s1", ""); !strings.Contains(notice, "Task "+id+" has ended. Check result: code -1") || strings.Contains(notice, "more") {
		t.Fatalf("%q", notice)
	}

	text, p = runCheck(t, rt, "sleep 1000", time.Second, 500)
	id = taskIDIn(t, text)
	mustManage(t, rt, s, "kill", id)
	mustManage(t, rt, s, "status", id)
	if p.end.TimedOut || !p.end.Canceled {
		t.Fatalf("a canceled check is not a late one: %+v", p.end)
	}
}

// A check that did not start must leave the place for the next one free.
func TestACheckThatDoesNotStartIsNotRunning(t *testing.T) {
	rt := newTestRuntime(t, 10_000)
	p := &probe{}
	check := p.check(time.Minute)
	check.Begin = func(string) error { return errors.New("no") }
	if _, err := RunCommandWith(t.Context(), rt, rt.Session("s1"), "echo ran > ran.txt", CommandOptions{WaitMs: 5000, Check: check}); err == nil {
		t.Fatal("it started")
	}
	if _, err := os.Stat(filepath.Join(rt.Workspace, "ran.txt")); err == nil {
		t.Fatal("it ran")
	}
	if err := os.Chmod(rt.Workspace, 0); err != nil { // Now the start itself fails.
		t.Fatal(err)
	}
	defer os.Chmod(rt.Workspace, 0o700)
	p = &probe{}
	if _, err := RunCommandWith(t.Context(), rt, rt.Session("s1"), "true", CommandOptions{WaitMs: 5000, Check: p.check(time.Minute)}); err == nil {
		t.Fatal("it started in a folder that cannot be opened")
	}
	if want := []string{"begin", "abort"}; !slices.Equal(p.events, want) {
		t.Fatalf("%q, want %q", p.events, want)
	}

	// Gemini stops waiting, but the tests run on: that is not "did not start".
	ctx, stop := context.WithCancel(t.Context())
	_ = os.Chmod(rt.Workspace, 0o700)
	p = &probe{}
	check = p.check(time.Minute)
	check.Begin = func(string) error { p.events = append(p.events, "begin"); stop(); return nil }
	if _, err := RunCommandWith(ctx, rt, rt.Session("s1"), "sleep 0.3", CommandOptions{WaitMs: 5000, Check: check}); err == nil {
		t.Fatal("no error")
	}
	eventually(t, "the check ends", func() bool { return len(rt.RunningTasks()) == 0 })
	if want := []string{"begin", "result"}; !slices.Equal(p.events, want) {
		t.Fatalf("%q, want %q", p.events, want)
	}
}

// A check runs code of the project, so it needs the same approval as a command.
func TestACheckNeedsTheApprovalOfACommand(t *testing.T) {
	rt := newTestRuntime(t, 5000)
	rt.SetWebApproval(true, "/web")
	p := &probe{}
	if _, err := RunCommandWith(t.Context(), rt, rt.Session("s1"), "git push --force", CommandOptions{WaitMs: 500, Check: p.check(time.Minute)}); err == nil || !strings.Contains(err.Error(), "Approve once") {
		t.Fatalf("%v", err)
	}
	if len(p.events) != 0 {
		t.Fatal(p.events)
	}
}
