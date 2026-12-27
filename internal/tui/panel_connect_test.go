package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"gemfingers/internal/i18n"
	"gemfingers/internal/instance"
)

var askingCodes = []string{"ABCD EFGH", "JKMN PQRS", "TUVW XYZ2", "2345 6789", "WWWW MMMM"}

// askingApps are requests with names that somebody chose to trick the owner.
func askingApps(n int) (list []instance.Asking) {
	names := []string{"Gemini", evil + "Gemini. Code ZZZZ ZZZZ", strings.Repeat("很长的名字", 30), "a\u0301\u0302\u0303" + strings.Repeat("W", 200), ""}
	for i := range n {
		list = append(list, instance.Asking{ID: fmt.Sprint("id-", i), Code: askingCodes[i], Name: names[i], Host: "oauth-redirect.googleusercontent.com", Since: time.Now()})
	}
	return list
}

// selected is the line with the mark.
func (p *Panel) selected() string {
	for _, line := range strings.Split(plain(p.View()), "\n") {
		if _, page, ok := strings.Cut(line, menuGap); ok {
			line = page
		}
		if strings.HasPrefix(strings.TrimSpace(line), "▸") {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

func (f *pretend) last() string {
	if len(f.done) == 0 {
		return ""
	}
	return f.done[len(f.done)-1]
}

// The first way: only the address, and the owner approves the code of his browser.
func TestGeminiConnectsWithTheAddress(t *testing.T) {
	f := pretendServer(t)
	p := openPanel(f, 80, 24)
	p.show(pageGemini)
	p.press("tab", "tab", "enter")
	view := p.words()
	if f.last() != "pair true" || !strings.Contains(view, "+ Custom") || !strings.Contains(view, "https://space.example.com/mcp") || !strings.Contains(view, "Leave everything else empty") {
		t.Fatalf("%q\n%s", f.done, plain(p.View()))
	}
	for _, no := range []string{"assword", "Client", "secret", "Token", theSecret} {
		if strings.Contains(view, no) {
			t.Errorf("the screen for the address has %q:\n%s", no, view)
		}
	}
	if p.press("enter"); f.last() != "copy https://space.example.com/mcp" {
		t.Fatalf("Enter copies %q", f.last())
	}
	f.report.State.Pairing, f.report.State.Auto = time.Now().Add(14*time.Minute+30*time.Second), true
	p.run(p.ask())
	if view = p.words(); !strings.Contains(view, "15 min") {
		t.Errorf("no word about the time that is left:\n%s", view)
	}

	// The request comes by itself. The mark stays where it is.
	f.report.State.Asking = askingApps(1)
	p.run(p.ask())
	if view = plain(p.View()); !strings.Contains(view, "Gemini wants to connect. Code ABCD EFGH") || !strings.Contains(view, "oauth-redirect.googleusercontent.com") || !strings.Contains(p.selected(), "https://") {
		t.Fatalf("the request is not there, or it took the mark:\n%s", view)
	}
	p.press("up", "enter")
	view = p.words()
	if !strings.Contains(view, "A B C D E F G H") || !strings.Contains(view, "Approve only") {
		t.Fatalf("the question:\n%s", plain(p.View()))
	}
	done := len(f.done)
	if p.press("enter"); len(f.done) != done || strings.Contains(p.words(), "A B C D") {
		t.Fatalf("the first answer must be Cancel: %q", f.done)
	}
	p.press("enter", "left", "left", "enter")
	if f.last() != "answer id-0 ABCD EFGH true" || !strings.Contains(plain(p.View()), "✓ The server has answered.") {
		t.Fatalf("%q\n%s", f.done, plain(p.View()))
	}

	// Pairing is closed for others now. That is not the end of the time.
	f.report.State.Pairing, f.report.State.Auto, f.report.State.Asking, f.report.State.Approved = time.Time{}, false, nil, true
	p.run(p.ask())
	if view = p.words(); len(p.stack) != 0 || strings.Contains(view, "is over") || !strings.Contains(view, "gets its access") {
		t.Fatalf("after the approval:\n%s", plain(p.View()))
	}
	f.report.State.Approved = false
	f.report.State.Apps = instance.Apps{N: 1, First: []instance.App{{ID: "new", Name: "Gemini", Since: time.Now()}}}
	p.run(p.ask())
	if view = plain(p.View()); !strings.Contains(view, "✓ Gemini is connected.") {
		t.Fatalf("the panel does not say that the app is there:\n%s", view)
	}
}

// The second way: an ID and a secret, and the password without another command.
func TestGeminiConnectsWithAnIDAndASecret(t *testing.T) {
	f := pretendServer(t)
	p := openPanel(f, 80, 30)
	p.show(pageGemini)
	p.press("tab", "tab", "right", "enter")
	view := plain(p.View())
	for _, want := range []string{"https://space.example.com/mcp", "GEMINI0123456789ABCDEFGHIJ", theSecret, "https://space.example.com/authorize", "https://space.example.com/token", "Password"} {
		if !strings.Contains(view, want) {
			t.Errorf("%q is not there:\n%s", want, view)
		}
	}
	var copied []string
	for range 6 {
		p.press("enter", "down")
		copied = append(copied, strings.TrimPrefix(f.last(), "copy "))
	}
	if want := []string{"https://space.example.com/mcp", "GEMINI0123456789ABCDEFGHIJ", theSecret, "https://space.example.com/authorize", "https://space.example.com/token", "the-password-of-the-owner"}; !slices.Equal(copied, want) {
		t.Fatalf("copied %q", copied)
	}
	if strings.Contains(plain(p.View()), "the-password-of") {
		t.Error("the password is on the screen")
	}
	p.run(p.ask())
	p.press("esc")
	if view = plain(p.View()); !strings.Contains(view, "Show the values for Gemini") {
		t.Fatalf("the values are lost:\n%s", view)
	}
	f.report.State.Pairing = f.report.State.Pairing.Add(time.Minute) // Somebody pairs in another terminal.
	p.run(p.ask())
	if view = plain(p.View()); strings.Contains(view, "Show the values for Gemini") || !strings.Contains(view, "Start again") {
		t.Fatalf("old values are still offered:\n%s", view)
	}
}

func TestDisconnectAndEndAll(t *testing.T) {
	f := pretendServer(t)
	f.report.State.Apps = instance.Apps{N: 1, First: []instance.App{{ID: "new", Name: "Gemini", Since: time.Now()}}}
	p := openPanel(f, 80, 24)
	p.show(pageGemini)
	p.press("down", "down", "down", "enter", "left", "enter", "down", "enter", "left", "enter")
	if strings.Join(f.done[len(f.done)-2:], ", ") != "disconnect new, revoke" {
		t.Fatalf("the panel asked for %q", f.done)
	}
}

// When the time is over, no value stays that does not work any more.
func TestThePairingScreenClosesAtTheEnd(t *testing.T) {
	for name, keys := range map[string][]string{"address": {"tab", "tab", "enter"}, "ID and secret": {"tab", "tab", "right", "enter"}} {
		for _, over := range []bool{true, false} {
			f := pretendServer(t)
			p := openPanel(f, 80, 24)
			p.show(pageGemini)
			p.press(keys...)
			if len(p.stack) != 1 {
				t.Fatalf("%s: no screen:\n%s", name, plain(p.View()))
			}
			want := "The time is over"
			if f.report.State.Pairing = (time.Time{}); !over { // Somebody opens the other way in another terminal.
				f.report.State.Pairing, f.report.State.Auto, want = time.Now().Add(time.Hour), name != "address", "in another window"
			}
			p.run(p.ask())
			if view := p.words(); len(p.stack) != 0 || !strings.Contains(view, want) || strings.Contains(view, theSecret) {
				t.Errorf("%s, %v: the screen stays or says nothing:\n%s", name, over, plain(p.View()))
			}
		}
	}
}

// Enter is for the request that the owner reads, whatever comes and goes.
func TestARequestNeverTakesThePlaceOfAnother(t *testing.T) {
	all := askingApps(4)
	for name, page := range map[string]int{"Status": pageStatus, "Gemini": pageGemini} {
		f := pretendServer(t)
		f.report.State.Pairing, f.report.State.Auto = time.Now().Add(10*time.Minute), true
		f.report.State.Asking = all[:3]
		p := openPanel(f, 80, 40)
		p.show(page)
		if !strings.Contains(p.selected(), all[0].Code) || !strings.Contains(p.words(), "Approve only the code that your browser shows") {
			t.Fatalf("%s does not begin with the requests:\n%s", name, plain(p.View()))
		}
		p.press("down")
		look := func(what string, list []instance.Asking, want string) {
			t.Helper()
			f.report.State.Asking = list
			p.run(p.ask())
			if got := p.selected(); !strings.Contains(got, want) || want == "" && strings.Contains(got, "wants to connect") {
				t.Errorf("%s, %s: the mark is on %q, want %q", name, what, got, want)
			}
		}
		look("before", all[:3], all[1].Code)
		look("the one above has gone", all[1:3], all[1].Code)
		look("one came back above, and a new one below", all, all[1].Code)
		look("the order is different", []instance.Asking{all[3], all[2], all[1]}, all[1].Code)
		look("it has gone, and another one is in its place", []instance.Asking{all[0], all[2], all[3]}, "")
		if p.press("enter"); slices.ContainsFunc(f.done, func(s string) bool { return strings.HasPrefix(s, "answer") }) || strings.Contains(p.words(), "Does your browser show") {
			t.Errorf("%s: Enter is for a request that the owner did not select: %q", name, f.done)
		}
	}

	// The mark on a button stays there too when a request comes over it.
	f := pretendServer(t)
	p := openPanel(f, 80, 40)
	p.show(pageStatus)
	p.press("down")
	was := p.top().pick
	f.report.State.Asking = all[:2]
	p.run(p.ask())
	if p.View(); p.top().pick != was+2 {
		t.Errorf("a request took the place of a button: item %d", p.top().pick)
	}
	// But a page that nobody has opened yet begins with the request.
	p = openPanel(f, 80, 40)
	f.report.State.Asking = nil
	p.run(p.ask())
	p.View()
	f.report.State.Asking = all[:2]
	p.run(p.ask())
	if p.press("enter"); !strings.Contains(p.selected(), all[0].Code) {
		t.Errorf("the page begins with %q", p.selected())
	}

	// A click on what was there a moment before.
	x, y := 0, 0
	for i, line := range strings.Split(plain(p.View()), "\n") {
		if at := strings.Index(line, all[1].Code); at > 0 {
			x, y = 30, i
		}
	}
	click := tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonLeft, X: x, Y: y}
	p.report.State.Asking = []instance.Asking{all[2], all[3]}           // Not drawn yet.
	p.now = func() time.Time { return time.Now().Add(2 * time.Second) } // A click counts again.
	p.Update(click)
	p.Update(click)
	if view := p.words(); strings.Contains(view, "Does your browser show") {
		t.Errorf("a click opened another request:\n%s", view)
	}
}

func TestTheQuestionClosesWhenItsRequestIsOver(t *testing.T) {
	all := askingApps(3)
	f := pretendServer(t)
	f.report.State.Asking = all[:2]
	p := openPanel(f, 80, 24)
	p.show(pageStatus)
	p.press("enter")
	f.report.State.Asking = []instance.Asking{all[1], all[0], all[2]}
	p.run(p.ask())
	if view := p.words(); !strings.Contains(view, "A B C D E F G H") {
		t.Fatalf("another request changed the question:\n%s", view)
	}
	p.press("left") // Deny.
	f.report.State.Asking = all[1:]
	p.run(p.ask())
	if view := p.words(); len(p.stack) != 0 || !strings.Contains(view, "This request is over") {
		t.Fatalf("the question stays:\n%s", plain(p.View()))
	}
	p.now = func() time.Time { return time.Now().Add(2 * time.Second) } // Enter counts again.
	f.report.State.Asking = all
	p.run(p.ask())
	p.show(pageStatus)
	p.press("down", "enter", "left", "enter")
	if f.last() != "answer id-1 JKMN PQRS false" {
		t.Errorf("deny: %q", f.done)
	}
	// While something else runs, the answer must not get lost.
	p.show(pageStatus)
	p.press("enter", "left", "left")
	p.busy = "x"
	done := len(f.done)
	if p.press("enter"); len(p.stack) == 0 || len(f.done) != done {
		t.Errorf("the question went away without an answer: %q", f.done)
	}
	p.busy, f.fail = "", errors.New("This code belongs to another request.")
	if p.press("enter"); !strings.Contains(plain(p.View()), "! This code belongs to another request.") {
		t.Errorf("the error of the server is not there:\n%s", plain(p.View()))
	}
}

// The question closes by itself at the moment when the owner presses Enter on it. That
// Enter must not open the mode again or copy the password.
func TestEnterWhenTheQuestionCloses(t *testing.T) {
	for name, page := range map[string]int{"Status": pageStatus, "Gemini": pageGemini, "steps": pageGemini} {
		for n := 1; n <= 5; n++ {
			for _, approved := range []bool{false, true} {
				f := pretendServer(t)
				p := openPanel(f, 80, 40)
				p.show(page)
				if name == "steps" { // The request comes while he reads what to do in Gemini.
					p.press("tab", "tab", "enter")
				}
				s := &f.report.State
				s.Pairing, s.Auto, s.Asking = time.Now().Add(10*time.Minute), true, askingApps(5)[:n]
				p.run(p.ask())
				for i := 0; i < 20 && !strings.Contains(p.selected(), askingCodes[n-1]); i++ {
					p.press("tab")
				}
				p.press("enter", "left", "left") // On Approve.
				if !strings.Contains(p.selected(), "Approve") {
					t.Fatalf("%s, request %d: no question:\n%s", name, n, plain(p.View()))
				}
				s.Pairing, s.Auto, s.Asking, s.Approved = time.Time{}, false, nil, approved
				p.run(p.ask())
				view, done := p.words(), len(f.done)
				if strings.Contains(view, "Does your browser show") {
					t.Fatalf("%s, request %d: the question stays:\n%s", name, n, view)
				}
				p.press("enter")
				if did := f.done[done:]; len(did) > 0 || p.words() != view {
					t.Errorf("%s, request %d, approved elsewhere %v: Enter did %q\n%s", name, n, approved, did, plain(p.View()))
				}
				// Later it is for what the mark shows. That is no button that came to the place of the request.
				p.now = func() time.Time { return time.Now().Add(2 * time.Second) }
				if name == "steps" {
					continue // The mark is on the button that he pressed before.
				}
				p.press("enter")
				if did := f.done[done:]; len(did) > 0 && !slices.Equal(did, []string{"copy https://space.example.com/mcp"}) {
					t.Errorf("%s, request %d, approved elsewhere %v: a later Enter did %q", name, n, approved, did)
				}
			}
		}
	}
}

// askingPanel is a panel with requests in view. The clock stands still until later moves it.
func askingPanel(t *testing.T, name string, size [2]int, n int) (f *pretend, p *Panel, later func(time.Duration)) {
	t.Helper()
	f = pretendServer(t)
	p = openPanel(f, size[0], size[1])
	now := time.Now()
	p.now = func() time.Time { return now }
	p.show(map[string]int{"Status": pageStatus, "Gemini": pageGemini, "steps": pageGemini}[name])
	if name == "steps" {
		p.run(p.pair(true)())
	}
	s := &f.report.State
	s.Pairing, s.Auto, s.Asking = now.Add(10*time.Minute), true, askingApps(n)
	p.run(p.ask())
	p.View()
	later = func(d time.Duration) { now = now.Add(d); p.View() }
	later(2 * time.Second)
	return f, p, later
}

func (p *Panel) click(x, y int) {
	_, cmd := p.Update(tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	p.run(cmd)
	p.View()
}

// cells are some places of the items whose key begins like this, in the window now.
func (p *Panel) cells(key string) (list [][2]int) {
	p.View()
	for _, hit := range p.hits {
		if strings.HasPrefix(hit.key, key) && !hit.menu {
			for x := hit.x0 + 1; x < hit.x1; x += 9 { // No button is smaller.
				list = append(list, [2]int{x, hit.y0})
			}
		}
	}
	return list
}

// A click opens or closes a screen, and the next clicks of a double click come at the
// same place. They must not be for the screen that is there now.
func TestADoubleClickIsNotForTheNextScreen(t *testing.T) {
	const quick = 120 * time.Millisecond
	for _, name := range []string{"Status", "Gemini", "steps"} {
		for _, size := range [][2]int{{80, 24}, {100, 30}, {120, 40}, {50, 20}} {
			for n := 1; n <= 2; n++ {
				what := fmt.Sprintf("%s at %dx%d, %d requests", name, size[0], size[1], n)
				_, p, _ := askingPanel(t, name, size, n)
				rows := p.cells(askKey)
				if len(rows) == 0 {
					t.Fatalf("%s: no request:\n%s", what, plain(p.View()))
				}
				for _, at := range rows {
					f, p, later := askingPanel(t, name, size, n)
					p.click(at[0], at[1]) // Selects it.
					later(2 * time.Second)
					was := len(f.done)
					for i := range 4 {
						p.click(at[0], at[1])
						if later(quick); len(f.done) != was || !strings.Contains(p.words(), "Does your browser show") {
							t.Errorf("%s: click %d at %v on the row of a request did %q:\n%s", what, i+1, at, f.done[was:], plain(p.View()))
							break
						}
					}
				}

				for button, does := range map[string][]string{"ask_yes": {"answer id-0 ABCD EFGH true"}, "ask_no": {"answer id-0 ABCD EFGH false"}, "cancel": nil} {
					open := func() (*pretend, *Panel, func(time.Duration)) {
						f, p, later := askingPanel(t, name, size, n)
						p.askApp(p.report.State.Asking[0])
						p.View()
						later(2 * time.Second)
						return f, p, later
					}
					_, p, _ := open()
					places := p.cells(tr(button))
					if len(places) == 0 && size[1] > 20 {
						t.Fatalf("%s: no button %s:\n%s", what, button, plain(p.View()))
					}
					for _, at := range places {
						f, p, later := open()
						was := len(f.done)
						for range 4 {
							p.click(at[0], at[1])
							later(quick)
						}
						if did := f.done[was:]; !slices.Equal(did, does) || strings.Contains(p.words(), "Does your browser show") {
							t.Errorf("%s: four clicks at %v on %s did %q:\n%s", what, at, tr(button), did, plain(p.View()))
							break
						}
					}
				}
			}
		}
	}

	// In a narrow window, a page comes to the place of the menu.
	for page := range pageCount {
		f, p, later := askingPanel(t, "Gemini", [2]int{50, 20}, 1)
		p.stack, p.open = nil, false
		p.run(p.turnTo(page))
		p.View()
		was, y := len(f.done), p.hits[page].y0
		for range 4 {
			p.click(5, y)
			later(quick)
		}
		if !p.open || p.page != page || len(f.done) != was || len(p.stack) != 0 {
			t.Errorf("four clicks on the page %s in the menu did %q:\n%s", tr(strings.TrimPrefix(pageNames[page], "panel.")), f.done[was:], plain(p.View()))
		}
	}
}

// A report changes the buttons at the moment when the owner presses one. That must
// not open the mode again.
func TestEnterAndAClickWhenTheButtonsChange(t *testing.T) {
	for _, width := range []int{60, 80, 120} {
		for _, approved := range []bool{false, true} {
			for _, mouse := range []bool{false, true} {
				what := fmt.Sprintf("%d columns, approved %v, mouse %v", width, approved, mouse)
				f, p, later := askingPanel(t, "Gemini", [2]int{width, 40}, 0)
				at := p.cells(tr("pair_steps"))[0]
				for i := 0; !mouse && i < 20 && p.top().key != tr("pair_steps"); i++ {
					p.press("tab")
				}
				s := &f.report.State
				s.Pairing, s.Auto, s.Approved = time.Time{}, false, approved
				p.run(p.ask())
				p.View()
				do := func() {
					if mouse {
						p.click(at[0], at[1])
					} else {
						p.press("enter")
					}
				}
				was := len(f.done)
				if do(); len(f.done) != was || len(p.stack) != 0 {
					t.Errorf("%s: it did %q", what, f.done[was:])
					continue
				}
				later(2 * time.Second) // Now he has seen what is there.
				at = p.cells(tr("pair"))[0]
				if do(); f.last() != "pair true" {
					t.Errorf("%s: the button does nothing any more: %q", what, f.done)
				}
			}
		}
	}
}

// A server that does not answer for a moment says nothing about the request.
func TestTheQuestionStaysWhenTheServerDoesNotAnswer(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		f, p, _ := askingPanel(t, "Status", [2]int{80, 24}, 1)
		p.askApp(p.report.State.Asking[0])
		good := f.report
		f.report.Server, f.report.State = Silent, instance.State{Connect: good.State.Connect, Address: good.State.Address}
		p.run(p.ask())
		if view := p.words(); !strings.Contains(view, "A B C D E F G H") || strings.Contains(view, "is over") {
			t.Fatalf("the question went away:\n%s", plain(p.View()))
		}
		f.report = good
		p.run(p.ask())
		if view := p.words(); !strings.Contains(view, "A B C D E F G H") {
			t.Fatalf("the question went away with the next answer:\n%s", plain(p.View()))
		}
		f.report.State.Asking = nil
		if stopped {
			f.report.Server = Stopped // No server, no request.
		}
		p.run(p.ask())
		if view := p.words(); len(p.stack) != 0 || !strings.Contains(view, "This request is over") {
			t.Errorf("stopped %v: the question stays:\n%s", stopped, plain(p.View()))
		}
	}
}

// The name of an app is only what it says about itself. It cannot look like the
// code, and it cannot move the code out of view.
func TestTheNameOfAnAppIsNotTheCode(t *testing.T) {
	for i, one := range askingApps(5) {
		for _, size := range [][2]int{{80, 24}, {50, 20}} {
			f := pretendServer(t)
			f.report.State.Asking = []instance.Asking{one}
			p := openPanel(f, size[0], size[1])
			p.show(pageStatus)
			if got := p.selected(); !strings.Contains(got, "Gemini wants to connect. Code "+one.Code) || strings.Contains(got, "ZZZZ") {
				t.Errorf("name %d at %v: the row is %q", i, size, got)
			}
			p.press("enter")
			view := checkFrame(t, p, "the question")
			spaced := strings.Join(strings.Split(strings.ReplaceAll(one.Code, " ", ""), ""), " ")
			if !strings.Contains(p.words(), spaced) || !strings.Contains(view, "Cancel") {
				t.Errorf("name %d at %v:\n%s", i, size, view)
			}
		}
	}
}

// Everything that a user of the panel needs is in the panel.
func TestThePanelNamesNoCommandForThePassword(t *testing.T) {
	for _, language := range []string{"en", "zh"} {
		f := pretendServer(t)
		f.report.State.Asking, f.report.State.Pairing = askingApps(2), time.Now().Add(time.Hour)
		f.report.Settings.Config.Language = language
		i18n.Set(language)
		everyScreen(t, f, 120, 40, func(p *Panel, what string) {
			if strings.Contains(p.words(), "gemfingers pa") {
				t.Errorf("%s: %s", what, p.words())
			}
		})
	}
}

// In a small window too, the owner sees the code without a key, wherever he has
// scrolled. Enter stays for the address, and does not open the request.
func TestARequestIsInViewWhileTheStepsAreOpen(t *testing.T) {
	for _, language := range []string{"en", "zh"} {
		for _, size := range [][2]int{{50, 20}, {80, 24}, {40, 14}} {
			for name, keys := range map[string][]string{"as it opens": nil, "copied": {"enter"}, "scrolled down": {"enter", "pgdown", "pgdown", "down"}, "scrolled up": {"pgdown", "pgup", "pgup"}} {
				what := fmt.Sprintf("%s, %v, %s", language, size, name)
				f := pretendServer(t)
				f.report.Settings.Config.Language = language
				i18n.Set(language)
				p := openPanel(f, size[0], size[1])
				p.show(pageGemini)
				p.run(p.pair(true)())
				p.press(keys...)
				f.report.State.Asking = askingApps(1)
				p.run(p.ask())
				if view := checkFrame(t, p, what); !strings.Contains(p.words(), "ABCD EFGH") {
					t.Errorf("%s: the code is not in view:\n%s", what, view)
				}
				p.now = func() time.Time { return time.Now().Add(2 * time.Second) }
				for range 2 { // The first one can bring the address back into view.
					p.press("enter")
				}
				if f.last() != "copy https://space.example.com/mcp" || len(p.stack) != 1 {
					t.Errorf("%s: Enter did %q:\n%s", what, f.done, plain(p.View()))
				}
				// The same request again does not move the view.
				p.press("pgdown", "pgdown")
				p.View()
				if was := p.top().top; was > 0 {
					p.run(p.ask())
					if p.View(); p.top().top != was {
						t.Errorf("%s: each report moves the view", what)
					}
				}
			}
		}
	}
}

// Without a server nothing on these screens works, and the address can be gone.
func TestThePairingScreenClosesWithoutAServer(t *testing.T) {
	for _, auto := range []bool{true, false} {
		for _, server := range []Server{Stopped, Foreign, Silent, Old} {
			what := fmt.Sprintf("auto %v, server %d", auto, server)
			f := pretendServer(t)
			p := openPanel(f, 100, 40)
			p.show(pageGemini)
			p.run(p.pair(auto)())
			p.run(p.ask())
			s := &f.report.State
			f.report.Server, s.Address, s.Pairing, s.Auto = server, "", time.Time{}, false
			p.run(p.ask())
			view := p.words()
			if server == Silent || server == Old { // It can still run.
				if len(p.stack) != 1 {
					t.Errorf("%s: the screen is gone:\n%s", what, view)
				}
				continue
			}
			want := "! The server has stopped"
			if server == Foreign {
				want = "! Another GemFingers server"
			}
			if len(p.stack) != 0 || p.pairing != nil || !strings.Contains(view, want) || strings.Contains(view, theSecret) {
				t.Errorf("%s: the screen stays or says nothing:\n%s", what, plain(p.View()))
			}
			p.press("enter")
			if strings.HasPrefix(f.last(), "copy /mcp") {
				t.Errorf("%s: Enter copies %q", what, f.last())
			}
		}
	}
}

// After the last app has gone, one more Enter must not open a new connection.
func TestTheMarkAfterADisconnect(t *testing.T) {
	for name, keys := range map[string][]string{"one": {"down", "down", "down", "enter", "left", "enter"}, "all": {"down", "down", "down", "down", "enter", "left", "enter"}} {
		f := pretendServer(t)
		f.report.State.Apps = instance.Apps{N: 1, First: []instance.App{{ID: "new", Name: "Gemini", Since: time.Now()}}}
		p := openPanel(f, 80, 24)
		p.show(pageGemini)
		p.press(keys...)
		if did := f.last(); did != "disconnect new" && did != "revoke" {
			t.Fatalf("%s: the panel asked for %q", name, f.done)
		}
		f.report.State.Apps = instance.Apps{}
		p.run(p.ask())
		p.View()
		p.now = func() time.Time { return time.Now().Add(2 * time.Second) }
		if p.press("enter"); f.last() != "copy https://space.example.com/mcp" {
			t.Errorf("%s: a later Enter did %q:\n%s", name, f.done, plain(p.View()))
		}
	}
}

// Without a connection there is none that continues to work.
func TestTheOldConnectionIsNamedOnlyWhenThereIsOne(t *testing.T) {
	const words = "The connection that you have"
	for _, n := range []int{0, 1} {
		f := pretendServer(t)
		f.report.State.Apps = instance.Apps{N: n, First: f.report.State.Apps.First[:n]}
		p := openPanel(f, 100, 40)
		p.show(pageGemini)
		p.press("tab", "tab")
		if view := p.words(); !strings.Contains(view, "You give Gemini only the address") || strings.Contains(view, words) != (n > 0) {
			t.Errorf("%d apps, the page:\n%s", n, view)
		}
		p.run(p.pair(false)())
		if view := p.words(); strings.Contains(view, words) != (n > 0) {
			t.Errorf("%d apps, the ID and the secret:\n%s", n, view)
		}
	}
}
