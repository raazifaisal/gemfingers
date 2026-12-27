//go:build unix

package runtime

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// change is one call of a tool that changes something. It counts how often that happens.
func (l *onceLab) change(ctx context.Context, tool, text string, did *atomic.Int32, hold <-chan bool) <-chan reply {
	l.rt.Session("s1", owner)
	out := make(chan reply, 1)
	go func() {
		text, err := l.rt.Once(ctx, "s1", Call{tool, text, true}, func(ctx context.Context) (string, error) {
			if hold != nil {
				<-hold
			}
			did.Add(1)
			l.rt.Changed(ctx, "s1")
			return "did " + text, nil
		})
		out <- reply{text: text, err: err}
	}()
	return out
}

func (l *onceLab) says(call <-chan reply, want string) {
	l.Helper()
	if r := l.get(call); r.err != nil || !strings.Contains(r.text, want) {
		l.Fatalf("%+v, want %q", r, want)
	}
}

func (l *onceLab) times(did *atomic.Int32, want int32) {
	l.Helper()
	if got := did.Load(); got != want {
		l.Fatalf("it happened %d times, want %d", got, want)
	}
}

// Gemini sends each change twice. The second one comes when the first is over or still
// runs, and another change of the same step has begun and ended in between. When Gemini
// has seen the result, the same change is a new one.
func TestADoubleChangeHappensOnce(t *testing.T) {
	for _, tool := range []string{"write_file", "edit_file", "manage_task", "execute"} {
		for name, slow := range map[string]bool{"it is over": false, "it runs": true} {
			t.Run(tool+", "+name, func(t *testing.T) {
				l := newOnceLab(t)
				soonTime = 600 * time.Millisecond
				var a, b atomic.Int32
				hold := make(chan bool)
				if !slow {
					close(hold)
				}
				first := l.change(t.Context(), tool, "a", &a, hold)
				time.Sleep(20 * time.Millisecond)
				l.says(l.change(t.Context(), "write_file", "b", &b, nil), "did b")
				double, line := l.change(t.Context(), tool, "a", &a, hold), fetchedLine
				if slow {
					line = joinedLine
					time.Sleep(doubleTime + 200*time.Millisecond) // Nobody has an answer yet, so this one is no new one either.
					third := l.change(t.Context(), tool, "a", &a, hold)
					time.Sleep(50 * time.Millisecond)
					close(hold)
					l.says(third, joinedLine)
				}
				l.says(first, "did a")
				l.says(double, line)
				l.times(&a, 1)
				time.Sleep(soonTime)
				if r := l.get(l.change(t.Context(), tool, "a", &a, nil)); r.err != nil || r.text != "did a" {
					t.Fatalf("%+v", r)
				}
				l.times(&a, 2)
			})
		}
	}
}

// All calls of one step are late. Gemini does what the answer says and sends each of
// them again, also twice. None of them happens again because of the others.
func TestLateCallsOfOneStepHappenOnce(t *testing.T) {
	l := newOnceLab(t)
	answerTime, fetchTime = 300*time.Millisecond, 20*time.Second
	names, tools := []string{"a", "b", "c", "d"}, []string{"write_file", "run_command", "edit_file", "write_file"}
	var did [4]atomic.Int32
	var holds [4]chan bool
	var calls [4]<-chan reply
	for i := range names {
		holds[i] = make(chan bool)
		calls[i] = l.change(t.Context(), tools[i], names[i], &did[i], holds[i])
	}
	for _, call := range calls {
		l.says(call, LateText)
	}
	for i := range names {
		close(holds[i])
		eventually(t, "it happens", func() bool { return did[i].Load() == 1 })
	}
	l.allOver(len(names))
	for i := range names {
		l.says(l.change(t.Context(), tools[i], names[i], &did[i], nil), fetchedLine)
	}
	for i := range names {
		if tools[i] != "run_command" {
			l.says(l.change(t.Context(), tools[i], names[i], &did[i], nil), fetchedLine)
		}
		l.times(&did[i], 1)
	}
	time.Sleep(soonTime)
	l.says(l.change(t.Context(), "write_file", "a", &did[0], nil), "did a")
	l.times(&did[0], 2)
}

