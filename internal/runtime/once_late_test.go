//go:build unix

package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gemfingers/internal/guard"
)

// remove takes away a folder, and with lost no checkpoint holds it. So the question
// comes after the checkpoint.
const (
	remove = "rm -rf data; echo x >> ran; echo removed"
	lost   = "no checkpoint can bring back data/a.bin"
)

func (l *onceLab) data() {
	l.Helper()
	if err := os.MkdirAll(filepath.Join(l.rt.Workspace, "data"), 0o700); err != nil {
		l.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(l.rt.Workspace, "data", "a.bin"), []byte("a"), 0o600); err != nil {
		l.Fatal(err)
	}
}

// loses sets the checkpoint, and what it cannot bring back.
func (l *onceLab) loses(before func()) {
	l.rt.SetChangeHooks(ChangeHooks{
		Before: func(_, _ string) error { before(); return nil },
		Uncovered: func(loss guard.Loss) string {
			if loss.Empty() {
				return ""
			}
			return lost
		},
	})
}

// twins are two equal calls that did not join, and both became late.
func (l *onceLab) twins(command string, opt CommandOptions) {
	l.Helper()
	first := l.send(l.Context(), "s1", command, opt)
	time.Sleep(doubleTime + 100*time.Millisecond)
	second := l.send(l.Context(), "s2", command, opt)
	for _, call := range []<-chan reply{first, second} {
		if r := l.get(call); r.err != nil || r.text != LateText {
			l.Fatalf("%+v", r)
		}
	}
	l.ran(0)
}

// Both calls are late, and only then the checkpoint ends and the question comes. One
// of them asks, and they do not wait for each other.
func TestTwoLateCallsAskOnce(t *testing.T) {
	for name, opt := range map[string]CommandOptions{"command": {}, "daemon": {Daemon: true}, "with input": {NeedsInput: true}} {
		for when, holdMs := range map[string]int{"in time": 8000, "the time is over": 600} {
			t.Run(name+", "+when, func(t *testing.T) {
				l := newOnceLab(t)
				l.data()
				l.rt.HoldMs, answerTime = holdMs, 700*time.Millisecond
				hold := make(chan bool)
				l.loses(func() { <-hold })
				l.twins(remove, opt)
				close(hold)
				if holdMs == 8000 {
					l.decide(l.question(), true, true)
				} else {
					eventually(t, "both calls end, and the request stays", func() bool {
						l.rt.mu.Lock()
						defer l.rt.mu.Unlock()
						return len(l.rt.waits.calls) == 0 && len(l.rt.approvals) == 1
					})
					l.decide(l.rt.PendingApprovals()[0].ID, true, false)
				}
				for _, session := range []string{"s1", "s2"} {
					if r := l.get(l.send(t.Context(), session, remove, opt)); r.err != nil || !strings.Contains(r.text, "removed") {
						t.Fatalf("%+v", r)
					}
				}
				l.ran(1)
				l.noQuestion()
			})
		}
	}
}

// The second call comes to the question while the first one waits. The request that
// the owner sees keeps its ID.
func TestADoubleKeepsTheRequest(t *testing.T) {
	l := newOnceLab(t)
	l.data()
	var n atomic.Int32
	second := make(chan bool)
	l.loses(func() {
		switch n.Add(1) {
		case 1: // Until the other one is here too. Else that one follows at once.
			for n.Load() < 2 {
				time.Sleep(time.Millisecond)
			}
		case 2:
			<-second
		}
	})
	opt := CommandOptions{Daemon: true}
	a := l.send(t.Context(), "s1", remove, opt)
	eventually(t, "the first checkpoint", func() bool { return n.Load() == 1 })
	b := l.send(t.Context(), "s2", remove, opt)
	id := l.question()
	close(second)
	time.Sleep(50 * time.Millisecond)
	if list := l.rt.PendingApprovals(); len(list) != 1 || list[0].ID != id {
		t.Fatalf("the request was %s, and now: %+v", id, list)
	}
	l.decide(id, true, true)
	for _, call := range []<-chan reply{a, b} {
		if r := l.get(call); r.err != nil {
			t.Fatalf("%+v", r)
		}
	}
	l.ran(1)
}

