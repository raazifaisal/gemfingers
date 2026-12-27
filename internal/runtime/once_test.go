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
	"gemfingers/internal/toolerr"
)

// push needs the owner in every case, and the file "ran" gets one line for each run.
const push = "echo x >> ran; echo pushed; git push 2>/dev/null; true"

type reply struct {
	text string
	err  error
	took time.Duration
}

// onceLab is a server whose owner can approve from the phone. The times are short.
type onceLab struct {
	*testing.T
	rt    *Runtime
	saved atomic.Int32 // Checkpoints.
}

func newOnceLab(t *testing.T) *onceLab {
	t.Helper()
	for at, short := range map[*time.Duration]time.Duration{&runTime: 500 * time.Millisecond, &saveTime: 100 * time.Millisecond, &doubleTime: 500 * time.Millisecond, &soonTime: 100 * time.Millisecond, &lineTime: 400 * time.Millisecond, &keepTime: time.Second, &lookTime: 50 * time.Millisecond, &answerTime: answerTime, &fetchTime: 2 * time.Second} {
		old := *at
		*at = short
		t.Cleanup(func() { *at = old })
	}
	l := &onceLab{T: t, rt: newTestRuntime(t, 4000)}
	l.rt.SetWebApproval(true, "/web")
	l.rt.SetPhonePage(true)
	l.rt.SetChangeHooks(ChangeHooks{
		Before:    func(_, _ string) error { l.saved.Add(1); return nil },
		Uncovered: func(guard.Loss) string { return "" },
	})
	return l
}

// send is one call of a client in a session of the same connection.
func (l *onceLab) send(ctx context.Context, session, command string, opt CommandOptions) <-chan reply {
	l.rt.Session(session, owner)
	opt.WaitMs = 5000
	out := make(chan reply, 1)
	go func() {
		start := time.Now()
		text, err := l.rt.Once(ctx, session, Call{"run_command", command, !opt.Daemon && !opt.NeedsInput}, func(ctx context.Context) (string, error) {
			return RunCommandWith(ctx, l.rt, l.rt.Session(session), command, opt)
		})
		out <- reply{text, err, time.Since(start)}
	}()
	return out
}

func (l *onceLab) get(from <-chan reply) reply {
	l.Helper()
	select {
	case r := <-from:
		return r
	case <-time.After(10 * time.Second):
		l.Fatal("a call does not come back")
		return reply{}
	}
}

func (l *onceLab) refused(r reply, want string) {
	l.Helper()
	if r.err == nil || !strings.Contains(r.err.Error(), want) {
		l.Fatalf("want a refusal with %q, got %q %v", want, r.text, r.err)
	}
}

// undecided is what Gemini gets when the time of a wait is over.
const undecided = "The owner has not decided yet about this command ("

// asks sends a call that waits for the owner, and returns the ID of its request.
func (l *onceLab) asks(command string, opt CommandOptions) (id string, call <-chan reply) {
	l.Helper()
	call = l.send(l.Context(), "s1", command, opt)
	return l.question(), call
}

// question is the one request, when a call waits for it.
func (l *onceLab) question() (id string) {
	l.Helper()
	eventually(l.T, "a call waits", func() bool {
		list := l.rt.PendingApprovals()
		if len(list) != 1 {
			return false
		}
		id = list[0].ID
		l.rt.mu.Lock()
		defer l.rt.mu.Unlock()
		return l.rt.callWaitsLocked(id)
	})
	return id
}

func (l *onceLab) waiting(id string) {
	l.Helper()
	eventually(l.T, "a call waits", func() bool {
		l.rt.mu.Lock()
		defer l.rt.mu.Unlock()
		return l.rt.callWaitsLocked(id)
	})
}

func (l *onceLab) noQuestion() {
	l.Helper()
	if list := l.rt.PendingApprovals(); len(list) != 0 {
		l.Fatalf("requests: %+v", list)
	}
}

// saves makes each checkpoint take some time.
func (l *onceLab) saves(took time.Duration) {
	l.rt.SetChangeHooks(ChangeHooks{Before: func(_, _ string) error { l.saved.Add(1); time.Sleep(took); return nil }})
}

func (l *onceLab) decide(id string, approve, waits bool) {
	l.Helper()
	if got, err := l.rt.Decide(id, approve); err != nil || got != waits {
		l.Fatalf("a call waits: %v, want %v; %v", got, waits, err)
	}
}

func (l *onceLab) runs() int {
	data, _ := os.ReadFile(filepath.Join(l.rt.Workspace, "ran"))
	return strings.Count(string(data), "x")
}

func (l *onceLab) ran(want int) {
	l.Helper()
	time.Sleep(100 * time.Millisecond)
	if got := l.runs(); got != want {
		l.Fatalf("the command ran %d times, want %d", got, want)
	}
}

