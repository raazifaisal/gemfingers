package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"gemfingers/internal/i18n"
	"gemfingers/internal/instance"
)

func TestThePageLevelOpensOnTheLevelOfNow(t *testing.T) {
	hour := time.Now().Add(time.Hour)
	for _, c := range []struct {
		name   string
		change func(r *Report)
		pick   int // Look, Build, 1 h, 3 h, 8 h, Wide.
	}{
		{"look", func(r *Report) { r.State.Level, r.State.Until = "look", time.Time{} }, 0},
		{"build", func(r *Report) { r.State.Level, r.State.Until = "build", time.Time{} }, 1},
		{"build for some hours", func(r *Report) { r.State.Level, r.State.Until = "build", hour }, 2},
		{"wide", func(r *Report) { r.State.Level, r.State.Until, r.State.Next = "wide", hour, "build" }, 5},
		{"stopped, build", func(r *Report) { r.Server, r.Settings.Config.Level = Stopped, "build" }, 1},
		{"stopped, look", func(r *Report) { r.Server, r.Settings.Config.Level = Stopped, "look" }, 0},
	} {
		for _, size := range sizes[:3] {
			f := pretendServer(t)
			c.change(&f.report)
			p := openPanel(f, size[0], size[1])
			check := func(when string) {
				t.Helper()
				p.View()
				if s := p.top(); s.pick != c.pick || len(p.stack) > 0 {
					t.Fatalf("%s, %s: item %d is selected, want %d:\n%s", c.name, when, s.pick, c.pick, plain(p.View()))
				}
				if s, it := p.top(), p.content().items[c.pick]; it.line < s.top || it.line >= s.top+s.view {
					t.Fatalf("%s, %s: the level of now is not in view:\n%s", c.name, when, plain(p.View()))
				}
			}
			p.show(pageLevel)
			check("opened")
			p.press("down", "down", "esc", "enter") // Not where the keys were before.
			check("opened again")
			if len(f.done) != 0 {
				t.Fatalf("%s: opening the page asked for %q", c.name, f.done)
			}

			// The first report can come after the page is open.
			p = NewPanel(f)
			p.every = 0
			p.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
			first := p.Init()
			p.show(pageLevel)
			p.press("enter")
			p.run(first)
			check("before the first report")
		}
	}
}

