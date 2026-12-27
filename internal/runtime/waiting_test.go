package runtime

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/config"
)

func waitingLab(t *testing.T) *Runtime {
	t.Helper()
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	cfg, err := config.Defaults()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := config.Write(cfg); err != nil {
		t.Fatal(err)
	}
	return New(1000, t.TempDir())
}

func TestWaitingShowsCommandsAndHosts(t *testing.T) {
	rt := waitingLab(t)
	rt.NoteBlockedHost("files.example")
	rt.NoteBlockedHost("other.example")
	item := rt.RequestApproval("s", "rm -rf build", "why")
	list := rt.Waiting()
	if len(list) != 3 || list[0].ID != item.ID || list[0].Kind != KindCommand || list[0].Text != "rm -rf build" {
		t.Fatalf("a command must come first: %+v", list)
	}
	// Newest first, like the commands. A host has no end.
	if h := list[1]; h.Kind != KindHost || h.Text != "other.example" || h.ID == "" || !h.Expires.IsZero() {
		t.Fatalf("host: %+v", h)
	}

	if _, err := rt.Decide(list[1].ID, false); err != nil {
		t.Fatal(err)
	}
	if got := rt.BlockedHosts(); len(got) != 1 || got[0].Host != "files.example" || slices.Contains(rt.Policy().AllowHosts, "other.example") {
		t.Fatalf("a denied host stays or is open: %+v", got)
	}
	if _, err := rt.Decide(list[1].ID, true); err != ErrRequestGone {
		t.Fatalf("a host that is not in the list any more: %v", err)
	}
	if !rt.DecideApproval(list[2].ID, true) || !slices.Contains(rt.Policy().AllowHosts, "files.example") {
		t.Fatal("DecideApproval must decide about a host too")
	}
}

// A choice that cannot be stored is not "expired": the owner must learn why.
func TestDecideSaysWhyAHostStaysClosed(t *testing.T) {
	rt := waitingLab(t)
	rt.NoteBlockedHost("files.example")
	if err := os.WriteFile(config.Path(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Decide(rt.Waiting()[0].ID, true); err == nil || err == ErrRequestGone || !strings.Contains(err.Error(), "still blocked") {
		t.Fatalf("got %v", err)
	}
	if _, err := rt.DecideRead("unknown", "", true); err != ErrRequestGone {
		t.Fatalf("an unknown ID with a reason: %v", err)
	}
	if _, err := rt.Decide("unknown", true); err != ErrRequestGone {
		t.Fatalf("got %v", err)
	}
}

// Only the approval of a command lets a command run.
func TestAnotherKindIsNoApprovalForACommand(t *testing.T) {
	rt := waitingLab(t)
	item := rt.RequestApproval("s", "rm -rf build", "why")
	rt.mu.Lock()
	item.Kind = KindRole
	rt.approvals[item.ID] = item
	rt.mu.Unlock()
	if !rt.DecideApproval(item.ID, true) {
		t.Fatal("not decided")
	}
	if _, ok := rt.ConsumeApproval("s", "rm -rf build"); ok {
		t.Fatal("the approval of a role ran a command")
	}
}

func TestRequestsWaitLongerWithThePhonePage(t *testing.T) {
	rt := waitingLab(t)
	rt.SetWebApproval(true, "http://127.0.0.1:7676/web")
	left := func(item Approval) time.Duration { return time.Until(item.Expires).Round(time.Minute) }
	ask := func() string {
		_, err := approveCommand(rt, rt.Session("s"), "rm -rf /", false)
		if err == nil {
			t.Fatal("not refused")
		}
		return err.Error()
	}
	if text := ask(); left(rt.Waiting()[0]) != 5*time.Minute || strings.Contains(text, "phone") {
		t.Fatalf("without the page: %v %s", left(rt.Waiting()[0]), text)
	}
	rt.SetPhonePage(true)
	text := ask()
	item := rt.Waiting()[0]
	if left(item) != 30*time.Minute {
		t.Fatalf("waits %v", left(item))
	}
	for _, want := range []string{item.ID, "on the approval page (saved on the owner's phone) or at http://127.0.0.1:7676/web", "exactly the same command again within 5 minutes"} {
		if !strings.Contains(text, want) {
			t.Fatalf("%q is missing in %s", want, text)
		}
	}
	// The address of the page is not in the text: he must use his own bookmark.
	if strings.Contains(text, "8444") || strings.Contains(text, "ts.net") {
		t.Fatalf("a link in the text for Gemini: %s", text)
	}
	_, err := rt.ApproveFile(t.Context(), "s", ".envrc", "use nix")
	if err == nil || !strings.Contains(err.Error(), "on the approval page (saved on the owner's phone) or at http://127.0.0.1:7676/web") {
		t.Fatalf("a file that starts programs: %v", err)
	}
	if !rt.DecideApproval(item.ID, true) {
		t.Fatal("not decided")
	}
	rt.mu.Lock()
	good := left(rt.approvals[item.ID])
	rt.mu.Unlock()
	if good != 5*time.Minute {
		t.Fatalf("an approval must stay good for 5 minutes, not %v", good)
	}
}

// A request keeps its ID when the reason changes, for example when a push has another
// commit now. The page compares the reason first, and this can happen right after it.
func TestTheReasonChangesAfterThePageLooked(t *testing.T) {
	rt := New(1000, t.TempDir())
	for _, approve := range []bool{true, false} {
		item := rt.RequestApproval("s1", "git push", "commit a")
		if again := rt.RequestApproval("s1", "git push", "commit b"); again.ID != item.ID {
			t.Fatal("another ID")
		}
		if _, err := rt.DecideRead(item.ID, "commit a", approve); err != ErrRequestChanged {
			t.Fatalf("the old reason: %v", err)
		}
		if list := rt.PendingApprovals(); len(list) != 1 || list[0].Reason != "commit b" {
			t.Fatalf("the request must still wait: %+v", list)
		}
		if _, err := rt.DecideRead(item.ID, "commit b", approve); err != nil || len(rt.PendingApprovals()) != 0 {
			t.Fatalf("the reason that he read: %v", err)
		}
		if _, ok := rt.ConsumeApproval("s1", "git push"); ok != approve {
			t.Fatalf("approve %v, allowed %v", approve, ok)
		}
	}
}