// Gemini sends every call twice. The first two wait for the owner, and one approval
// runs the command once.
func TestOneApprovalRunsADoubleCallOnce(t *testing.T) {
	for name, opt := range map[string]CommandOptions{"command": {}, "daemon": {Daemon: true}, "with input": {NeedsInput: true}} {
		t.Run(name, func(t *testing.T) {
			l := newOnceLab(t)
			id, first := l.asks(push, opt)
			time.Sleep(doubleTime + 100*time.Millisecond) // Also when the second one is late.
			double := l.send(t.Context(), "s2", push, opt)
			time.Sleep(200 * time.Millisecond)
			if l.question() != id || l.runs() != 0 {
				t.Fatal("it ran, or there is another request")
			}
			l.decide(id, true, true)
			a, b := l.get(first), l.get(double)
			if a.err != nil || b.err != nil || !strings.Contains(a.text, "pushed") || strings.Contains(a.text, joinedLine) || b.text != a.text+"\n\n"+joinedLine {
				t.Fatalf("%+v\n%+v", a, b)
			}
			l.ran(1)

			// Gemini sent it once more 2 seconds after it had run.
			late := l.get(l.send(t.Context(), "s3", push, opt))
			if late.err != nil || !strings.Contains(late.text, "pushed") || !strings.Contains(late.text, "Not run again") {
				t.Fatalf("%+v", late)
			}
			l.noQuestion()
			l.ran(1)
			time.Sleep(keepTime)
			l.asks(push, opt)
			l.ran(1)
		})
	}
}

// Two at the same moment, so that both are on the way to the question.
func TestTwoCallsAtTheSameMomentAreOneRequest(t *testing.T) {
	for name, opt := range map[string]CommandOptions{"command": {}, "daemon": {Daemon: true}, "with input": {NeedsInput: true}} {
		t.Run(name, func(t *testing.T) {
			l := newOnceLab(t)
			for range 5 {
				before := l.runs()
				first, double := l.send(t.Context(), "s1", push, opt), l.send(t.Context(), "s2", push, opt)
				id := l.question()
				time.Sleep(20 * time.Millisecond)
				l.decide(id, true, true)
				for _, r := range []reply{l.get(first), l.get(double)} {
					if r.err != nil || !strings.Contains(r.text, "pushed") {
						t.Fatalf("%+v", r)
					}
				}
				l.noQuestion()
				l.ran(before + 1)
				l.rt.Changed(t.Context(), "s1")
			}
		})
	}
}

// The owner approved after the time was over, and Gemini sends its next pair. The
// second one comes while the checkpoint for the first one is saved.
func TestADoubleCallAfterALateApproval(t *testing.T) {
	for name, opt := range map[string]CommandOptions{"command": {}, "daemon": {Daemon: true}, "with input": {NeedsInput: true}} {
		t.Run(name, func(t *testing.T) {
			l := newOnceLab(t)
			l.saves(300 * time.Millisecond)
			l.rt.HoldMs = 700
			l.refused(l.get(l.send(t.Context(), "s1", push, opt)), undecided)
			l.rt.HoldMs = 4000
			l.decide(l.rt.PendingApprovals()[0].ID, true, false)
			first := l.send(t.Context(), "s1", push, opt)
			time.Sleep(100 * time.Millisecond)
			double := l.send(t.Context(), "s2", push, opt)
			for _, r := range []reply{l.get(first), l.get(double)} {
				if r.err != nil || !strings.Contains(r.text, "pushed") {
					t.Fatalf("%+v", r)
				}
			}
			l.noQuestion()
			l.ran(1)
		})
	}
}

// The other one of the pair uses the approval while this call is on its way to the
// question. It must not leave a question behind for a command that runs already.
func TestACallThatComesTooLateForTheApproval(t *testing.T) {
	l := newOnceLab(t)
	l.rt.HoldMs = 500
	daemon := CommandOptions{Daemon: true}
	l.refused(l.get(l.send(t.Context(), "s1", push, daemon)), undecided)
	l.rt.HoldMs = 4000
	l.decide(l.rt.PendingApprovals()[0].ID, true, false)
	l.rt.Session("s2", owner)
	on, used, late := make(chan bool), make(chan bool), make(chan reply, 1)
	go func() {
		text, err := l.rt.Once(t.Context(), "s2", Call{"run_command", push, false}, func(ctx context.Context) (string, error) {
			close(on)
			<-used
			return RunCommandWith(ctx, l.rt, l.rt.Session("s2"), push, daemon)
		})
		late <- reply{text: text, err: err}
	}()
	<-on
	l.rt.SetChangeHooks(ChangeHooks{Before: func(_, _ string) error { close(used); time.Sleep(200 * time.Millisecond); return nil }})
	first := l.send(t.Context(), "s1", push, daemon)
	for _, r := range []reply{l.get(first), l.get(late)} {
		if r.err != nil || !strings.Contains(r.text, "pushed") {
			t.Fatalf("%+v", r)
		}
	}
	l.noQuestion()
	l.ran(1)
}

