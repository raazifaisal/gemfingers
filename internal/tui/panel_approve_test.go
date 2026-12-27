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

// He approves exactly what he sees.
func TestExactHidesNothing(t *testing.T) {
	for _, one := range [][2]string{
		{"rm -rf 🇮🇳", "rm -rf <U+1F1EE><U+1F1F3>"},
		{"rm 👍🏽", "rm 👍<U+1F3FD>"},
		{"rm ❤️", "rm ❤<U+FE0F>"},
		{"rm e\u0301", "rm e<U+0301>"},
		{"rm 很长 é\n\tok", "rm 很长 é\n    ok"},
		{"\u1100\u1100", "\u1100<U+1100>"},
		{"\x1b[2J", "<U+001B>[2J"},
	} {
		if got := exact(one[0]); got != one[1] {
			t.Errorf("%q is %q, not %q", one[0], got, one[1])
		}
	}
}

func TestAHostileRequestStaysInTheFrame(t *testing.T) {
	for what, text := range hostileNames {
		f := pretendServer(t)
		wants(f)
		part := string([]rune(text)[:min(len([]rune(text)), 200)]) // The server cuts these.
		f.report.State.Waiting.First[0].Why, f.report.State.Waiting.First[0].Text = part, part
		f.detail = instance.Detail{Kind: "command", Why: part, Before: []string{part}, Reason: part, Folder: part, Text: "rm -rf x\n# " + text, Hash: "h"}
		p := openPanel(f, 80, 24)
		p.show(pageLive)
		look := func(where string) {
			for _, line := range strings.Split(checkFrame(t, p, what+", "+where), "\n") {
				if simpleWidth(line) > p.width {
					t.Fatalf("%s, %s: %d columns in a simple terminal: %.200q", what, where, simpleWidth(line), line)
				}
			}
		}
		look("the list")
		p.press("enter")
		if len(p.stack) != 1 {
			t.Fatalf("%s: no question", what)
		}
		for range 5 {
			look("the request")
			p.press("pgdown")
		}
	}
}