// Test, edit, test: the late result of the first test is not the one of the second.
func TestALateResultIsOldAfterAFileChange(t *testing.T) {
	l := newOnceLab(t)
	answerTime = 700 * time.Millisecond
	const command = "cat version; echo x >> ran"
	version := func(text string) {
		if err := os.WriteFile(filepath.Join(l.rt.Workspace, "version"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	version("OLD")
	l.late(command)()
	eventually(t, "the end", func() bool { return l.runs() == 1 })
	time.Sleep(200 * time.Millisecond)
	version("NEW")
	l.rt.Changed(t.Context(), "s1")
	if r := l.get(l.send(t.Context(), "s1", command, CommandOptions{})); r.err != nil || !strings.Contains(r.text, "NEW") {
		t.Fatalf("%+v", r)
	}
	l.ran(2)
}

// The same for a file tool: X twice, then Y, then X again.
func TestALateFileChangeIsNotTheAnswerForANewOne(t *testing.T) {
	l := newOnceLab(t)
	answerTime, fetchTime = 300*time.Millisecond, 20*time.Second
	hold := make(chan bool)
	file := filepath.Join(l.rt.Workspace, "f")
	write := func(session, content string) <-chan reply {
		l.rt.Session(session, owner)
		out := make(chan reply, 1)
		go func() {
			text, err := l.rt.Once(t.Context(), session, Call{Tool: "write_file", Text: content}, func(ctx context.Context) (string, error) {
				<-hold
				err := os.WriteFile(file, []byte(content), 0o600)
				l.rt.Changed(ctx, session)
				return "wrote " + content, err
			})
			out <- reply{text: text, err: err}
		}()
		return out
	}
	both := func(content, want string) {
		t.Helper()
		for _, call := range []<-chan reply{write("s1", content), write("s2", content)} {
			if r := l.get(call); r.err != nil || !strings.Contains(r.text, want) {
				t.Fatalf("%+v, want %q", r, want)
			}
		}
	}
	both("X", LateText)
	close(hold)
	time.Sleep(100 * time.Millisecond)
	both("X", "wrote X\n\n"+fetchedLine)
	both("Y", "wrote Y")
	both("X", "wrote X")
	if data, err := os.ReadFile(file); err != nil || string(data) != "X" {
		t.Fatalf("the file has %q, %v", data, err)
	}
}

// One client gets the result of two late calls. The other call does not keep its own
// result for five minutes.
func TestOneAnswerIsForBothLateCalls(t *testing.T) {
	const command = "echo x >> ran; echo done"
	l := newOnceLab(t)
	answerTime, fetchTime = 700*time.Millisecond, 20*time.Second
	hold := make(chan bool)
	l.loses(func() { <-hold })
	opt := CommandOptions{NeedsInput: true}
	l.twins(command, opt)
	close(hold)
	eventually(t, "both ran", func() bool { return l.runs() == 2 })
	time.Sleep(200 * time.Millisecond)
	for _, session := range []string{"s1", "s2"} {
		if r := l.get(l.send(t.Context(), session, command, opt)); r.err != nil || !strings.Contains(r.text, fetchedLine) {
			t.Fatalf("%+v", r)
		}
	}
	l.ran(2)
	time.Sleep(keepTime + 100*time.Millisecond)
	if r := l.get(l.send(t.Context(), "s1", command, opt)); r.err != nil || strings.Contains(r.text, fetchedLine) {
		t.Fatalf("%+v", r)
	}
	l.ran(3)
}

// The owner reads both reasons in one question, and decides once.
func TestAPushAndALossAreOneQuestion(t *testing.T) {
	const both, pushes = "rm -rf data; echo x >> ran; git push 2>/dev/null; true", "git push sends the project to another computer"
	l := newOnceLab(t)
	l.data()
	l.loses(func() { l.saved.Add(1) })
	id, call := l.asks(both, CommandOptions{})
	if got := l.rt.PendingApprovals()[0].Reason; got != pushes+", and "+lost {
		t.Fatalf("the owner reads %q", got)
	}
	l.decide(id, true, true)
	if r := l.get(call); r.err != nil {
		t.Fatalf("%+v", r)
	}
	l.ran(1)
	l.noQuestion()

	// The loss is another one after his approval.
	time.Sleep(keepTime)
	l.data()
	id, call = l.asks(both, CommandOptions{})
	l.rt.SetChangeHooks(ChangeHooks{Uncovered: func(guard.Loss) string { return "data/thesis.mov" }})
	l.decide(id, true, true)
	next := ""
	eventually(t, "a new question", func() bool {
		list := l.rt.PendingApprovals()
		if len(list) == 1 {
			next = list[0].ID
		}
		return len(list) == 1 && next != id && list[0].Reason == pushes+", and data/thesis.mov"
	})
	l.waiting(next)
	l.ran(1)
	l.decide(next, false, true)
	l.refused(l.get(call), "The owner denied this command")

	// The checkpoint holds everything, or the server has none: the push still asks.
	for name, hook := range map[string]func(guard.Loss) string{"all is saved": func(guard.Loss) string { return "" }, "no checkpoints": nil} {
		time.Sleep(keepTime + 100*time.Millisecond)
		l.rt.SetChangeHooks(ChangeHooks{Uncovered: hook})
		id, call = l.asks(both, CommandOptions{})
		if got := l.rt.PendingApprovals()[0].Reason; got != pushes {
			t.Errorf("%s: the owner reads %q", name, got)
		}
		l.decide(id, false, true)
		l.refused(l.get(call), "The owner denied this command")
	}
	l.ran(1)
}

// A role that comes after the approval stops the command. When the role is gone, the
// owner is asked again.
func TestAnApprovalThatARoleStoppedIsOver(t *testing.T) {
	reads := &RoleLimits{Name: "r", Level: Build, Tools: []string{"read_file"}}
	const stopped = `The role "r" does not have the tool run_command`
	t.Run("before the call woke", func(t *testing.T) {
		l := newOnceLab(t)
		id, call := l.asks(push, CommandOptions{})
		l.rt.mu.Lock()
		item := l.rt.approvals[id]
		item.Approved, item.Expires = true, wallClock().Add(approvalTTL)
		l.rt.approvals[id] = item
		l.rt.mu.Unlock()
		l.rt.SetRoleLimits(reads)
		l.refused(l.get(call), stopped)
		l.rt.SetRoleLimits(nil)
		l.asks(push, CommandOptions{})
		l.ran(0)
	})
	t.Run("during the checkpoint", func(t *testing.T) {
		l := newOnceLab(t)
		in, hold := make(chan bool, 9), make(chan bool)
		l.loses(func() { in <- true; <-hold })
		id, call := l.asks(push, CommandOptions{})
		l.decide(id, true, true)
		<-in
		l.rt.SetRoleLimits(reads)
		close(hold)
		l.refused(l.get(call), stopped)
		l.rt.SetRoleLimits(nil)
		l.asks(push, CommandOptions{})
		l.ran(0)
	})
}

// When the connection has ended, nothing can run from its requests and approvals. So
// the owner does not see them any more.
func TestTheEndOfAConnectionEndsItsRequests(t *testing.T) {
	gone := func(l *onceLab, call <-chan reply) {
		l.Helper()
		if r := l.get(call); !errors.Is(r.err, context.Canceled) {
			l.Fatalf("%+v", r)
		}
		l.noQuestion()
		l.rt.mu.Lock()
		defer l.rt.mu.Unlock()
		if len(l.rt.approvals)+len(l.rt.waits.denied)+len(l.rt.waits.calls) != 0 {
			l.Fatalf("approvals %+v, denials %+v, calls %+v", l.rt.approvals, l.rt.waits.denied, l.rt.waits.calls)
		}
	}
	for name, who := range map[string]string{"one client": owner, "all": ""} {
		t.Run("in the wait, "+name, func(t *testing.T) {
			l := newOnceLab(t)
			id, call := l.asks(push+" ", CommandOptions{})
			l.decide(id, false, true) // A denial that is still kept.
			l.get(call)
			id, call = l.asks(push, CommandOptions{})
			l.rt.EndClient(who)
			gone(l, call)
			if _, err := l.rt.Decide(id, true); !errors.Is(err, ErrRequestGone) {
				t.Fatal(err)
			}
		})
	}
	t.Run("the kept result", func(t *testing.T) {
		l := newOnceLab(t)
		id, call := l.asks(push, CommandOptions{})
		l.decide(id, true, true)
		if r := l.get(call); r.err != nil {
			t.Fatal(r.err)
		}
		l.rt.EndClient(owner)
		l.asks(push, CommandOptions{})
		l.ran(1)
	})
	t.Run("after the approval, in the checkpoint", func(t *testing.T) {
		l := newOnceLab(t)
		in, hold := make(chan bool, 9), make(chan bool)
		l.loses(func() { in <- true; <-hold })
		id, call := l.asks(push, CommandOptions{})
		l.decide(id, true, true)
		<-in
		l.rt.EndClient(owner)
		close(hold)
		gone(l, call)
		l.ran(0)
	})
	t.Run("before the question, in the checkpoint", func(t *testing.T) {
		l := newOnceLab(t)
		l.data()
		in, hold := make(chan bool, 9), make(chan bool)
		l.loses(func() { in <- true; <-hold })
		call := l.send(t.Context(), "s1", remove, CommandOptions{})
		<-in
		l.rt.EndClient(owner)
		close(hold)
		gone(l, call)
		l.ran(0)
	})
	t.Run("the others stay", func(t *testing.T) {
		l := newOnceLab(t)
		l.rt.Session("other", "client:other")
		l.rt.RequestApproval("other", push, "why")
		l.rt.mu.Lock()
		l.rt.approvals["draft"] = Approval{ID: "draft", Kind: KindRole, owner: owner, draft: "r", Expires: wallClock().Add(time.Hour)}
		l.rt.mu.Unlock()
		l.rt.EndClient(owner)
		if list := l.rt.PendingApprovals(); len(list) != 2 {
			t.Fatalf("%+v", list)
		}
		l.rt.EndClient("")
		if list := l.rt.PendingApprovals(); len(list) != 1 || !list[0].IsDraft() { // He can accept the text all the same.
			t.Fatalf("%+v", list)
		}
	})
}

// The command has started, and it is not in the list of tasks yet when the connection
// ends. So EndClient does not find it.
func TestACommandThatIsStartingEndsWithItsConnection(t *testing.T) {
	const command = "echo s > started; sleep 1; echo x >> ran"
	for name, inside := range map[string]func(context.Context) context.Context{
		"a command": func(ctx context.Context) context.Context { return ctx }, "in a script": InScript,
	} {
		for _, who := range []string{owner, ""} {
			t.Run(name+" of "+who, func(t *testing.T) {
				l := newOnceLab(t)
				l.rt.Session("s1", owner)
				l.rt.procs.mu.Lock()
				release := sync.OnceFunc(l.rt.procs.mu.Unlock)
				defer release()
				call := make(chan reply, 1)
				go func() {
					text, err := l.rt.Once(t.Context(), "s1", Call{"run_command", command, true}, func(ctx context.Context) (string, error) {
						return RunCommandWith(inside(ctx), l.rt, l.rt.Session("s1"), command, CommandOptions{WaitMs: 5000})
					})
					call <- reply{text: text, err: err}
				}()
				eventually(t, "it starts", func() bool { _, err := os.Stat(filepath.Join(l.rt.Workspace, "started")); return err == nil })
				l.rt.EndClient(who)
				release()
				if r := l.get(call); !errors.Is(r.err, context.Canceled) {
					t.Errorf("%+v", r)
				}
				if tasks := l.rt.RunningTasks(); len(tasks) != 0 {
					t.Errorf("still running: %+v", tasks)
				}
				time.Sleep(1200 * time.Millisecond)
				l.ran(0)
			})
		}
	}
}

// The script goes on after its call has its answer. Its command is in the checkpoint
// when the connection ends, and the approval for it does not come back.
func TestAScriptStartsNothingAfterItsConnection(t *testing.T) {
	l := newOnceLab(t)
	l.rt.Session("s1", owner)
	var inside context.Context
	if _, err := l.rt.Once(t.Context(), "s1", Call{"execute", "x", true}, func(ctx context.Context) (string, error) {
		inside = InScript(ctx)
		return "it goes on", nil
	}); err != nil {
		t.Fatal(err)
	}
	run := func() error {
		_, err := RunCommandWith(inside, l.rt, l.rt.Session("s1"), push, CommandOptions{WaitMs: 5000})
		return err
	}
	if err := run(); err == nil {
		t.Fatal("no question")
	}
	l.decide(l.rt.PendingApprovals()[0].ID, true, false)
	in, hold, call := make(chan bool, 9), make(chan bool), make(chan reply, 1)
	l.loses(func() { in <- true; <-hold })
	go func() { call <- reply{err: run()} }()
	<-in
	l.rt.EndClient(owner)
	close(hold)
	if r := l.get(call); !errors.Is(r.err, context.Canceled) {
		t.Errorf("%+v", r)
	}
	l.ran(0)
	l.asks(push, CommandOptions{}) // The next connection of the same client.
	l.ran(0)
}

// The question of a script comes after the checkpoint, and the connection has ended
// during it. The owner is not asked for nobody.
func TestAScriptAsksNothingAfterItsConnection(t *testing.T) {
	l := newOnceLab(t)
	l.data()
	l.rt.Session("s1", owner)
	var inside context.Context
	if _, err := l.rt.Once(t.Context(), "s1", Call{"execute", "x", true}, func(ctx context.Context) (string, error) {
		inside = InScript(ctx)
		return "it goes on", nil
	}); err != nil {
		t.Fatal(err)
	}
	l.loses(func() { l.rt.EndClient(owner) })
	if _, err := RunCommandWith(inside, l.rt, l.rt.Session("s1"), remove, CommandOptions{WaitMs: 5000}); !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
	l.noQuestion()
	if _, err := l.rt.ApproveFile(inside, "s1", "x", "text"); !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
	l.noQuestion()
	l.ran(0)
}

// After a late answer, Gemini stops the command and sends it again. It means a new run.
func TestAStoppedLateCommandRunsAgain(t *testing.T) {
	const command = "echo x >> ran; sleep 60"
	for name, fetch := range map[string]bool{"its result was fetched": true, "not fetched": false} {
		t.Run(name, func(t *testing.T) {
			l := newOnceLab(t)
			l.rt.HoldMs, answerTime, keepTime, fetchTime = 1000, 700*time.Millisecond, 20*time.Second, 20*time.Second
			hold := make(chan bool)
			l.loses(func() { <-hold })
			daemon := CommandOptions{Daemon: true}
			if r := l.get(l.send(t.Context(), "s1", command, daemon)); r.text != LateText {
				t.Fatalf("%+v", r)
			}
			close(hold)
			eventually(t, "the late call ends", func() bool {
				l.rt.mu.Lock()
				defer l.rt.mu.Unlock()
				for _, list := range l.rt.waits.calls {
					return list[0].over
				}
				return false
			})
			if fetch {
				if r := l.get(l.send(t.Context(), "s1", command, daemon)); !strings.Contains(r.text, "It still runs as a background task") || !strings.Contains(r.text, fetchedLine) {
					t.Errorf("%+v", r)
				}
			}
			l.ran(1)
			id, _, _ := strings.Cut(mustManage(t, l.rt, l.rt.Session("s1"), "list", ""), " ")
			mustManage(t, l.rt, l.rt.Session("s1"), "kill", id)
			if r := l.get(l.send(t.Context(), "s1", command, daemon)); r.err != nil || strings.Contains(r.text, fetchedLine) {
				t.Errorf("%+v", r)
			}
			l.ran(2)
		})
	}
}

// The owner approved after the wait was over, and before Gemini uses it, less is
// allowed. When more is allowed again, he is asked again.
func TestAnUnusedApprovalEndsWhenLessIsAllowed(t *testing.T) {
	role := func(x *RoleLimits) func(*onceLab) { return func(l *onceLab) { l.rt.SetRoleLimits(x) } }
	level := func(to Level, d time.Duration) func(*onceLab) {
		return func(l *onceLab) {
			if err := l.rt.SetLevel(to, d); err != nil {
				l.Fatal(err)
			}
		}
	}
	for name, one := range map[string]struct {
		change []func(*onceLab)
		stays  bool
	}{
		"a role without the tool":  {[]func(*onceLab){role(&RoleLimits{Name: "r", Level: Build, Tools: []string{"read_file"}}), role(nil)}, false},
		"a role with less folders": {[]func(*onceLab){role(&RoleLimits{Name: "r", Level: Build, Folders: []string{"src"}}), role(nil)}, false},
		"look":                     {[]func(*onceLab){level(Look, 0), level(Build, 0)}, false},
		"the time of build":        {[]func(*onceLab){level(Build, time.Millisecond), func(*onceLab) { time.Sleep(50 * time.Millisecond) }, level(Build, 0)}, false},
		"more time":                {[]func(*onceLab){level(Build, time.Hour), level(Build, 0)}, true},
	} {
		t.Run(name, func(t *testing.T) {
			l := newOnceLab(t)
			l.rt.HoldMs = 700
			l.refused(l.get(l.send(t.Context(), "s1", push, CommandOptions{})), undecided)
			l.decide(l.rt.PendingApprovals()[0].ID, true, false)
			for _, f := range one.change {
				f(l)
			}
			l.rt.HoldMs = 4000
			if one.stays {
				if r := l.get(l.send(t.Context(), "s1", push, CommandOptions{})); r.err != nil {
					t.Fatalf("%+v", r)
				}
				l.ran(1)
				return
			}
			l.asks(push, CommandOptions{})
			l.ran(0)
		})
	}
	t.Run("look, and the checkpoint fails", func(t *testing.T) {
		l := newOnceLab(t)
		if !l.rt.SandboxActive() {
			t.Skip("no sandbox")
		}
		id, call := l.asks(push, CommandOptions{})
		in, hold := make(chan bool, 9), make(chan bool)
		l.rt.SetChangeHooks(ChangeHooks{Before: func(_, _ string) error { in <- true; <-hold; return errors.New("the disk is full") }})
		l.decide(id, true, true)
		<-in
		level(Look, 0)(l)
		close(hold)
		l.refused(l.get(call), "the disk is full")
		l.rt.SetChangeHooks(ChangeHooks{})
		level(Build, 0)(l)
		l.asks(push, CommandOptions{})
		l.ran(0)
	})
}

// Something was in the way of an approved command, or the command left a program
// running. Gemini stops that program and sends the command again: it wants a new run.
func TestAKillMakesTheSameCommandANewOne(t *testing.T) {
	first := func(t *testing.T, command string) (l *onceLab, text string) {
		l = newOnceLab(t)
		keepTime = 20 * time.Second
		l.rt.Session("s1", owner)
		if _, err := RunCommand(l.rt, l.rt.Session("s1"), "sleep 60", true, 500, false); err != nil {
			t.Fatal(err)
		}
		id, call := l.asks(command, CommandOptions{})
		l.decide(id, true, true)
		return l, l.get(call).text
	}
	t.Run("another one", func(t *testing.T) {
		l, _ := first(t, push)
		mustManage(t, l.rt, l.rt.Session("s1"), "kill", "s1/task-1")
		l.asks(push, CommandOptions{})
		l.ran(1)
	})
	t.Run("what it left", func(t *testing.T) {
		const command = "echo x >> ran; (sleep 60 >/dev/null 2>&1 &) ; git push 2>/dev/null; true"
		l, text := first(t, command)
		mustManage(t, l.rt, l.rt.Session("s1"), "kill", strings.TrimRight(taskIDIn(t, text), ".,"))
		l.asks(command, CommandOptions{})
		l.ran(1)
	})
	t.Run("one that had ended", func(t *testing.T) {
		l, _ := first(t, push)
		mustManage(t, l.rt, l.rt.Session("s1"), "kill", "s1/task-1")
		id, call := l.asks(push, CommandOptions{})
		l.decide(id, true, true)
		l.get(call)
		mustManage(t, l.rt, l.rt.Session("s1"), "kill", "s1/task-1") // It stops nothing.
		if r := l.get(l.send(t.Context(), "s1", push, CommandOptions{})); !strings.Contains(r.text, "Not run again") {
			t.Fatalf("%+v", r)
		}
		l.ran(2)
	})
}

// The end of another program is no reason to run a double or a late call twice.
func TestAKillDoesNotRunADoubleAgain(t *testing.T) {
	const command = "echo x >> ran; sleep 0.4; echo done"
	other := func(l *onceLab) (kill func()) {
		l.rt.Session("s1", owner)
		if _, err := RunCommand(l.rt, l.rt.Session("s1"), "sleep 60", true, 500, false); err != nil {
			l.Fatal(err)
		}
		return func() { mustManage(l.T, l.rt, l.rt.Session("s1"), "kill", "s1/task-1") }
	}
	t.Run("double", func(t *testing.T) {
		l := newOnceLab(t)
		doubleTime = 5 * time.Second
		hold, in := make(chan bool), make(chan bool, 2)
		kill := other(l)
		l.loses(func() { in <- true; <-hold })
		a := l.send(t.Context(), "s1", command, CommandOptions{})
		<-in
		kill()
		b := l.send(t.Context(), "s2", command, CommandOptions{})
		time.Sleep(50 * time.Millisecond)
		close(hold)
		if x, y := l.get(a), l.get(b); x.err != nil || !strings.Contains(y.text, joinedLine) {
			t.Fatalf("%+v\n%+v", x, y)
		}
		l.ran(1)
	})
	t.Run("late", func(t *testing.T) {
		l := newOnceLab(t)
		kill := other(l)
		answerTime, fetchTime = 300*time.Millisecond, 20*time.Second
		hold := make(chan bool)
		l.loses(func() { <-hold })
		if r := l.get(l.send(t.Context(), "s1", command, CommandOptions{})); r.text != LateText {
			t.Fatalf("%+v", r)
		}
		close(hold)
		l.allOver(1)
		kill()
		if r := l.get(l.send(t.Context(), "s1", command, CommandOptions{})); !strings.Contains(r.text, fetchedLine) {
			t.Fatalf("%+v", r)
		}
		l.ran(1)
	})
}

// allOver waits until n calls are kept, and all of them have ended.
func (l *onceLab) allOver(n int) {
	l.Helper()
	eventually(l.T, "the calls are over", func() bool {
		l.rt.mu.Lock()
		defer l.rt.mu.Unlock()
		seen := 0
		for _, list := range l.rt.waits.calls {
			for _, c := range list {
				if !c.over {
					return false
				}
				seen++
			}
		}
		return seen == n
	})
}

// Two late calls, one approval and one run. The call that did not run has the answer
// of the other one, and that is over too when the command is stopped.
func TestAStoppedLateCommandHasNoAnswerInItsTwin(t *testing.T) {
	const command = "rm -rf data; echo x >> ran; sleep 60"
	for name, fetch := range map[string]bool{"its result was fetched": true, "not fetched": false} {
		t.Run(name, func(t *testing.T) {
			l := newOnceLab(t)
			l.data()
			answerTime, keepTime, fetchTime = 700*time.Millisecond, 20*time.Second, 20*time.Second
			hold := make(chan bool)
			l.loses(func() { <-hold })
			daemon := CommandOptions{Daemon: true}
			l.twins(command, daemon)
			close(hold)
			l.decide(l.question(), true, true)
			l.allOver(2)
			if fetch {
				if r := l.get(l.send(t.Context(), "s1", command, daemon)); r.err != nil || !strings.Contains(r.text, "It still runs as a background task") {
					t.Fatalf("%+v", r)
				}
			}
			l.ran(1)
			id, _, _ := strings.Cut(mustManage(t, l.rt, l.rt.Session("s1"), "list", ""), " ")
			mustManage(t, l.rt, l.rt.Session("s1"), "kill", id)
			l.data() // So that it takes something away again.
			l.asks(command, daemon)
			l.ran(1)
		})
	}
}

// The connection ends while its call is in a slow checkpoint, and the same client
// connects again. Its next call does not end with the old one.
func TestANewConnectionDoesNotFollowAnOldCall(t *testing.T) {
	const command = "echo x >> ran; echo done"
	for name, late := range map[string]bool{"late": true, "a moment ago": false} {
		t.Run(name, func(t *testing.T) {
			l := newOnceLab(t)
			doubleTime = 5 * time.Second
			if late {
				answerTime = 400 * time.Millisecond
			}
			var n atomic.Int32
			hold := make(chan bool)
			l.loses(func() {
				if n.Add(1) == 1 {
					<-hold
				}
			})
			first := l.send(t.Context(), "s1", command, CommandOptions{})
			eventually(t, "the checkpoint", func() bool { return n.Load() == 1 })
			if late {
				if r := l.get(first); r.text != LateText {
					t.Fatalf("%+v", r)
				}
			}
			l.rt.EndClient(owner)
			answerTime = 5 * time.Second
			second := l.send(t.Context(), "s2", command, CommandOptions{})
			time.Sleep(100 * time.Millisecond)
			close(hold)
			if r := l.get(second); r.err != nil || !strings.Contains(r.text, "done") {
				t.Fatalf("%+v", r)
			}
			l.ran(1)
		})
	}
}

// The client of a call goes during a long checkpoint, so the call is given up. The
// same call must not hear that the work goes on.
func TestACallThatWasGivenUpDoesNotGoOn(t *testing.T) {
	const command = "echo x >> ran; echo done"
	l := newOnceLab(t)
	answerTime = 500 * time.Millisecond
	hold := make(chan bool)
	l.loses(func() { l.saved.Add(1); <-hold })
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	l.send(ctx, "s1", command, CommandOptions{})
	eventually(t, "the checkpoint", func() bool { return l.saved.Load() == 1 })
	leave()
	time.Sleep(50 * time.Millisecond)
	l.refused(l.get(l.send(t.Context(), "s2", command, CommandOptions{})), "Send exactly the same call again")
	close(hold)
	l.ran(0)
	if r := l.get(l.send(t.Context(), "s2", command, CommandOptions{})); r.err != nil || !strings.Contains(r.text, "done") {
		t.Fatalf("%+v", r)
	}
	l.ran(1)
}

// Less is allowed for a moment while the checkpoint for an approved command is saved.
// The owner is asked again, as for an approval that nobody has used yet.
func TestAnApprovalEndsWhenLessIsAllowedDuringTheCheckpoint(t *testing.T) {
	level := func(l *onceLab, to Level) {
		if err := l.rt.SetLevel(to, 0); err != nil {
			l.Fatal(err)
		}
	}
	start := func(t *testing.T) (l *onceLab, id string, call <-chan reply, hold chan bool) {
		l = newOnceLab(t)
		in := make(chan bool, 9)
		hold = make(chan bool)
		l.rt.SetChangeHooks(ChangeHooks{Before: func(_, _ string) error { in <- true; <-hold; return nil }})
		id, call = l.asks(push, CommandOptions{})
		l.decide(id, true, true)
		<-in
		return l, id, call, hold
	}
	for name, less := range map[string]func(*onceLab){
		"look": func(l *onceLab) { level(l, Look); level(l, Build) },
		"a role": func(l *onceLab) {
			l.rt.SetRoleLimits(&RoleLimits{Name: "r", Level: Build, Tools: []string{"read_file"}})
			l.rt.SetRoleLimits(nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			l, old, call, hold := start(t)
			less(l)
			close(hold)
			id := l.question()
			if id == old {
				t.Fatal("the old request is back")
			}
			l.ran(0)
			l.decide(id, true, true)
			if r := l.get(call); r.err != nil || !strings.Contains(r.text, "pushed") {
				t.Fatalf("%+v", r)
			}
			l.ran(1)
			l.noQuestion()
		})
	}
	t.Run("look stays", func(t *testing.T) { // The sandbox stops what the command must not do.
		l, _, call, hold := start(t)
		if !l.rt.SandboxActive() {
			t.Skip("no sandbox")
		}
		level(l, Look)
		close(hold)
		if r := l.get(call); r.err != nil {
			t.Fatalf("%+v", r)
		}
		l.noQuestion()
		l.ran(0)
	})
}

// The client goes when the work cannot be stopped any more. The same call gets the
// result, and nothing runs twice.
func TestTheResultOfWorkThatWasGivenUpTooLate(t *testing.T) {
	l := newOnceLab(t)
	var did atomic.Int32
	in, hold := make(chan bool, 2), make(chan bool)
	do := func(ctx context.Context, session string) <-chan reply {
		l.rt.Session(session, owner)
		out := make(chan reply, 1)
		go func() {
			text, err := l.rt.Once(ctx, session, Call{"write_file", "x", true}, func(context.Context) (string, error) {
				did.Add(1)
				in <- true
				<-hold
				return "written", nil
			})
			out <- reply{text: text, err: err}
		}()
		return out
	}
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	do(ctx, "s1")
	<-in
	leave()
	time.Sleep(50 * time.Millisecond)
	second := do(t.Context(), "s2")
	time.Sleep(50 * time.Millisecond)
	close(hold)
	if r := l.get(second); r.err != nil || !strings.Contains(r.text, "written") || did.Load() != 1 {
		t.Fatalf("%+v, and it ran %d times", r, did.Load())
	}
}

// The checkpoint before an answer takes very long. Gemini gets the late result, also
// twice, and then it can give the same answer to the next question.
func TestALateAnswerIsNotForTheNextQuestion(t *testing.T) {
	l := newOnceLab(t)
	answerTime, keepTime, fetchTime = 500*time.Millisecond, 20*time.Second, 20*time.Second
	s := l.rt.Session("s1", owner)
	started, err := RunCommandWith(t.Context(), l.rt, s, `printf 'Keep a? '; read a; printf 'Delete b? '; read b; echo "a=$a b=$b"`, CommandOptions{NeedsInput: true, WaitMs: 500})
	if err != nil {
		t.Fatal(err)
	}
	id := taskIDIn(t, started)
	hold := make(chan bool)
	l.loses(func() { <-hold })
	send := func() string {
		yes := "yes\n"
		text, err := l.rt.Once(t.Context(), "s1", Call{"manage_task", id + yes, true}, func(ctx context.Context) (string, error) {
			return ManageTaskContext(ctx, l.rt, s, "send_input", id, &yes)
		})
		return fmt.Sprint(text, err)
	}
	if text := send(); !strings.Contains(text, LateText) {
		t.Fatal(text)
	}
	close(hold)
	l.allOver(1)
	answerTime = 10 * time.Second
	for range 2 {
		if text := send(); !strings.Contains(text, "Delete b?") || strings.Contains(text, "b=yes") {
			t.Fatalf("%q", text)
		}
	}
	time.Sleep(doubleTime)
	if text := send(); !strings.Contains(text, "a=yes b=yes") {
		t.Errorf("%q", text)
	}
}

// The client goes after the command has started, and the same call comes again. A
// command whose result Gemini has is a new one.
func TestAStartedCommandWhoseClientHasGoneRunsOnce(t *testing.T) {
	const command = "echo x >> ran; sleep 0.4; echo done"
	l := newOnceLab(t)
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	first := l.send(ctx, "s1", command, CommandOptions{})
	eventually(t, "it runs", func() bool { _, err := os.Stat(filepath.Join(l.rt.Root(), "ran")); return err == nil })
	leave()
	l.get(first)
	if r := l.get(l.send(t.Context(), "s2", command, CommandOptions{})); r.err != nil || !strings.Contains(r.text, "task id") && !strings.Contains(r.text, "done") {
		t.Fatalf("%+v", r)
	}
	l.ran(1)
	time.Sleep(doubleTime)
	for n := 2; n < 4; n++ {
		if r := l.get(l.send(t.Context(), "s1", command, CommandOptions{})); r.err != nil || !strings.Contains(r.text, "done") {
			t.Fatalf("%+v", r)
		}
		l.ran(n)
	}
}