// Many at the same moment, so that the approval meets calls in every state.
func TestManyCallsAndOneApproval(t *testing.T) {
	l := newOnceLab(t)
	l.saves(20 * time.Millisecond)
	var all []<-chan reply
	for i := range 40 {
		if i == 20 {
			go l.rt.Decide(l.question(), true)
		}
		all = append(all, l.send(t.Context(), "s"+string(rune('a'+i%5)), push, CommandOptions{Daemon: true}))
		time.Sleep(time.Millisecond)
	}
	for _, one := range all {
		if r := l.get(one); r.err != nil || !strings.Contains(r.text, "pushed") {
			t.Errorf("%+v", r)
		}
	}
	l.ran(1)
	l.noQuestion()
}

// After the approved run, the same command is a new one as soon as Gemini did
// something else. This is the normal way of Git: rejected, pull, push.
func TestAPushAfterAPullAsksAgainAndRuns(t *testing.T) {
	const command = "cd w && git push origin main 2>&1"
	l := newOnceLab(t)
	if !l.rt.SandboxActive() {
		t.Skip("no sandbox")
	}
	keepTime = 30 * time.Second // The old result must go because of the pull, and not by its age.
	plain := func(command string) string {
		t.Helper()
		r := l.get(l.send(t.Context(), "s2", command, CommandOptions{}))
		if r.err != nil || !strings.Contains(r.text, "code 0") {
			t.Fatalf("%+v", r)
		}
		return r.text
	}
	plain(`set -e; G() { git -c user.name=a -c user.email=a@b.example "$@"; }
git init -q --bare -b main remote.git; git init -q -b main w; cd w; git remote add origin ../remote.git; echo 1 > a; git add a; G commit -qm one
cd ../remote.git; git fetch -q ../w main:main; cd ..; git clone -q remote.git other; cd other; echo 2 > b; git add b; G commit -qm two
cd ../remote.git; git fetch -q ../other main:main; cd ../w; echo 3 > c; git add c; G commit -qm three`)
	id, call := l.asks(command, CommandOptions{})
	l.decide(id, true, true)
	if r := l.get(call); r.err != nil || !strings.Contains(r.text, "rejected") {
		t.Fatalf("%+v", r)
	}
	if r := l.get(l.send(t.Context(), "s2", command, CommandOptions{})); !strings.Contains(r.text, "rejected") || !strings.Contains(r.text, "Not run again") {
		t.Fatalf("a double: %+v", r)
	}
	plain("cd w && git -c user.name=a -c user.email=a@b.example pull -q --rebase origin main")
	next, call := l.asks(command, CommandOptions{})
	if next == id {
		t.Fatal("the old request")
	}
	l.decide(next, true, true)
	if r := l.get(call); r.err != nil || !strings.Contains(r.text, "main -> main") || strings.Contains(r.text, "GemFingers") {
		t.Fatalf("%+v", r)
	}
	if log := plain("git --git-dir=remote.git log --format=%s main | tr '\\n' ' '"); !strings.Contains(log, "three two one") {
		t.Fatal(log)
	}
}

func TestAFileChangeOrInputMakesTheSameCommandANewOne(t *testing.T) {
	l := newOnceLab(t)
	keepTime = 30 * time.Second
	l.rt.Changed(t.Context(), "s1") // Before it: no reason.
	id, call := l.asks(push, CommandOptions{})
	l.rt.Changed(t.Context(), "s1") // During the wait: the run comes after it.
	double := l.send(t.Context(), "s2", push, CommandOptions{})
	time.Sleep(50 * time.Millisecond)
	l.decide(id, true, true)
	l.get(call)
	l.get(double)
	l.ran(1)
	l.rt.Session("x", "client:other")
	l.rt.Changed(t.Context(), "x") // Another client.
	if r := l.get(l.send(t.Context(), "s1", push, CommandOptions{})); !strings.Contains(r.text, "Not run again") {
		t.Fatalf("%+v", r)
	}
	l.rt.Changed(t.Context(), "s2")
	id, call = l.asks(push, CommandOptions{})
	l.decide(id, true, true)
	if r := l.get(call); r.err != nil || strings.Contains(r.text, "Not run again") {
		t.Fatalf("%+v", r)
	}
	l.ran(2)

	did := func() steps {
		l.rt.mu.Lock()
		defer l.rt.mu.Unlock()
		return l.rt.stepsLocked(owner)
	}
	before := did()
	shell := l.get(l.send(t.Context(), "s1", "read x", CommandOptions{Daemon: true}))
	yes := "y\n"
	if _, err := ManageTask(l.rt, l.rt.Session("s1"), "send_input", taskIDIn(t, shell.text), &yes); err != nil {
		t.Fatal(err)
	}
	if now := did(); now != (steps{commands: before.commands + 1, changes: before.changes + 1}) {
		t.Fatalf("a command and its input: %+v, before %+v", now, before)
	}
}