// The answer said "Not finished yet", then Gemini changes another file, and then it
// sends the first change again. That is a new one.
func TestAChangeAfterALateAnswerMakesItOld(t *testing.T) {
	l := newOnceLab(t)
	answerTime, fetchTime = 300*time.Millisecond, 20*time.Second
	var x, y atomic.Int32
	hold := make(chan bool)
	l.says(l.change(t.Context(), "write_file", "x", &x, hold), LateText)
	close(hold)
	l.allOver(1)
	l.says(l.change(t.Context(), "write_file", "y", &y, nil), "did y")
	l.says(l.change(t.Context(), "write_file", "x", &x, nil), "did x")
	l.times(&x, 2)
}

// The change is made, and then its client goes before it has the answer. The same call
// gets it, also twice.
func TestAChangeWhoseClientHasGoneHappensOnce(t *testing.T) {
	l := newOnceLab(t)
	var a, b atomic.Int32
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	hold := make(chan bool)
	first := l.change(ctx, "manage_task", "a", &a, hold)
	time.Sleep(soonTime + 50*time.Millisecond)
	leave()
	time.Sleep(50 * time.Millisecond)
	close(hold)
	l.get(first)
	l.says(l.change(t.Context(), "write_file", "b", &b, nil), "did b")
	time.Sleep(200 * time.Millisecond)
	for range 2 {
		l.says(l.change(t.Context(), "manage_task", "a", &a, nil), fetchedLine)
	}
	l.times(&a, 1)
	time.Sleep(soonTime)
	l.says(l.change(t.Context(), "manage_task", "a", &a, nil), "did a")
	l.times(&a, 2)
}

// One checkpoint was very slow. The next command that needs the owner still waits for him.
func TestAfterASlowCheckpointACallStillWaits(t *testing.T) {
	l := newOnceLab(t)
	l.rt.HoldMs = 3000
	l.saves(2700 * time.Millisecond)
	if r := l.get(l.send(t.Context(), "s1", "true", CommandOptions{})); r.err != nil {
		t.Fatal(r.err)
	}
	l.saves(0)
	id, call := l.asks(push, CommandOptions{})
	l.decide(id, true, true)
	l.says(call, "pushed")
	l.ran(1)
}

// Two equal calls that did not join come to the question again, after both have used an
// approval. One of them asks, and they do not wait for each other.
func TestTwoCallsDoNotWaitForEachOther(t *testing.T) {
	l := newOnceLab(t)
	l.rt.HoldMs = 2000
	s := l.rt.Session("s1", owner)
	id := l.rt.RequestApproval(s.ID, push, "x").ID
	calls := []*call{}
	l.rt.mu.Lock()
	l.rt.waits.calls = map[callKey][]*call{}
	for range 2 {
		c := &call{key: callKey{owner, "run_command", push}, began: time.Now(), asked: true, callers: 1, cancel: func() {}, done: make(chan struct{})}
		c.deadline = c.began.Add(2 * time.Second)
		l.rt.waits.calls[c.key] = append(l.rt.waits.calls[c.key], c)
		calls = append(calls, c)
	}
	l.rt.mu.Unlock()
	ctx, stop := context.WithTimeout(t.Context(), 4*time.Second)
	defer stop()
	next := make(chan bool, 2)
	for _, c := range calls {
		go func() {
			_, again, _ := l.rt.awaitOwner(ctx, c, &ownerNeeded{id: id, refused: context.Canceled, undecided: context.Canceled}, 0)
			next <- again
		}()
	}
	select {
	case again := <-next:
		if !again {
			t.Error("no call goes on")
		}
	case <-time.After(3 * time.Second):
		t.Error("they wait for each other")
	}
}
