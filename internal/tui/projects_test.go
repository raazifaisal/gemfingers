package tui

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"gemfingers/internal/instance"
)

func TestProjectsInThePanel(t *testing.T) {
	f := pretendServer(t)
	one, two := "/code/one", "/code/two"
	f.report.Settings.Config.Workspace, f.report.Settings.Config.Projects = one, []string{one, two}
	f.report.State.Served = []string{one, two}
	f.report.State.Workspace, f.report.State.Running = one, instance.Commands{N: 1, First: []string{"npm test"}}
	p := openPanel(f, 100, 40)
	p.show(pageProjects)
	if view := plain(p.View()); !strings.Contains(view, "● one  (now)") || !strings.Contains(view, "● two  (served)") || strings.Contains(view, "x stop") || strings.Contains(view, "Enter switch") {
		t.Fatalf("the list:\n%s", view)
	}
	// A command runs, so the panel asks. The first answer changes nothing.
	p.press("enter")
	if view := plain(p.View()); len(f.done) != 0 || !strings.Contains(view, "one is the project already") {
		t.Fatalf("Enter on the present project: %q\n%s", f.done, view)
	}
	if p.press("down"); !strings.Contains(plain(p.View()), "Enter switch") {
		t.Fatalf("%q\n%s", f.done, plain(p.View()))
	}
	p.press("enter")
	if view := plain(p.View()); len(f.done) != 0 || !strings.Contains(view, "Switch to two?") || !strings.Contains(view, "npm test") {
		t.Fatalf("no question: %q\n%s", f.done, view)
	}
	p.press("enter", "enter", "left", "enter")
	if view := plain(p.View()); !slices.Equal(f.done, []string{"project " + two}) || !strings.Contains(view, "● two  (now)") {
		t.Fatalf("the switch: %q\n%s", f.done, view)
	}
	f.done, f.report.State.Running = nil, instance.Commands{}
	p.show(pageProjects)
	if p.press("up", "x"); !slices.Equal(f.done, []string{"unserve " + one}) {
		t.Fatalf("x on a served project: %q", f.done)
	}
	f.done, f.report.State.Served = nil, []string{two}
	p.run(p.ask())
	if view := plain(p.View()); !strings.Contains(view, "○ one") || !strings.Contains(view, "Enter serve") {
		t.Fatalf("a project that is not served:\n%s", view)
	}
	p.press("x", "left", "enter")
	if !slices.Equal(f.done, []string{"off " + one}) {
		t.Fatalf("the removal: %q", f.done)
	}

	f.done, f.folder = nil, "/code/three"
	p.show(pageProjects)
	add := func() { p.press("down", "down", "down", "enter") }
	if add(); !slices.Equal(f.done, []string{"serve /code/three"}) {
		t.Fatalf("a new folder: %q\n%s", f.done, plain(p.View()))
	}
	f.done, f.noFolder = nil, ErrNothingChosen
	if add(); len(f.done) != 0 || !strings.Contains(plain(p.View()), "No folder was chosen") {
		t.Fatalf("after Cancel: %q\n%s", f.done, plain(p.View()))
	}
	// Without the window, a path that was dragged into the terminal.
	f.noFolder = errors.New("no window")
	add()
	for _, letter := range `/code/my\ shop` {
		p.press(string(letter))
	}
	f.fail = errors.New("there is no such folder")
	if p.press("enter"); !strings.Contains(plain(p.View()), "! there is no such folder") {
		t.Fatalf("no error at the field:\n%s", plain(p.View()))
	}
	f.done, f.fail = nil, nil
	if p.press("enter"); !slices.Equal(f.done, []string{"serve /code/my shop"}) || len(p.stack) != 0 {
		t.Fatalf("a dragged path: %q", f.done)
	}
}

func TestNoStartWhileTailscaleIsOff(t *testing.T) {
	f := pretendServer(t)
	f.report.Server, f.noStart = Stopped, errors.New("Tailscale is off.")
	p := openPanel(f, 100, 40)
	p.press("enter", "enter")
	if view := plain(p.View()); !strings.Contains(view, "! Tailscale is off.") || len(p.stack) != 0 {
		t.Fatalf("the start:\n%s", view)
	}
	f.noStart = nil
	if p.press("enter"); len(p.stack) != 1 {
		t.Fatalf("no question:\n%s", plain(p.View()))
	}
}