func TestADenialEndsTheWaitAndStays(t *testing.T) {
	const denied = "The owner denied this command. Do not send it again unless the owner asks."
	l := newOnceLab(t)
	id, first := l.asks(push, CommandOptions{})
	double := l.send(t.Context(), "s2", push, CommandOptions{})
	time.Sleep(50 * time.Millisecond)
	l.decide(id, false, true)
	for _, r := range []reply{l.get(first), l.get(double), l.get(l.send(t.Context(), "s3", push, CommandOptions{}))} {
		if r.err == nil || r.err.Error() != denied {
			t.Fatalf("%+v", r)
		}
	}
	l.noQuestion()
	// Another client, and another command, are other questions.
	if _, err := RunCommand(l.rt, l.rt.Session("x", "client:other"), push, false, 5000, false); err == nil || err.Error() == denied {
		t.Fatalf("%v", err)
	}
	l.rt.DecideApproval(l.rt.PendingApprovals()[0].ID, false)
	time.Sleep(keepTime)
	l.asks(push, CommandOptions{})
	l.ran(0)
}

func TestTheTimeOfAWait(t *testing.T) {
	l := newOnceLab(t)
	l.rt.HoldMs = 2000
	id, call := l.asks(push, CommandOptions{})
	r := l.get(call)
	want := undecided + "git push sends the project to another computer). Tell him in one sentence what it is for. Tell him to approve request " + id +
		" on the approval page (saved on the owner's phone) or at /web, and then to write \"go on\". Then send exactly the same command again."
	if r.err == nil || r.err.Error() != want {
		t.Fatalf("the text after the time: %v", r.err)
	}
	if r.took < 1300*time.Millisecond || r.took > 1700*time.Millisecond {
		t.Fatalf("it waited %s of 2 seconds, with 500 ms for the command and 100 ms for the checkpoint", r.took)
	}
	// Nobody waits now. The request is still open, and the approval is for the next call.
	l.decide(id, true, false)
	l.ran(0)
	if r := l.get(l.send(t.Context(), "s1", push, CommandOptions{})); r.err != nil || !strings.Contains(r.text, "pushed") {
		t.Fatalf("%+v", r)
	}
	l.ran(1)

	// A late approval leaves little time, and then the command goes on in the background.
	const slow = "sleep 1.5; echo x >> ran; git push 2>/dev/null; true"
	id, call = l.asks(slow, CommandOptions{})
	time.Sleep(1200 * time.Millisecond)
	l.decide(id, true, true)
	r = l.get(call)
	if r.err != nil || !strings.Contains(r.text, "running as a background task") || r.took > 2300*time.Millisecond {
		t.Fatalf("%+v", r)
	}
	if again := l.get(l.send(t.Context(), "s2", slow, CommandOptions{})); !strings.Contains(again.text, "It still runs as a background task with task id: ") || !strings.Contains(again.text, "Not run again") {
		t.Fatalf("%+v", again)
	}
	eventually(t, "the end of the command", func() bool { return l.runs() == 2 })
	l.ran(2)

	// Without room for a wait.
	l.rt.HoldMs = 500
	if r := l.get(l.send(t.Context(), "s1", "git push origin other", CommandOptions{})); r.took > 300*time.Millisecond {
		t.Fatalf("%+v", r)
	} else {
		l.refused(r, undecided)
	}
}

// The question about a push comes before the checkpoint. The call must end in time
// also when the approval comes in the last moment.
func TestTheCheckpointIsInTheTimeOfTheCall(t *testing.T) {
	const slow = "sleep 3; echo x >> ran; git push 2>/dev/null; true"
	late := call{deadline: time.Now().Add(-time.Second)} // After a checkpoint that was slower than ever.
	if ms := late.leftOf(3000); ms != leastMs {
		t.Fatalf("%d ms", ms)
	}
	l := newOnceLab(t)
	l.rt.HoldMs = 3000
	l.saves(800 * time.Millisecond)
	if r := l.get(l.send(t.Context(), "s1", "true", CommandOptions{})); r.err != nil { // Now its time is known.
		t.Fatal(r.err)
	}
	r := l.get(l.send(t.Context(), "s1", slow, CommandOptions{}))
	if l.refused(r, undecided); r.took < 1500*time.Millisecond || r.took > 1900*time.Millisecond {
		t.Fatalf("it waited %s of 3 seconds, with 500 ms for the command and 800 ms for the checkpoint", r.took)
	}
	id, call := l.asks(slow, CommandOptions{})
	time.Sleep(1550 * time.Millisecond)
	l.decide(id, true, true)
	if r := l.get(call); r.err != nil || !strings.Contains(r.text, "running as a background task") || r.took > 3200*time.Millisecond {
		t.Fatalf("%+v", r)
	}
	eventually(t, "the end of the command", func() bool { return l.runs() == 1 })
}