// When the time of a level ends, the keys stay where the owner put them.
func TestTheSelectedLevelStays(t *testing.T) {
	f := pretendServer(t)
	p := openPanel(f, 80, 24)
	p.show(pageLevel)
	p.press("up")
	if got := p.selected(); !strings.HasPrefix(got, "▸ ○ Build") {
		t.Fatalf("selected: %q", got)
	}
	f.report.State.Level, f.report.State.Until = "look", time.Time{}
	p.run(p.ask())
	if got := p.selected(); !strings.HasPrefix(got, "▸ ○ Build") {
		t.Fatalf("the selection moved by itself: %q", got)
	}

	// A click from the menu selects what was clicked, and changes nothing.
	p = openPanel(f, 80, 24)
	p.run(p.turnTo(pageLevel))
	seen := time.Now().Add(tooLate) // The owner has seen the page before he clicks.
	p.now = func() time.Time { return seen }
	for y, line := range strings.Split(plain(p.View()), "\n") {
		if before, _, ok := strings.Cut(line, "Wide for 30"); ok {
			p.Update(tea.MouseMsg{X: visibleWidth(before) + 1, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
			break
		}
	}
	if got := p.selected(); !strings.HasPrefix(got, "▸ ○ Wide") || len(f.done) != 0 || len(p.stack) != 0 {
		t.Fatalf("after a click on Wide: %q, %q", got, f.done)
	}
}

func TestWideAsksFirst(t *testing.T) {
	for language, want := range map[string]string{"en": "to every address on the internet", "zh": "把你的文件发送到任何外部地址"} {
		for _, level := range []string{"build", "wide"} { // Wide again gives another 30 minutes.
			f := pretendServer(t)
			i18n.Set(language)
			f.report.State.Level, f.report.State.Until, f.report.Settings.Config.Language = level, time.Time{}, language
			p := openPanel(f, 80, 24)
			p.show(pageLevel)
			p.top().pick, p.top().free = 5, false
			p.press("enter")
			if view := p.words(); len(f.done) != 0 || !strings.Contains(strings.ReplaceAll(view, " ", ""), strings.ReplaceAll(want, " ", "")) || !strings.Contains(view, "30") {
				t.Fatalf("%s: no question before wide: %q\n%s", language, f.done, plain(p.View()))
			}
			if p.press("enter"); len(f.done) != 0 || len(p.stack) != 0 {
				t.Fatalf("%s: the first answer must be Cancel: %q", language, f.done)
			}
			if p.press("enter", "left", "enter"); strings.Join(f.done, ", ") != "level wide " {
				t.Fatalf("%s: the panel asked for %q", language, f.done)
			}
		}
	}
}

func TestTheConsoleOpensWhileSomethingWaits(t *testing.T) {
	f := pretendServer(t)
	f.report.State.Waiting = instance.Requests{N: 1, First: []instance.Request{{Kind: "command", Text: "git push origin main"}}}
	p := openPanel(f, 80, 24)
	if view := p.words(); !strings.Contains(view, "1 request. To approve, use the phone, or press o to open http://127.0.0.1:7676/") || !strings.Contains(view, "o open console") {
		t.Fatalf("Status does not say how to approve:\n%s", plain(p.View()))
	}
	if p.press("o"); strings.Join(f.done, "") != "open http://127.0.0.1:7676/" || !strings.Contains(p.words(), "✓") {
		t.Fatalf("the key opens %q:\n%s", f.done, plain(p.View()))
	}
	f.noBrowser = true
	if p.press("enter", "o"); !strings.Contains(p.words(), "! The browser did not open. Open this address yourself: http://127.0.0.1:7676/") {
		t.Fatalf("no word about the browser:\n%s", plain(p.View()))
	}

	f.report.State.Page.Ready, f.report.State.Waiting.N = false, 2
	p.run(p.ask())
	p.press("up")
	if view := p.words(); !strings.Contains(view, "2 requests. To approve, press o to open http://127.0.0.1:7676/") {
		t.Fatalf("two requests:\n%s", plain(p.View()))
	}

	// Without a request, or without a server that answers, the key does nothing.
	for name, change := range map[string]func(r *Report){
		"nothing waits": func(r *Report) { r.State.Waiting = instance.Requests{} },
		"stopped":       func(r *Report) { r.Server = Stopped },
		"silent":        func(r *Report) { r.Server = Silent },
	} {
		f := pretendServer(t)
		change(&f.report)
		p := openPanel(f, 80, 24)
		if p.press("o"); slices.ContainsFunc(f.done, func(did string) bool { return strings.HasPrefix(did, "open") }) || strings.Contains(p.words(), "o open console") {
			t.Errorf("%s: the panel asked for %q:\n%s", name, f.done, plain(p.View()))
		}
	}
}

func TestTheStartSaysWhatTheWindowDoes(t *testing.T) {
	for language, want := range map[string][]string{
		"en": {"stops when you press Ctrl+C here or close the window", "run gemfingers in a second window"},
		"zh": {"或者关闭这个窗口，服务就会停止", "在另一个窗口运行gemfingers"},
	} {
		for _, connect := range []string{"local", "tailscale"} {
			f := pretendServer(t)
			i18n.Set(language)
			f.report.Server, f.report.Settings.Config.Connect, f.report.Settings.Config.Language = Stopped, connect, language
			p := openPanel(f, 80, 24)
			p.show(pageStatus)
			p.press("enter")
			view := p.words()
			if language == "zh" {
				view = strings.ReplaceAll(view, " ", "")
			}
			for _, text := range want {
				if !strings.Contains(view, text) {
					t.Errorf("%s, %s: %q is missing:\n%s", language, connect, text, plain(p.View()))
				}
			}
			if c := p.content(); c.pick != 0 { // He starts it often: Start stays selected.
				t.Errorf("%s, %s: item %d is selected", language, connect, c.pick)
			}
		}
	}
}