func TestTheFolderWindow(t *testing.T) {
	program := filepath.Join(t.TempDir(), "window")
	for script, want := range map[string]string{
		`printf '/code/my shop/\n'`:                                 "/code/my shop",
		`echo 'execution error: User canceled. (-128)' >&2; exit 1`: "canceled",
		`exec sleep 20`: "canceled",
		`echo 'no user interaction allowed (-1713)' >&2; exit 1`: "",
		`echo`: "",
	} {
		if err := os.WriteFile(program, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		limit := 20 * time.Second
		if strings.Contains(script, "sleep") {
			limit = 200 * time.Millisecond
		}
		got, err := chooseFolder(program, limit)
		if errors.Is(err, ErrNothingChosen) {
			got = "canceled"
		}
		if got != want || want == "" && err == nil {
			t.Errorf("%s: %q %v", script, got, err)
		}
	}
}

func TestTheSetupFormOpensTheFolderWindow(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	m := NewModel(nil)
	m.inputs[1].SetValue("")
	folder, problem := "/code/my shop", error(nil)
	m.choose = func() (string, error) { return folder, problem }
	m.focus = 3
	open := func() {
		t.Helper()
		_, cmd := m.Update(keyStringToMsg("enter"))
		if cmd == nil || !m.choosing {
			t.Fatal("no window")
		}
		if _, second := m.Update(keyStringToMsg("enter")); second != nil {
			t.Error("a second window")
		}
		m.Update(cmd())
	}
	if open(); m.inputs[1].Value() != folder || m.choosing {
		t.Errorf("the field has %q", m.inputs[1].Value())
	}
	folder, problem = "", ErrNothingChosen
	if open(); m.inputs[1].Value() != "/code/my shop" || m.errText != "" {
		t.Errorf("after Cancel: %q %q", m.inputs[1].Value(), m.errText)
	}
	problem = errors.New("no window")
	if open(); !strings.Contains(m.errText, "Type the path") {
		t.Errorf("without a window: %q", m.errText)
	}
}

// "gemfingers" serves nothing by itself. "gemfingers serve" serves the folder at once,
// and a folder that is new only after a question.
func TestWhatTheAppDoesWhenItOpens(t *testing.T) {
	const saved, known, fresh = "/code/saved", "/code/known", "/code/fresh"
	for name, c := range map[string]struct {
		opening Opening
		server  Server
		done    string // Before a key.
		after   string // After Enter.
		view    string
	}{
		"no wish":               {Opening{}, Stopped, "", "", "Start the server for saved"},
		"in a project":          {Opening{Here: known}, Stopped, "", "", "Start the server for known"},
		"serve the saved one":   {Opening{Start: true}, Stopped, "start ", "", "started"},
		"serve the same one":    {Opening{Start: true, Here: saved}, Stopped, "start ", "", "started"},
		"serve a known one":     {Opening{Start: true, Here: known}, Stopped, "start " + known, "", "started"},
		"serve a new one":       {Opening{Start: true, Here: fresh}, Stopped, "", "start " + fresh, "Gemini works in this folder: " + fresh},
		"serve beside another":  {Opening{Start: true, Here: known}, Running, "serve " + known, "", "served"},
		"serve a new one too":   {Opening{Start: true, Here: fresh}, Running, "", "serve " + fresh, "Serve fresh too?"},
		"serve what is served":  {Opening{Start: true, Here: saved}, Running, "", "", "runs already"},
		"serve the home folder": {Opening{Start: true, Refused: "/home"}, Stopped, "", "", "cannot be a project: /home"},
	} {
		t.Run(name, func(t *testing.T) {
			f := pretendServer(t)
			f.report.Server, f.report.State.Running = c.server, instance.Commands{}
			f.report.Settings.Config.Workspace, f.report.Settings.Config.Projects = saved, []string{saved, known}
			f.report.State.Workspace, f.report.State.Served = saved, []string{saved}
			p := NewPanel(f)
			p.every, p.opening = 0, c.opening
			p.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
			p.run(p.Init())
			if view := p.words(); strings.Join(f.done, ",") != c.done || !strings.Contains(view, c.view) {
				t.Fatalf("it did %q, want %q:\n%s", f.done, c.done, view)
			}
			if c.after != "" {
				if p.press("enter"); strings.Join(f.done, ",") != c.after {
					t.Fatalf("after Enter: %q", f.done)
				}
			}
			before := len(f.done)
			if p.run(p.ask()); len(f.done) != before {
				t.Fatalf("it did it again: %q", f.done)
			}
		})
	}
}

func TestThePageLive(t *testing.T) {
	f := pretendServer(t)
	now := time.Now()
	f.report.State.Steps = []instance.Step{
		{Start: now.Add(-3 * time.Second), Tool: "run_command", Text: "Run the tests · npm test"},
		{Start: now.Add(-9 * time.Second), End: now.Add(-8 * time.Second), Tool: "read_file", Text: evil + "main.go", Failed: true},
	}
	p := openPanel(f, 100, 30)
	p.show(pageLive)
	if view := p.words(); !strings.Contains(view, "Gemini works.") || !strings.Contains(view, "▸ Run the tests · npm test") || !strings.Contains(view, "✗") || !strings.Contains(view, "1s") {
		t.Fatalf("the steps:\n%s", view)
	}
	f.report.State.Steps[0].End = now
	p.run(p.ask())
	if view := p.words(); !strings.Contains(view, "Gemini thinks") {
		t.Fatalf("between two steps:\n%s", view)
	}
}