// late sends push twice, and its checkpoint takes until the test calls save. Both
// clients get an answer in time, and it says how to get the result.
func (l *onceLab) late(command string) (save func()) {
	l.Helper()
	hold := make(chan bool)
	l.rt.SetChangeHooks(ChangeHooks{Before: func(_, _ string) error { <-hold; return nil }})
	var calls [2]<-chan reply
	for i := range calls {
		calls[i] = l.send(l.Context(), []string{"s1", "s2"}[i], command, CommandOptions{})
		if strings.Contains(command, "git push") && i == 1 {
			l.decide(l.question(), true, true)
		}
	}
	for _, call := range calls {
		if r := l.get(call); r.err != nil || r.text != LateText || r.took < answerTime || r.took > answerTime+300*time.Millisecond {
			l.Fatalf("%+v", r)
		}
	}
	l.ran(0)
	return sync.OnceFunc(func() { close(hold) })
}

// A checkpoint can take any time, and it cannot be cut. The call ends in time all the
// same, its work goes on, and the same call gets the result, once or twice.
func TestACallThatNeedsTooLongEndsInTime(t *testing.T) {
	const plain = "echo x >> ran; echo pushed"
	for _, command := range []string{push, plain} {
		for _, after := range []time.Duration{0, 1300 * time.Millisecond} { // The second is longer than keepTime.
			l := newOnceLab(t)
			answerTime = 700 * time.Millisecond
			save := l.late(command)
			if after > 0 {
				save()
				time.Sleep(after)
				mustRun(t, l.rt, l.rt.Session("s1"), "echo other")
			}
			first, second := l.send(t.Context(), "s1", command, CommandOptions{}), l.send(t.Context(), "s2", command, CommandOptions{})
			time.Sleep(50 * time.Millisecond)
			save()
			for _, call := range []<-chan reply{first, second} {
				if r := l.get(call); r.err != nil || !strings.Contains(r.text, "pushed") || !strings.Contains(r.text, "ran once") && !strings.Contains(r.text, "one run") {
					t.Fatalf("%q after %s: %+v", command, after, r)
				}
			}
			l.ran(1)
			l.noQuestion()
			time.Sleep(keepTime + 100*time.Millisecond) // Now it is a new call.
			if command == push {
				l.asks(command, CommandOptions{})
				l.ran(1)
			} else if r := l.get(l.send(t.Context(), "s1", command, CommandOptions{})); r.err != nil {
				t.Fatal(r.err)
			} else {
				l.ran(2)
			}
		}
	}
}

func TestTheResultOfALateCallDoesNotWaitForEver(t *testing.T) {
	l := newOnceLab(t)
	answerTime = 700 * time.Millisecond
	l.late(push)()
	eventually(t, "the end", func() bool { return l.runs() == 1 })
	time.Sleep(fetchTime + 200*time.Millisecond)
	l.asks(push, CommandOptions{})
}

// When the late work fails, the same call is a new one. And when the connection of
// Gemini has ended, the work does not begin any more.
func TestALateCallThatRunsNothing(t *testing.T) {
	l := newOnceLab(t)
	answerTime = 700 * time.Millisecond
	save := l.late(push)
	l.rt.EndClient(owner)
	save()
	time.Sleep(300 * time.Millisecond)
	l.ran(0)
	l.rt.SetChangeHooks(ChangeHooks{})
	l.asks(push, CommandOptions{}) // The approval has ended with the connection.
	l.ran(0)
}

// A client on this computer waits as long as it takes.
func TestALocalCallHasNoLimit(t *testing.T) {
	l := newOnceLab(t)
	answerTime = 200 * time.Millisecond
	l.rt.SetWebApproval(false, "")
	l.saves(600 * time.Millisecond)
	if r := l.get(l.send(t.Context(), "s1", "echo done", CommandOptions{})); r.err != nil || !strings.Contains(r.text, "done") || strings.Contains(r.text, LateText) {
		t.Fatalf("%+v", r)
	}
}

