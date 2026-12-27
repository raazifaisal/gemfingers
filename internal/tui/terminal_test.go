package tui

import (
	"errors"
	"strings"
	"testing"
)

// In a window of 20x5, the owner must still see what he types and what happened.
func TestAVerySmallWindow(t *testing.T) {
	f := pretendServer(t)
	p := openPanel(f, 20, 5)
	p.show(pageSettings)
	p.pickSetting(t, "port")
	p.press("enter")
	for range 5 {
		p.press("backspace")
	}
	if p.press("9", "1", "2", "3"); !strings.Contains(plain(p.View()), "│ 9123") {
		t.Fatalf("the text is not in view:\n%s", plain(p.View()))
	}
	f.fail = errors.New("The port must be a number between 1 and 65535, and this one is not free.")
	p.press("enter")
	if view := checkFrame(t, p, "the error"); !strings.Contains(view, "│ 9123") || !strings.Contains(view, "! The port must") {
		t.Fatalf("no text or no error:\n%s", view)
	}
	p.press("pgdown")
	if view := plain(p.View()); !strings.Contains(view, "not free") {
		t.Errorf("the end of the error cannot be reached:\n%s", view)
	}
	if p.press("4"); !strings.Contains(plain(p.View()), "│ 91234") {
		t.Errorf("the text is not in view again:\n%s", plain(p.View()))
	}
	f.fail = nil
	p.press("backspace", "enter")
	if view := plain(p.View()); !strings.Contains(view, "✓ Saved") {
		t.Fatalf("no word about the change:\n%s", view)
	}
	saved := len(f.done)
	p.press("enter") // He has not seen the page, so this only takes the text away.
	if view := plain(p.View()); strings.Contains(view, "✓") || len(p.stack) > 0 || len(f.done) != saved || !strings.Contains(view, "▸") {
		t.Errorf("after the text:\n%s", view)
	}

	p.busy = "Asking the server. This can take a moment."
	if view := plain(p.View()); !strings.Contains(view, "Asking the server") || !strings.Contains(view, "▸") {
		t.Errorf("the panel works and does not say it:\n%s", view)
	}
	p.busy = ""
	p.say("", errors.New(strings.Repeat("very long ", 30)))
	if view := checkFrame(t, p, "a long error"); !strings.Contains(view, "…") {
		t.Errorf("nothing says that the error is longer:\n%s", view)
	}
	if p.press("q"); !p.done {
		t.Error("q does not close the panel")
	}

	p = openPanel(f, 20, 5)
	p.show(pageStatus)
	p.askStop()
	if view := checkFrame(t, p, "the question"); !strings.Contains(view, "▸ Cancel") {
		t.Errorf("the selected answer is not in view:\n%s", view)
	}
}

func TestLongButtonsShowThatTheyAreCut(t *testing.T) {
	rows, _ := renderButtons(nil, []buttonSpec{{label: "Start the server in this window", focused: true}}, 18)
	if got := plain(strings.Join(rows, "|")); !strings.Contains(got, "▸ Start the s…") || visibleWidth(got) != 18 {
		t.Errorf("%q", got)
	}
}
