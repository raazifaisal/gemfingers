//go:build unix

package runtime

import "testing"

func TestGeminiNamesTheApp(t *testing.T) {
	l := newOnceLab(t)
	l.rt.SetApproveInApp(true)
	l.rt.HoldMs = 1500
	r := l.get(l.send(t.Context(), "s1", push, CommandOptions{}))
	l.refused(r, undecided)
	l.refused(r, "in the GemFingers app, on the approval page")
	l.rt.SetPhonePage(false)
	l.refused(l.get(l.send(t.Context(), "s1", "git push origin other", CommandOptions{})), " in the GemFingers app or on the audit page (/web)")
	l.ran(0)
}