// The owner has no phone, or the page goes off, or his last phone goes: nothing
// waits for an answer that cannot come.
func TestNothingWaitsWithoutAPhone(t *testing.T) {
	const onThisMac = "Ask the owner to press Approve once for request "
	l := newOnceLab(t)
	var phones atomic.Bool
	l.rt.OnLook(func() { l.rt.SetPhonePage(phones.Load()) }) // It was removed while nothing waited.
	r := l.get(l.send(t.Context(), "s1", push, CommandOptions{}))
	if l.refused(r, onThisMac); r.took > 300*time.Millisecond || strings.Contains(r.err.Error(), "phone") {
		t.Fatalf("%+v", r)
	}
	if left := time.Until(l.rt.PendingApprovals()[0].Expires); left > approvalTTL {
		t.Fatalf("the request waits %s", left)
	}
	for name, off := range map[string]func(){
		"the last phone goes": func() { phones.Store(false) },
		"the page goes off":   func() { l.rt.OnLook(nil); l.rt.SetPhonePage(false) },
	} {
		phones.Store(true)
		l.rt.OnLook(func() { l.rt.SetPhonePage(phones.Load()) })
		_, first := l.asks(push, CommandOptions{})
		double := l.send(t.Context(), "s2", push, CommandOptions{})
		time.Sleep(100 * time.Millisecond)
		start := time.Now()
		off()
		for _, call := range []<-chan reply{first, double} {
			l.refused(l.get(call), onThisMac)
		}
		if took := time.Since(start); took > 300*time.Millisecond {
			t.Errorf("%s: it took %s", name, took)
		}
	}
	l.decide(l.rt.PendingApprovals()[0].ID, true, false)
	if r := l.get(l.send(t.Context(), "s1", push, CommandOptions{})); r.err != nil {
		t.Fatalf("%+v", r)
	}
	l.ran(1)
}

