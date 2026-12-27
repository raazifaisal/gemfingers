package tui

import (
	"slices"
	"strings"
	"testing"

	"gemfingers/internal/instance"
)

func wants(f *pretend) {
	f.report.State.Touch = true
	f.report.State.Waiting = instance.Requests{N: 1, First: []instance.Request{{ID: "r1", Kind: "command", Why: "Publish the fix", Text: "git push  origin main"}}}
	f.detail = instance.Detail{Kind: "command", Why: "Publish the fix", Before: []string{"Run the tests"}, Reason: "git push sends the project to another computer", Folder: "/code/one", Text: "git push  origin main\necho done", Hash: "h1"}
}

func TestTheOwnerDecidesInTheApp(t *testing.T) {
	for _, page := range []int{pageStatus, pageLive} {
		f := pretendServer(t)
		wants(f)
		p := openPanel(f, 110, 40)
		p.show(page)
		if view := p.words(); !strings.Contains(view, "Gemini waits for your approval") || !strings.Contains(view, "Gemini says: Publish the fix") {
			t.Fatalf("the page:\n%s", view)
		}
		p.press("enter")
		view := plain(p.View())
		for _, want := range []string{"Do you approve this?", "Gemini says: Publish the fix", "Just before: Run the tests", "git push  origin main", "echo done", "git push sends the project", "/code/one"} {
			if !strings.Contains(view, want) {
				t.Errorf("%q is not on the screen:\n%s", want, view)
			}
		}
		// The first Enter changes nothing.
		if p.press("enter"); len(p.stack) != 0 || len(f.done) != 0 {
			t.Fatalf("%d screens, %q", len(p.stack), f.done)
		}
		p.press("enter", "left", "enter")
		p.press("enter", "left", "left", "enter")
		if want := []string{"decide r1 h1 false", "decide r1 h1 true"}; !slices.Equal(f.done, want) || !strings.Contains(plain(p.View()), "The server has decided.") {
			t.Fatalf("%q, want %q:\n%s", f.done, want, plain(p.View()))
		}
	}
}

// Decided on the phone, so the question goes away.
func TestARequestThatIsOverLeavesTheScreen(t *testing.T) {
	f := pretendServer(t)
	wants(f)
	p := openPanel(f, 110, 40)
	p.show(pageStatus)
	p.press("enter")
	if len(p.stack) != 1 {
		t.Fatal("no question")
	}
	f.report.State.Waiting = instance.Requests{}
	p.run(p.ask())
	if view := plain(p.View()); len(p.stack) != 0 || !strings.Contains(view, "This request is over.") {
		t.Fatalf("%d screens:\n%s", len(p.stack), view)
	}
	p.press("enter")
	if len(f.done) != 0 {
		t.Fatalf("Enter was for what came to its place: %q", f.done)
	}
}

func TestWrapExactKeepsEveryLetter(t *testing.T) {
	text := "a  b   c" + strings.Repeat(" ", 30) + "很长的命令 end  "
	if got := strings.Join(wrapExact(text, 7), ""); got != text {
		t.Errorf("%q became %q", text, got)
	}
	for _, line := range wrapExact(text, 7) {
		if visibleWidth(line) > 7 {
			t.Errorf("too wide: %q", line)
		}
	}
}
