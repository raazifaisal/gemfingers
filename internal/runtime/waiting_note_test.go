//go:build unix

package runtime

import (
	"strings"
	"testing"
	"time"
)

// Gemini writes in the chat that a request waits, and then the same call waits.
func TestGeminiHearsThatARequestWaits(t *testing.T) {
	l := newOnceLab(t)
	l.rt.SayWaiting(true)
	for _, call := range []<-chan reply{l.send(t.Context(), "s1", push, CommandOptions{}), l.send(t.Context(), "s2", push, CommandOptions{})} {
		r := l.get(call)
		if r.err != nil || !strings.Contains(r.text, "⏳ **Waiting for your approval:**") || !strings.Contains(r.text, "**For:**") || !strings.Contains(r.text, "send exactly the same command again") || r.took > 2*time.Second {
			t.Fatalf("the first answer: %+v", r)
		}
	}
	l.ran(0)
	time.Sleep(soonTime)
	id, second := l.asks(push, CommandOptions{})
	l.decide(id, true, true)
	if r := l.get(second); r.err != nil || !strings.Contains(r.text, "pushed") || strings.Contains(r.text, "⏳") {
		t.Fatalf("after his approval: %+v", r)
	}
	l.ran(1)
	l.noQuestion()
}

// He was faster than Gemini.
func TestTheOwnerDecidesBeforeTheCallWaits(t *testing.T) {
	for _, approve := range []bool{true, false} {
		l := newOnceLab(t)
		l.rt.SayWaiting(true)
		l.get(l.send(t.Context(), "s1", push, CommandOptions{}))
		l.decide(l.rt.PendingApprovals()[0].ID, approve, true)
		time.Sleep(keepTime + 100*time.Millisecond)
		r := l.get(l.send(t.Context(), "s1", push, CommandOptions{}))
		if l.noQuestion(); approve {
			if l.ran(1); r.err != nil || !strings.Contains(r.text, "pushed") {
				t.Fatalf("approved: %+v", r)
			}
			continue
		}
		l.refused(r, "The owner denied this command.")
		l.ran(0)
	}
}

func TestTheLineAfterAWait(t *testing.T) {
	l := newOnceLab(t)
	l.rt.SayWaiting(true)
	l.rt.HoldMs = 1500
	l.get(l.send(t.Context(), "s1", push, CommandOptions{}))
	time.Sleep(soonTime)
	r := l.get(l.send(t.Context(), "s1", push, CommandOptions{}))
	l.refused(r, undecided)
	l.refused(r, "⏳ **Waiting for your approval:**")
	l.refused(r, "in the GemFingers app, ")
	l.ran(0)
	l.decide(l.rt.PendingApprovals()[0].ID, true, false) // Now he must write "go on".
	l.rt.SetPhonePage(false)
	l.rt.SayWaiting(true)
	l.refused(l.get(l.send(t.Context(), "s1", "git push origin other", CommandOptions{})), " in the GemFingers app or on the audit page (/web), and then to write \"go on\"")
}