// What the command would delete can change while the owner reads and approves.
func TestAnApprovalIsForTheReasonThatHeRead(t *testing.T) {
	const command = "rm -rf data; echo x >> ran"
	l := newOnceLab(t)
	var why atomic.Value
	why.Store("data/a.bin")
	l.rt.SetChangeHooks(ChangeHooks{Uncovered: func(guard.Loss) string { return why.Load().(string) }})
	if err := os.Mkdir(filepath.Join(l.rt.Workspace, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	id, call := l.asks(command, CommandOptions{})
	why.Store("data/thesis.mov")
	l.decide(id, true, true)
	next := ""
	eventually(t, "a new question", func() bool {
		list := l.rt.PendingApprovals()
		if len(list) == 1 {
			next = list[0].ID
		}
		return len(list) == 1 && next != id && list[0].Reason == "data/thesis.mov"
	})
	l.ran(0)
	l.waiting(next)

	// Another call with this command, for the same open request: it gets the new reason.
	why.Store("data/more")
	if _, err := RunCommand(l.rt, l.rt.Session("s2", owner), command, false, 5000, false); err == nil {
		t.Fatal("it ran")
	}
	if list := l.rt.PendingApprovals(); len(list) != 1 || list[0].ID != next || list[0].Reason != "data/more" {
		t.Fatalf("%+v", list)
	}
	l.decide(next, true, true)
	if r := l.get(call); r.err != nil {
		t.Fatalf("%+v", r)
	}
	l.ran(1)
	l.noQuestion()
}

func TestAnApprovalAfterTheClientHasGoneRunsNothing(t *testing.T) {
	l := newOnceLab(t)
	ctx, leave := context.WithCancel(t.Context())
	call := l.send(ctx, "s1", push, CommandOptions{})
	id := l.question()
	leave()
	if r := l.get(call); !errors.Is(r.err, context.Canceled) {
		t.Fatalf("%+v", r)
	}
	l.decide(id, true, false)
	l.ran(0)
	if r := l.get(l.send(t.Context(), "s2", push, CommandOptions{})); r.err != nil { // As if he had written "go on".
		t.Fatalf("%+v", r)
	}
	l.ran(1)
}

// The checkpoint takes time, and the client can go in this moment too.
func TestAClientThatGoesDuringTheCheckpoint(t *testing.T) {
	l := newOnceLab(t)
	ctx, leave := context.WithCancel(t.Context())
	l.rt.SetChangeHooks(ChangeHooks{Before: func(_, _ string) error { leave(); time.Sleep(50 * time.Millisecond); return nil }})
	call := l.send(ctx, "s1", push, CommandOptions{})
	id := l.question()
	l.decide(id, true, true)
	l.get(call)
	l.ran(0)
	l.rt.SetChangeHooks(ChangeHooks{})
	if r := l.get(l.send(t.Context(), "s1", push, CommandOptions{})); r.err != nil {
		t.Fatalf("the approval is lost: %v", r.err)
	}
	l.ran(1)
}

// One of the two clients goes, whichever it is. The other one still gets the result.
func TestOneOfTwoClientsGoes(t *testing.T) {
	for _, goes := range []int{0, 1} {
		l := newOnceLab(t)
		var id string
		var calls [2]<-chan reply
		var leave [2]context.CancelFunc
		for i := range calls {
			var ctx context.Context
			ctx, leave[i] = context.WithCancel(t.Context())
			defer leave[i]()
			calls[i] = l.send(ctx, "s1", push, CommandOptions{})
			id = l.question()
			time.Sleep(50 * time.Millisecond)
		}
		leave[goes]()
		time.Sleep(50 * time.Millisecond)
		l.decide(id, true, true)
		if r := l.get(calls[1-goes]); r.err != nil || !strings.Contains(r.text, "pushed") {
			t.Fatalf("client %d went: %+v", goes, r)
		}
		l.ran(1)
	}
}

func TestWhatEndsAWaitAtOnce(t *testing.T) {
	for name, one := range map[string]struct {
		end  func(l *onceLab)
		want string
	}{
		"stop": {func(l *onceLab) { l.rt.StopWaiting() }, "The server is stopping"},
		"kill": {func(l *onceLab) { l.rt.KillAll() }, "The server is stopping"},
		"look": {func(l *onceLab) { _ = l.rt.SetLevel(Look, 0) }, "the level is look, so what waited for the owner does not run"},
		"a role": {func(l *onceLab) {
			l.rt.SetRoleLimits(&RoleLimits{Name: "r", Level: Build, Tools: []string{"read_file"}})
		}, `The role "r" does not have the tool run_command`},
		"less space": {func(l *onceLab) { l.rt.SetRoleLimits(&RoleLimits{Name: "r", Level: Build, Folders: []string{"src"}}) }, "less is allowed now"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newOnceLab(t)
			if !l.rt.SandboxActive() {
				t.Skip("no sandbox")
			}
			id, first := l.asks(push, CommandOptions{})
			double := l.send(t.Context(), "s2", push, CommandOptions{})
			time.Sleep(50 * time.Millisecond)
			start := time.Now()
			one.end(l)
			for _, call := range []<-chan reply{first, double} {
				l.refused(l.get(call), one.want)
			}
			if took := time.Since(start); took > 300*time.Millisecond {
				t.Errorf("it took %s", took)
			}
			_, _ = l.rt.Decide(id, true)
			l.ran(0)
		})
	}
}

// A higher level, and a decision about something else, are no reason to stop.
func TestAWaitGoesOnWhenOtherThingsChange(t *testing.T) {
	l := newOnceLab(t)
	id, call := l.asks(push, CommandOptions{})
	other := l.rt.RequestApproval("s1", "git push other", "why")
	l.decide(other.ID, true, false)
	if err := l.rt.SetLevel(Build, time.Hour); err != nil {
		t.Fatal(err)
	}
	before := l.saved.Load()
	l.decide(id, true, true)
	if r := l.get(call); r.err != nil {
		t.Fatalf("%+v", r)
	}
	if l.saved.Load() != before+1 {
		t.Error("no new checkpoint after the wait")
	}
	l.ran(1)
}

// While calls wait, the server does everything else as fast as always.
func TestAWaitHoldsNothing(t *testing.T) {
	l := newOnceLab(t)
	var calls []<-chan reply
	for i := range maxRunning + 4 { // More than commands may run at the same time.
		calls = append(calls, l.send(t.Context(), "s1", push+strings.Repeat(" ", i+1), CommandOptions{}))
	}
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	if r := l.get(l.send(t.Context(), "s1", "echo other", CommandOptions{})); r.err != nil || !strings.Contains(r.text, "other") {
		t.Fatalf("%+v", r)
	}
	end, err := l.rt.Change("write_file", filepath.Join(l.rt.Workspace, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	end()
	if err := l.rt.SetLevel(Look, 0); err != nil { // It waits for each change that has begun.
		t.Fatal(err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("it took %s", took)
	}
	for _, call := range calls {
		l.refused(l.get(call), "the level is look")
	}
	l.ran(0)
}

// Without a question of the owner, only a call that comes while the first one still
// runs, and soon, is the same call.
func TestADoubleCallJoinsTheFirstOne(t *testing.T) {
	const command = "echo x >> ran; sleep 0.8; echo done"
	l := newOnceLab(t)
	first := l.send(t.Context(), "s1", command, CommandOptions{})
	time.Sleep(50 * time.Millisecond)
	double := l.send(t.Context(), "s2", command, CommandOptions{})
	a, b := l.get(first), l.get(double)
	if a.err != nil || !strings.Contains(a.text, "done") || b.text != a.text+"\n\n"+joinedLine {
		t.Fatalf("%+v\n%+v", a, b)
	}
	l.ran(1)
	if r := l.get(l.send(t.Context(), "s2", command, CommandOptions{})); r.err != nil || strings.Contains(r.text, "GemFingers") {
		t.Fatalf("a call after the end is a new one: %+v", r)
	}
	l.ran(2)

	first = l.send(t.Context(), "s1", command, CommandOptions{})
	time.Sleep(doubleTime + 50*time.Millisecond)
	second := l.send(t.Context(), "s1", command, CommandOptions{})
	l.get(first)
	l.get(second)
	l.ran(4)

	for i, opt := range []CommandOptions{{Daemon: true}, {NeedsInput: true}} {
		first, second = l.send(t.Context(), "s1", command, opt), l.send(t.Context(), "s1", command, opt)
		l.get(first)
		l.get(second)
		time.Sleep(time.Second)
		l.ran(6 + 2*i)
	}

	l.rt.Session("x", "client:other")
	first = l.send(t.Context(), "s1", command, CommandOptions{})
	text, err := l.rt.Once(t.Context(), "x", Call{"run_command", command, true}, func(ctx context.Context) (string, error) {
		return RunCommandWith(ctx, l.rt, l.rt.Session("x"), command, CommandOptions{WaitMs: 5000})
	})
	if err != nil || strings.Contains(text, joinedLine) {
		t.Fatalf("another client: %q %v", text, err)
	}
	l.get(first)
	l.ran(10)
}

// A test that starts again after an edit must not get the result from before the edit.
func TestADoubleCallAfterAnEditIsANewOne(t *testing.T) {
	const command = "cat version; echo x >> ran; sleep 0.3"
	l := newOnceLab(t)
	write := func(text string) {
		if err := os.WriteFile(filepath.Join(l.rt.Workspace, "version"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		l.rt.Changed(t.Context(), "s2")
	}
	write("OLD")
	first := l.send(t.Context(), "s1", command, CommandOptions{})
	eventually(t, "the start", func() bool { return l.runs() == 1 })
	l.get(l.send(t.Context(), "s1", "true", CommandOptions{})) // Another command is no change.
	double := l.send(t.Context(), "s2", command, CommandOptions{})
	time.Sleep(20 * time.Millisecond)
	write("NEW")
	next := l.send(t.Context(), "s1", command, CommandOptions{})
	a, b, c := l.get(first), l.get(double), l.get(next)
	if !strings.Contains(a.text, "OLD") || !strings.Contains(b.text, joinedLine) || !strings.Contains(c.text, "NEW") || strings.Contains(c.text, joinedLine) {
		t.Fatalf("%+v\n%+v\n%+v", a, b, c)
	}
	l.ran(2)
}

// Nobody knows before its end whether a script changes files. So its double joins, also
// when it only reads and another tool has changed a file. After that, it is a new run.
func TestADoubleScriptThatChangesFilesRunsOnce(t *testing.T) {
	l := newOnceLab(t)
	soonTime = 600 * time.Millisecond
	l.rt.Session("s1", owner)
	l.rt.Session("s2", owner)
	runs, changes, changed := 0, true, make(chan bool, 2)
	call := func(session string) <-chan string {
		out := make(chan string, 1)
		go func() {
			text, err := l.rt.Once(t.Context(), session, Call{"execute", "x", true}, func(ctx context.Context) (string, error) {
				runs++
				if changes {
					l.rt.Changed(InScript(ctx), session)
				}
				changed <- true
				time.Sleep(200 * time.Millisecond)
				return "end", ctx.Err()
			})
			out <- text + fmt.Sprint(err)
		}()
		return out
	}
	first := call("s1")
	<-changed
	double := call("s2")
	if a, b := <-first, <-double; a != "end<nil>" || !strings.Contains(b, joinedLine) || runs != 1 {
		t.Fatalf("%q %q, %d runs", a, b, runs)
	}
	double = call("s2") // It comes when the first one has just ended.
	if b := <-double; !strings.Contains(b, fetchedLine) || runs != 1 {
		t.Fatalf("%q, %d runs", b, runs)
	}
	time.Sleep(soonTime)
	changes = false // It only reads.
	first = call("s1")
	<-changed
	l.rt.Changed(t.Context(), "s2") // Another tool did this.
	double = call("s2")
	<-first
	if b := <-double; !strings.Contains(b, joinedLine) || runs != 2 {
		t.Fatalf("%q, %d runs", b, runs)
	}
	time.Sleep(soonTime)
	if b := <-call("s2"); b != "end<nil>" || runs != 3 {
		t.Fatalf("%q, %d runs", b, runs)
	}
}

// A command that Gemini stopped after the approval is not a result to give again.
func TestAStoppedCommandCanBeAskedForAgain(t *testing.T) {
	const command = "echo x >> ran; git push 2>/dev/null; sleep 60"
	l := newOnceLab(t)
	id, call := l.asks(command, CommandOptions{Daemon: true})
	l.decide(id, true, true)
	mustManage(t, l.rt, l.rt.Session("s1"), "kill", taskIDIn(t, l.get(call).text))
	l.asks(command, CommandOptions{Daemon: true})
}

func TestABugFreesTheCallsThatFollow(t *testing.T) {
	l := newOnceLab(t)
	in, out := make(chan bool), make(chan error, 2)
	call := func(run func(context.Context) (string, error)) {
		_, err := l.rt.Once(t.Context(), "s1", Call{"execute", "x", true}, run)
		out <- err
	}
	go call(func(context.Context) (string, error) { in <- true; time.Sleep(100 * time.Millisecond); panic("bug") })
	<-in
	go call(func(context.Context) (string, error) { return "", toolerr.New("a second run") })
	select {
	case err := <-out:
		if err == nil || !strings.Contains(err.Error(), "bug in GemFingers") {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("it hangs")
	}
}
