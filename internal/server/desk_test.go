package server

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"gemfingers/internal/instance"
	"gemfingers/internal/touch"
)

func TestTheOwnerDecidesOnThisComputer(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	const command = "rm -rf x\n\x1b[2Jsecond line"
	var asked []string
	finger := func() error { return nil }
	handler := serveOn(t, Options{Connect: "public", PublicBase: "https://space.example", OwnerToken: "owner-password-ok",
		touch: func(_ context.Context, why string) error { asked = append(asked, why); return finger() }})
	handler.rt.RequestApproval("s", command, "why")
	get := func() (d instance.Detail) {
		t.Helper()
		s, _ := askState(t)
		if s.Waiting.N != 1 {
			t.Fatalf("what waits: %+v", s.Waiting)
		}
		text, err := instance.Control("request", url.Values{"id": {s.Waiting.First[0].ID}})
		if err != nil || json.Unmarshal([]byte(text), &d) != nil {
			t.Fatalf("%q %v", text, err)
		}
		return d
	}
	decide := func(d instance.Detail, approve string) (string, error) {
		return instance.Control("decide", url.Values{"id": {d.ID}, "hash": {d.Hash}, "approve": {approve}})
	}
	no := func(d instance.Detail, want string, questions int) {
		t.Helper()
		text, err := decide(d, "1")
		if err == nil || !strings.Contains(err.Error(), want) || len(asked) != questions {
			t.Fatalf("%q %v, %d questions; want %q", text, err, len(asked), want)
		}
		if n := len(handler.rt.PendingApprovals()); n != 1 {
			t.Fatalf("%d requests wait", n)
		}
	}

	d := get()
	if d.Kind != "command" || d.Text != "rm -rf x\n<U+001B>[2Jsecond line" || d.Reason != "why" || d.Folder == "" {
		t.Fatalf("%+v", d)
	}
	no(instance.Detail{ID: d.ID, Hash: "another"}, "The text has changed", 0)
	finger = func() error { return touch.ErrNo }
	no(d, "Not approved", 1)
	finger = func() error { return touch.ErrUnable }
	no(d, "cannot show the Touch ID question", 2)
	finger = func() error { handler.rt.RequestApproval("s", command, "another reason"); return nil }
	no(d, "The text has changed", 3)

	finger = func() error { return nil }
	if text, err := decide(get(), "1"); err != nil || !strings.HasPrefix(text, "Approved.") || len(asked) != 4 || asked[3] != "approve what Gemini asks: rm -rf x" {
		t.Fatalf("%q %v, asked %q", text, err, asked)
	}
	if s, _ := askState(t); s.Waiting.N != 0 {
		t.Fatalf("it still waits: %+v", s.Waiting)
	}
	if _, err := decide(d, "1"); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("a second time: %v", err)
	}

	// No needs no finger.
	handler.rt.RequestApproval("s", "another command", "why")
	if text, err := decide(get(), ""); err != nil || text != "Denied." || len(asked) != 4 {
		t.Fatalf("%q %v, %d questions", text, err, len(asked))
	}
}
