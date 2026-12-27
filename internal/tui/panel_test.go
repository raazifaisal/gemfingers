package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"gemfingers/internal/config"
	"gemfingers/internal/i18n"
	"gemfingers/internal/instance"
	"gemfingers/internal/phone"
	"gemfingers/internal/qr"
	"gemfingers/internal/runtime"
	"gemfingers/internal/settings"
)

// pretend is a server that only this test knows.
type pretend struct {
	report  Report
	calls   []runtime.ClientCall
	invite  phone.Invitation
	done    []string // What the panel asked for.
	was     map[string]string
	fail    error
	warning error
	made    string
	noCopy  bool

	noBrowser bool
	noStart   error
	folder    string
	noFolder  error
	detail    instance.Detail
}

func (f *pretend) did(what string, args ...any) { f.done = append(f.done, fmt.Sprintf(what, args...)) }

func (f *pretend) Look() Report { return f.report }
func (f *pretend) Level(name, limit string) (string, error) {
	f.did("level %s %s", name, limit)
	return "Level: " + name + "\nwhat it means\nThis stopped 2 running command(s).", f.fail
}
func (f *pretend) Pair(auto bool) (instance.Keys, error) {
	if f.did("pair %v", auto); f.fail == nil {
		s := &f.report.State
		s.Pairing, s.Auto, s.Approved, s.Asking = time.Now().Add(15*time.Minute), auto, false, nil
	}
	return instance.Keys{ID: "GEMINI0123456789ABCDEFGHIJ", Secret: theSecret}, f.fail
}
func (f *pretend) Answer(id, code string, approve bool) (string, error) {
	f.did("answer %s %s %v", id, code, approve)
	return "The server has answered.", f.fail
}
func (f *pretend) Request(id string) (instance.Detail, error) {
	d := f.detail
	d.ID = id
	return d, f.fail
}
func (f *pretend) Decide(id, hash string, approve bool) (string, error) {
	f.did("decide %s %s %v", id, hash, approve)
	return "The server has decided.", f.fail
}
func (f *pretend) Disconnect(id string) (string, error) {
	f.did("disconnect %s", id)
	return "gone", f.fail
}
func (f *pretend) RevokeAll() (string, error) { f.did("revoke"); return "all gone", f.fail }
func (f *pretend) AddPhone(name string) (phone.Invitation, error) {
	f.did("add %s", name)
	f.invite.Name = name
	return f.invite, f.fail
}
func (f *pretend) RemovePhone(name string) (string, error) {
	f.did("remove %s", name)
	return "removed", f.fail
}
func (f *pretend) CanStart() error { return f.noStart }
func (f *pretend) Start(folder string) (string, error) {
	if f.did("start %s", folder); f.fail != nil {
		return "", f.fail
	}
	if f.report.Server, f.report.Own = Running, true; folder != "" {
		f.report.State.Workspace = folder
	}
	f.report.State.Served = []string{f.report.State.Workspace}
	return "started", nil
}
func (f *pretend) Serve(folder string) (string, error) {
	if f.did("serve %s", folder); f.fail == nil {
		f.report.State.Served = append(slices.Clone(f.report.State.Served), folder)
	}
	return "served", f.fail
}
func (f *pretend) Unserve(folder string) (string, error) {
	f.did("unserve %s", folder)
	return "not served", f.fail
}
func (f *pretend) OpenProject(folder string) (string, error) {
	f.did("project %s", folder)
	if f.fail != nil {
		return "", f.fail
	}
	f.report.State.Workspace = folder
	return "switched", nil
}
func (f *pretend) RemoveProject(folder string) (string, error) {
	f.did("off %s", folder)
	return "off the list", f.fail
}
func (f *pretend) ChooseFolder() (string, error)             { return f.folder, f.noFolder }
func (f *pretend) Stop() (string, error)                     { f.did("stop"); return "stopped", f.fail }
func (f *pretend) Check(values, was map[string]string) error { return f.fail }
func (f *pretend) Save(values, was map[string]string) (Saved, error) {
	if f.fail != nil {
		return Saved{}, f.fail
	}
	var pairs []string
	for key, value := range values {
		pairs = append(pairs, key+"="+value)
	}
	slices.Sort(pairs)
	f.did("save %s", strings.Join(pairs, " "))
	f.was = was
	updates, err := config.ParseSetPairs(pairs)
	if err != nil { // A key of cloudflare.json.
		f.report.Settings.Cloudflare.Token = values["cf-token"]
	} else if f.report.Settings.Config, err = config.ApplyUpdates(f.report.Settings.Config, updates); err != nil {
		return Saved{}, err
	}
	return Saved{Settings: f.report.Settings, Made: f.made, Warning: f.warning}, nil
}
func (f *pretend) Calls(string) []runtime.ClientCall { return slices.Clone(f.calls) }
func (f *pretend) Password() (string, error)         { return "the-password-of-the-owner", nil }
func (f *pretend) Copy(text string) bool             { f.did("copy %s", text); return !f.noCopy }
func (f *pretend) Open(address string) bool          { f.did("open %s", address); return !f.noBrowser }

const evil = "\x1b[2J\x1b]52;c;ZXZpbA==\x07\u202e\u200b\r\tevil\n"

const theSecret = "0123456789ABCDEFGHIJKLMNOP0123456789ABCDEFGHIJKLMNOP"

func pretendServer(t *testing.T) *pretend {
	t.Helper()
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	t.Setenv("GEMFINGERS_LANG", "")
	i18n.Set("en")
	t.Cleanup(func() { i18n.Set("en") })
	cfg, err := config.Defaults()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Connect, cfg.PublicBaseURL, cfg.PhonePage, cfg.Language = "tailscale", "https://space.example.com", true, "en"
	cfg.Workspace = "/Users/somebody/Documents/Code/a-project-with-a-long-name/and-a-folder"
	cfg.Policy.AllowHosts = []string{"registry.npmjs.org", "pypi.org", "files.pythonhosted.org", "*.example.com", "github.com"}
	now := time.Now()
	f := &pretend{detail: instance.Detail{Kind: "command", Why: evil + strings.Repeat("why ", 60), Before: []string{evil, "Run the tests"}, Reason: evil, Folder: cfg.Workspace, Text: "git push\n" + evil + strings.Repeat("很长 ", 200), Hash: "h"}, invite: phone.Invitation{URL: "https://office-imac.tail1234.ts.net:8444/enroll", Code: "1234 5678", Until: now.Add(10 * time.Minute)}}
	f.report = Report{Server: Running, Settings: settings.Set{Config: cfg}, Phones: []phone.Phone{{Name: "iPhone", Added: "2026-12-26"}}}
	f.report.State = instance.State{
		Connect: "tailscale", Workspace: cfg.Workspace, Address: "https://space.example.com/mcp", Console: "http://127.0.0.1:7676/",
		Level: "build", Until: now.Add(2 * time.Hour), Next: "look", Log: "/tmp/audit.jsonl",
		Apps:    instance.Apps{N: 2, First: []instance.App{{ID: "a", Name: "Gemini", Since: now.Add(-50 * time.Hour), Used: now.Add(-3 * time.Minute)}, {ID: "b", Name: evil + strings.Repeat("很长的名字", 30), Since: now}}},
		Page:    instance.Page{Wanted: true, Address: "https://office-imac.tail1234.ts.net:8444", Ready: true},
		Waiting: instance.Requests{N: 5, First: []instance.Request{{Kind: "command", Text: "git push origin main"}, {Kind: "file", Text: evil + "Makefile"}, {Kind: evil, Text: strings.Repeat("x", 400)}, {Kind: "role", Text: "test"}}},
		Running: instance.Commands{N: 2, First: []string{"npm test", evil + strings.Repeat("y", 400)}},
		Stops:   instance.Commands{N: 2, First: []string{"npm test", evil + strings.Repeat("y", 400)}},
		Blocked: 3, Files: 2, Changed: []string{"port", "show-home"},
	}
	for i, tool := range []string{"run_command", "read_file", "workspace_context", "edit_file", evil} {
		at := now.Add(-time.Duration(i) * time.Hour)
		f.calls = append(f.calls, runtime.ClientCall{Tool: tool, Start: at, End: at.Add(1234 * time.Millisecond), Bytes: 100000 * i, Failed: i == 1})
	}
	return f
}

// openPanel is a panel that has the first report.
func openPanel(f *pretend, width, height int) *Panel {
	p := NewPanel(f)
	p.every = 0
	p.Update(tea.WindowSizeMsg{Width: width, Height: height})
	p.run(p.Init())
	return p
}

// run does what Bubble Tea does with a command.
func (p *Panel) run(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, one := range batch {
			p.run(one)
		}
		return
	}
	_, next := p.Update(msg)
	p.run(next)
}

func (p *Panel) press(keys ...string) {
	for _, key := range keys {
		_, cmd := p.Update(keyStringToMsg(key))
		p.run(cmd)
		p.View() // Bubble Tea draws after each message.
	}
}

// words is the page in view without its frame and its line ends.
func (p *Panel) words() string {
	lines := strings.Split(plain(p.View()), "\n")
	for i, line := range lines {
		if _, page, ok := strings.Cut(line, menuGap); ok {
			lines[i] = page
		}
	}
	return strings.Join(strings.Fields(strings.NewReplacer("│", " ", "┃", " ", "▀", " ").Replace(strings.Join(lines, " "))), " ")
}

// open goes from the menu to a page.
func (p *Panel) show(page int) {
	p.stack, p.open = nil, false
	p.run(p.turnTo(page))
	p.press("enter")
}

var sizes = [][2]int{{80, 24}, {120, 40}, {50, 20}, {70, 24}, {69, 24}, {200, 60}, {30, 10}}

// checkFrame checks the frame, and also the lines before they are cut to the window.
func checkFrame(t *testing.T, p *Panel, what string) string {
	t.Helper()
	tooWide = func(line string) {
		t.Errorf("%s at %dx%d: a line is too wide: %q", what, p.width, p.height, plain(line))
	}
	defer func() { tooWide = func(string) {} }()
	if p.width < 50 { // Only the frame must hold there.
		tooWide = func(string) {}
	}
	view := p.View()
	lines := strings.Split(view, "\n")
	if len(lines) > p.height {
		t.Errorf("%s at %dx%d has %d lines", what, p.width, p.height, len(lines))
	}
	for _, line := range lines {
		if visibleWidth(line) > p.width {
			t.Errorf("%s at %dx%d is too wide: %q", what, p.width, p.height, plain(line))
		}
	}
	for _, bad := range []string{"\x1b[2J", "\x1b]", "\x07", "\u202e", "\u200b", "\r", "\t"} {
		if strings.Contains(view, bad) {
			t.Errorf("%s at %dx%d: %q reaches the terminal", what, p.width, p.height, bad)
		}
	}
	if text := plain(view); strings.Contains(text, "panel.") {
		t.Errorf("%s has a text without a translation:\n%s", what, text)
	}
	return plain(view)
}

// everyScreen opens each page and each thing that lies over a page.
func everyScreen(t *testing.T, f *pretend, width, height int, look func(p *Panel, what string)) {
	t.Helper()
	p := openPanel(f, width, height)
	for page := range pageCount {
		p.stack, p.open = nil, false
		p.run(p.turnTo(page))
		look(p, "menu at "+pageNames[page])
		p.press("enter")
		seen := map[int]bool{}
		for range 9 * pageCount { // In a very low window, the keys can still be in the menu. Then this ends at the same page.
			look(p, fmt.Sprintf("%s, item %d", pageNames[page], p.top().pick))
			seen[p.top().pick] = true
			p.press("down")
		}
		for pick := range len(p.content().items) {
			p.stack, p.open, p.pages[page].pick, p.pages[page].free = nil, true, pick, false
			p.note = "" // In a very low window it covers the page.
			p.View()
			p.press("enter")
			if len(p.stack) == 0 && p.note == "" {
				t.Errorf("Enter does nothing at %s, item %d:\n%s", pageNames[page], pick, plain(p.View()))
			}
			look(p, fmt.Sprintf("%s, after Enter on item %d", pageNames[page], pick))
			if len(p.stack) > 0 && p.top().input != nil {
				p.press("enter")
				look(p, fmt.Sprintf("%s, after the text of item %d", pageNames[page], pick))
			}
		}
	}
}

func TestEveryScreenFitsTheWindow(t *testing.T) {
	for _, language := range []string{"en", "zh"} {
		for name, change := range map[string]func(r *Report){
			"running": func(r *Report) {},
			"local":   func(r *Report) { r.State.Connect, r.Settings.Config.Connect = "local", "local" },
			"stopped": func(r *Report) { r.Server, r.State.Level = Stopped, "" },
			"old":     func(r *Report) { r.Server, r.State.Level = Old, "" },
			"silent":  func(r *Report) { r.Server, r.State.Level = Silent, "" },
			"foreign": func(r *Report) { r.Server, r.State.Level, r.State.Address = Foreign, "", "" },
			"empty":   func(r *Report) { r.Phones, r.State.Apps, r.State.Waiting = nil, instance.Apps{}, instance.Requests{} },
			"unknown": func(r *Report) { *r = Report{} },
			"broken":  func(r *Report) { r.Err, r.PhonesErr = errors.New(evil), errors.New(evil) },
			"asking": func(r *Report) {
				r.State.Pairing, r.State.Auto, r.State.Asking = time.Now().Add(10*time.Minute), true, askingApps(5)
			},
			"approved": func(r *Report) { r.State.Approved = true },
			"in the app": func(r *Report) {
				r.State.Touch = true
				for i := range r.State.Waiting.First {
					r.State.Waiting.First[i].ID, r.State.Waiting.First[i].Why = fmt.Sprint("r", i), evil+strings.Repeat("why ", 60)
				}
			},
			"page off": func(r *Report) {
				r.State.Page = instance.Page{Wanted: true, Why: "port 8444 shows something else in Tailscale. If you do not need that, run: tailscale serve --https=8444 off"}
			},
		} {
			for i, size := range sizes {
				if language == "zh" && i > 2 {
					break
				}
				f := pretendServer(t)
				change(&f.report)
				f.report.Settings.Config.Language = language
				i18n.Set(language)
				everyScreen(t, f, size[0], size[1], func(p *Panel, what string) {
					checkFrame(t, p, language+" "+name+", "+what)
				})
				if t.Failed() {
					t.FailNow() // Each other size would say the same.
				}
			}
		}
	}
}

func TestWrapWords(t *testing.T) {
	for _, c := range []struct {
		text  string
		width int
		want  string
	}{
		{"open https://office-imac.ts.net:8444 now", 36, "open https://office-imac.ts.net:8444|now"},
		{"abcdefghij kl", 4, "abcd|efgh|ij|kl"},
		{"   two  words", 8, "   two|words"},
		{"Gemini 只能读取和搜索。命令可以运行", 16, "Gemini 只能读取|和搜索。命令可以|运行"},
		{"只能读取。", 8, "只能读|取。"},
		{"a\n\nb", 5, "a||b"},
		{"", 5, ""},
	} {
		if got := strings.Join(wrapWords(c.text, c.width), "|"); got != c.want {
			t.Errorf("%q at %d: %q, want %q", c.text, c.width, got, c.want)
		}
	}
}

// A QR code works only when all of it is there.
func TestTheQRCodeIsCompleteOrNotThere(t *testing.T) {
	f := pretendServer(t)
	f.invite.Name = "iPhone"
	code, codeWidth, err := qr.Lines(f.invite.Link(), 2)
	if err != nil {
		t.Fatal(err)
	}
	whole := map[[2]int]bool{}
	for width := 40; width <= 130; width++ {
		for height := 10; height <= 45; height++ {
			p := openPanel(f, width, height)
			p.showCode(f.invite, f.report.Phones)
			view := checkFrame(t, p, "the QR code")
			lines := strings.Split(p.View(), "\n")
			found := 0
			for _, line := range lines {
				if strings.Contains(line, "48;5;231") {
					if found < len(code) && strings.Contains(line, code[found]) {
						found++
					} else {
						found = -1000
					}
				}
			}
			if whole[[2]int{width, height}] = found == len(code); found != 0 && found != len(code) {
				t.Fatalf("at %dx%d a part of the QR code is there", width, height)
			}
			if !strings.Contains(p.words(), "1234 5678") && height > 20 {
				t.Fatalf("at %dx%d the code is not there:\n%s", width, height, view)
			}
			if found == 0 && height > 24 {
				var w, h int
				_, text, _ := strings.Cut(p.words(), "Make the window at least ")
				if n, _ := fmt.Sscanf(text, "%d columns wide and %d lines high", &w, &h); n != 2 || w <= width && h <= height {
					t.Fatalf("at %dx%d the panel names the size %dx%d:\n%s", width, height, w, h, view)
				}
				big := openPanel(f, w, h)
				big.showCode(f.invite, f.report.Phones)
				if !strings.Contains(big.View(), code[len(code)-1]) {
					t.Fatalf("at %dx%d the panel promised a QR code:\n%s", w, h, plain(big.View()))
				}
			}
		}
	}
	if !whole[[2]int{80, 24}] || whole[[2]int{codeWidth + 10, 30}] {
		t.Errorf("a window of 80x24 must be enough for the QR code, and a small one must not")
	}
}

func TestAPhoneIsAdded(t *testing.T) {
	f := pretendServer(t)
	p := openPanel(f, 80, 24)
	p.show(pagePhone)
	p.press("down", "enter")
	if view := plain(p.View()); !strings.Contains(view, "Name of the phone") || !strings.Contains(view, "iPhone 2") {
		t.Fatalf("no field for the name:\n%s", view)
	}
	f.fail = errors.New("this name is bad")
	p.press("enter")
	if view := plain(p.View()); !strings.Contains(view, "! this name is bad") || p.top().input == nil {
		t.Fatalf("the error is not beside the field:\n%s", view)
	}
	f.fail = nil
	p.press("enter")
	if view := p.View(); !strings.Contains(view, "48;5;231") || !strings.Contains(p.words(), "Time left: 10") {
		t.Fatalf("no QR code:\n%s", plain(view))
	}
	p.now = func() time.Time { return time.Now().Add(11 * time.Minute) }
	if view := p.View(); strings.Contains(view, "48;5;231") || !strings.Contains(plain(view), "Make a new code") {
		t.Fatalf("an old QR code is still there:\n%s", plain(view))
	}
	p.now = time.Now
	p.run(p.ask()) // Nothing new.
	if len(p.stack) == 0 {
		t.Fatal("the QR code went away before the phone came")
	}
	f.report.Phones = append(f.report.Phones, phone.Phone{Name: "iPhone 2", Added: "2026-12-26"})
	p.run(p.ask())
	if view := plain(p.View()); len(p.stack) != 0 || !strings.Contains(view, "✓ iPhone 2 can approve now.") {
		t.Fatalf("the panel does not say that the phone is there:\n%s", view)
	}
	if strings.Join(f.done, ", ") != "add iPhone 2, add iPhone 2" {
		t.Errorf("the panel asked for %q", f.done)
	}
}

func TestAddingAPhoneSaysWhatIsMissing(t *testing.T) {
	for want, change := range map[string]func(r *Report){
		"Start the server first": func(r *Report) { r.Server = Stopped },
		"Switch it on below":     func(r *Report) { r.Settings.Config.PhonePage = false },
		"opens at the next":      func(r *Report) { r.State.Page.Wanted = false },
		"nothing waits for":      func(r *Report) { r.State.Connect = "local" },
		"an older version":       func(r *Report) { r.Server = Old },
		"Another GemFingers":     func(r *Report) { r.Server = Foreign },
	} {
		f := pretendServer(t)
		change(&f.report)
		p := openPanel(f, 80, 24)
		p.show(pagePhone)
		p.press("down", "enter")
		if view := plain(p.View()); len(p.stack) != 0 || !strings.Contains(view, want) {
			t.Errorf("no word about %q:\n%s", want, view)
		}
	}
}

// Keys must work while the server does not answer, and nobody asks it twice.
func TestASlowServerDoesNotStopTheKeys(t *testing.T) {
	f := pretendServer(t)
	p := NewPanel(f)
	p.every = time.Millisecond
	p.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	if p.Init() == nil || p.ask() != nil {
		t.Fatal("the panel must ask one time")
	}
	p.press("down", "down", "down", "down", "enter")
	if view := plain(p.View()); p.page != pagePhone || !p.open || !strings.Contains(view, "Asking the server.") {
		t.Fatalf("the keys do not work:\n%s", view)
	}
	_, cmd := p.Update(tickMsg(0)) // An old timer.
	if cmd != nil {
		t.Fatal("an old timer leads to a question")
	}
	if _, cmd = p.Update(reportMsg(f.report)); cmd == nil || !p.asking {
		t.Fatal("something changed during the question, so the next one must follow at once")
	}
	if _, cmd = p.Update(reportMsg(f.report)); cmd == nil || p.asking {
		t.Fatal("the next question comes after a pause")
	}
	p.every = 0
	// An action that takes long.
	p.show(pageLevel)
	p.press("up") // Build without an end.
	_, cmd = p.Update(keyStringToMsg("enter"))
	if cmd == nil || p.busy == "" {
		t.Fatal("the change of the level did not start")
	}
	if _, second := p.Update(keyStringToMsg("enter")); second != nil {
		t.Fatal("two changes at the same time")
	}
	if p.press("esc", "down"); p.page != pagePhone {
		t.Fatal("the keys do not work during a change")
	}
	if p.run(cmd); p.busy != "" || !strings.Contains(plain(p.View()), "This stopped 2 running") {
		t.Fatalf("the answer is not there:\n%s", plain(p.View()))
	}
}

func TestStartAndStop(t *testing.T) {
	f := pretendServer(t)
	p := openPanel(f, 80, 24)
	p.show(pageStatus)
	p.press("enter", "enter") // The first one brings the button into view.
	view := plain(p.View())
	if !strings.Contains(view, "This ends the commands that run now (2)") || !strings.Contains(view, "npm test") {
		t.Fatalf("the question does not name the commands:\n%s", view)
	}
	if p.press("enter"); len(f.done) != 0 || len(p.stack) != 0 {
		t.Fatalf("the first answer must be Cancel: %q", f.done)
	}
	f.report.Server, f.report.State.Level = Stopped, ""
	p.press("enter", "left", "enter")
	if view = plain(p.View()); strings.Join(f.done, "") != "stop" || !strings.Contains(view, "The server is not running") || !strings.Contains(view, "○ stopped") {
		t.Fatalf("the server was not stopped: %q\n%s", f.done, view)
	}
	p.now = func() time.Time { return time.Now().Add(2 * time.Second) } // Before that, Enter can still be for the old button.
	p.press("enter")
	if view = p.words(); !strings.Contains(view, "open to the internet: https://space.example.com/mcp") || !strings.Contains(view, "close this app") || !strings.Contains(view, f.report.State.Workspace[:20]) {
		t.Fatalf("the question does not say what opens:\n%s", view)
	}
	f.fail = errors.New("the port is not free")
	if p.press("enter"); p.done || !strings.Contains(p.words(), "! the port is not free") {
		t.Fatalf("after a start that failed:\n%s", p.words())
	}
	f.done, f.fail = nil, nil
	p.press("enter", "enter")
	if view = p.words(); strings.Join(f.done, "") != "start " || p.done || !strings.Contains(view, "● running") {
		t.Fatalf("the start: %q\n%s", f.done, view)
	}
	// The server ends with the app, so q asks. A second q is enough.
	p.press("q")
	if view = p.words(); p.done || !strings.Contains(view, "Close GemFingers?") {
		t.Fatalf("no question before the end of the server:\n%s", view)
	}
	if p.press("esc", "q"); p.done {
		t.Fatal("a new question must ask again")
	}
	if p.press("q"); !p.done {
		t.Fatal("the second q does not close it")
	}
	p = openPanel(f, 80, 24)
	if p.press("ctrl+c"); !p.done {
		t.Fatal("Ctrl+C does not close it")
	}
	f.report.Server, f.report.Own = Stopped, false

	f.report.Settings.Config.Connect = "local"
	p = openPanel(f, 80, 24)
	p.show(pageStatus)
	p.press("enter")
	if view = plain(p.View()); strings.Contains(view, "internet") || !strings.Contains(view, "Only programs on this computer") {
		t.Fatalf("the question about a local start:\n%s", view)
	}
	if p.press("q"); !p.done || slices.Contains(f.done, "start ") && len(f.done) != 1 {
		t.Fatalf("q must close the panel and start nothing: %q", f.done)
	}
}

func TestNoStartWithoutTheProjectFolder(t *testing.T) {
	f := pretendServer(t)
	f.report.Server, f.report.NoFolder = Stopped, true
	for _, folder := range []string{"/Users/somebody/gone", ""} {
		f.report.Settings.Config.Workspace = folder
		p := openPanel(f, 80, 24)
		p.show(pageStatus)
		p.press("enter")
		if view := p.words(); len(p.stack) != 0 || !strings.Contains(view, "! The server did not start") || !strings.Contains(view, folder) {
			t.Fatalf("a start without the folder %q:\n%s", folder, view)
		}
		if p.press("enter", "enter"); len(f.done) != 0 || p.done {
			t.Fatal("the second Enter starts it")
		}
	}
}

// Every key of "config set" is there one time, with its texts in both languages.
func TestThePanelHasEverySetting(t *testing.T) {
	seen := map[string]int{}
	for _, group := range settingGroups {
		for _, one := range group.all {
			seen[one.key]++
			names := []string{"set_" + one.key, "about_" + one.key}
			if slices.Contains([]string{"connect", "listen-host", "bearer-token", "network", "allow-ports", "pass-env", "allow-ssh", "show-home", "remote-console"}, one.key) {
				names = append(names, "risk_"+one.key)
			}
			for _, name := range names {
				for _, language := range []string{"en", "zh"} {
					if text := i18n.TLang(language, "panel."+name, nil); text == "" || strings.HasPrefix(text, "panel.") {
						t.Errorf("%s has no text for %s", language, name)
					}
				}
			}
		}
	}
	for _, key := range config.SetKeys {
		if seen[key[0]] != 1 {
			t.Errorf("%s is there %d times", key[0], seen[key[0]])
		}
		delete(seen, key[0])
	}
	if len(seen) > 0 {
		t.Errorf("unknown settings: %v", seen)
	}
}

// pickSetting selects a setting on its page.
func (p *Panel) pickSetting(t *testing.T, key string) {
	t.Helper()
	p.show(pageSettings)
	n := 0
	for _, group := range settingGroups {
		for _, one := range group.all {
			if one.key == key {
				p.top().pick, p.top().free = n, false
				p.View()
				return
			}
			n++
		}
	}
	t.Fatalf("no setting %s", key)
}

func TestSettingsAreChanged(t *testing.T) {
	f := pretendServer(t)
	p := openPanel(f, 80, 24)
	last := func() string {
		if len(f.done) == 0 {
			return ""
		}
		return f.done[len(f.done)-1]
	}

	// More for Gemini needs a word of the owner, less does not.
	p.pickSetting(t, "network")
	p.press("left")
	if view := plain(p.View()); last() != "" || !strings.Contains(view, "Commands may reach: everything") {
		t.Fatalf("no question before network=open:\n%s", view)
	}
	if p.press("enter"); last() != "" {
		t.Fatal("Cancel has changed the setting")
	}
	p.press("left", "left", "enter")
	if last() != "save network=open" || !strings.Contains(plain(p.View()), "✓ Saved.") {
		t.Fatalf("not saved: %q", f.done)
	}
	if p.press("right"); last() != "save network=list" {
		t.Fatalf("less needs no question: %q", f.done)
	}
	p.pickSetting(t, "pass-env")
	p.press("enter", "A", "B", "enter", "left", "enter")
	if last() != "save pass-env=AB" || len(p.stack) != 0 {
		t.Fatalf("not saved: %q", f.done)
	}
	if p.press("enter", "backspace", "backspace", "enter"); last() != "save pass-env=" {
		t.Fatalf("an empty list needs no question: %q", f.done)
	}

	// A wrong value changes nothing.
	f.fail = errors.New("listenPort must be a number")
	p.pickSetting(t, "port")
	p.press("enter", "x", "enter")
	if view := plain(p.View()); !strings.Contains(view, "! listenPort must be a number") || !strings.Contains(view, "7676x") {
		t.Fatalf("the error is not beside the field:\n%s", view)
	}
	if p.press("q"); p.done {
		t.Fatal("q in a text field closes the panel")
	}
	f.fail = nil
	p.press("esc")

	// Public needs an address, and both are saved at once.
	p.pickSetting(t, "connect")
	p.press("enter", "down", "down", "enter")
	for _, r := range "my.example.com" {
		p.press(string(r))
	}
	p.press("enter")
	if view := p.words(); !strings.Contains(view, "open to the internet") {
		t.Fatalf("no question before public:\n%s", view)
	}
	if p.press("left", "enter"); last() != "save connect=public public-url=https://my.example.com" || len(p.stack) != 0 {
		t.Fatalf("not saved: %q", f.done)
	}

	// The language changes at once.
	p.pickSetting(t, "language")
	if p.press("enter"); !strings.Contains(plain(p.View()), "已保存") || !strings.Contains(plain(p.View()), "设置") {
		t.Fatalf("still English:\n%s", plain(p.View()))
	}
}

// Each of these gives more, so it needs a word of the owner, and Cancel saves nothing.
func TestCancelSavesNothing(t *testing.T) {
	f := pretendServer(t)
	f.report.Settings.Config.Connect = "local"
	p := openPanel(f, 80, 24)
	for key, keys := range map[string][]string{
		"allow-ssh": {"right"}, "show-home": {"enter"}, "remote-console": {"right"}, "connect": {"enter", "down", "enter"},
		"bearer-token": {"enter", "a", "u", "t", "o", "enter"}, "pass-env": {"enter", "C", "I", "enter"}, "listen-host": {"enter", ":", ":", "enter"},
	} {
		p.pickSetting(t, key)
		p.press(keys...)
		risk, _, _ := strings.Cut(tr("risk_"+key), ". ")
		if view := p.words(); !strings.Contains(view, risk) {
			t.Errorf("%s has no question:\n%s", key, view)
		}
		if p.press("enter"); len(f.done) != 0 {
			t.Fatalf("Cancel has saved %s: %q", key, f.done)
		}
	}
	p.pickSetting(t, "listen-host")
	if p.press("enter", "L", "o", "c", "a", "l", "h", "o", "s", "t", "enter"); len(f.done) != 1 {
		t.Errorf("localhost opens nothing, so it needs no question: %q\n%s", f.done, p.words())
	}
}

// The server adds a host while the field is open. The panel must save with the text
// that the owner saw, and its question is about what he added to that.
func TestAListIsSavedWithWhatTheFieldShowed(t *testing.T) {
	f := pretendServer(t)
	f.report.Settings.Config.Policy.AllowHosts, f.report.Settings.Config.Policy.AllowPorts = []string{"a.example.com"}, []int{5432}
	p := openPanel(f, 80, 24)
	p.pickSetting(t, "allow-hosts")
	p.press("enter")
	f.report.Settings.Config.Policy.AllowHosts = []string{"a.example.com", "b.example.com"}
	p.run(p.ask())
	for _, r := range ",c.example.com" {
		p.press(string(r))
	}
	p.press("enter")
	if len(f.done) != 1 || f.done[0] != "save allow-hosts=a.example.com,c.example.com" || f.was["allow-hosts"] != "a.example.com" {
		t.Fatalf("saved %q with %q", f.done, f.was)
	}
	if !strings.Contains(plain(p.View()), "✓ Saved.") {
		t.Fatalf("nobody says it:\n%s", plain(p.View()))
	}

	p.pickSetting(t, "allow-ports")
	p.press("enter")
	f.report.Settings.Config.Policy.AllowPorts = nil // Another panel takes the port away.
	p.run(p.ask())
	p.press(",", "enter")
	if len(f.done) != 2 || f.done[1] != "save allow-ports=5432," || f.was["allow-ports"] != "5432" {
		t.Fatalf("a question about a port that the owner did not add, or not saved: %q with %q\n%s", f.done, f.was, plain(p.View()))
	}
	p.pickSetting(t, "allow-ports")
	p.press("enter", ",", "8", "0", "enter")
	if view := p.words(); len(f.done) != 2 || !strings.Contains(view, "programs behind these ports") {
		t.Fatalf("no question before a new port: %q\n%s", f.done, view)
	}
	if p.press("left", "enter"); len(f.done) != 3 || f.was["allow-ports"] != "5432" {
		t.Fatalf("the answer has lost what the field showed: %q with %q", f.done, f.was)
	}
	p.pickSetting(t, "port")
	if p.press("enter", "backspace", "enter"); len(f.was) > 0 {
		t.Fatalf("a port is no list: %q", f.was)
	}
}

func TestSecretsAreNotShown(t *testing.T) {
	const secret = "a-secret-that-nobody-sees"
	f := pretendServer(t)
	f.report.Settings.Cloudflare.Token, f.report.Settings.Cloudflare.BearerToken = secret, secret
	f.report.Settings.Cloudflare.Proxy = "http://me:" + secret + "@127.0.0.1:7890"
	p := openPanel(f, 80, 40)
	for _, key := range []string{"cf-token", "bearer-token", "cf-proxy"} {
		p.pickSetting(t, key)
		look := func() {
			t.Helper()
			if view := plain(p.View()); strings.Contains(view, secret) || strings.Contains(view, "new-one") && key != "cf-proxy" {
				t.Fatalf("%s is on the screen:\n%s", key, view)
			}
		}
		look()
		p.press("enter")
		look()
		p.press("n", "e", "w", "-", "o", "n", "e")
		look()
		p.press("esc", "enter", "enter") // An empty text asks before it deletes.
		if view := plain(p.View()); !strings.Contains(view, "Delete ") || !strings.Contains(view, "is deleted") {
			t.Fatalf("no question before %s is deleted:\n%s", key, view)
		}
		p.press("enter")
		if len(f.done) != 0 {
			t.Fatalf("Cancel has changed %q", f.done)
		}
	}
	f.made = "a-new-token"
	p.pickSetting(t, "bearer-token")
	p.press("enter", "a", "u", "t", "o", "enter", "left", "enter")
	if view := plain(p.View()); !slices.Contains(f.done, "copy a-new-token") || strings.Contains(view, "a-new-token") || !strings.Contains(view, "The new token is copied") {
		t.Fatalf("the new token: %q\n%s", f.done, view)
	}

	if p.show(pageGemini); strings.Contains(plain(p.View()), "the-password") {
		t.Fatal("the password is there before the owner asks for it")
	}
	if p.press("s"); !strings.Contains(plain(p.View()), "the-password-of-the-owner") {
		t.Fatalf("no password:\n%s", plain(p.View()))
	}
	p.press("down", "c", "esc")
	if view := plain(p.View()); !slices.Contains(f.done, "copy the-password-of-the-owner") || strings.Contains(view, "the-password") {
		t.Fatalf("the password was not copied, or it stays: %q\n%s", f.done, view)
	}
}

func TestLevels(t *testing.T) {
	f := pretendServer(t)
	p := openPanel(f, 80, 24)
	p.show(pageLevel)
	p.press("up", "up", "enter")
	if view := plain(p.View()); len(f.done) != 0 || !strings.Contains(view, "npm test") {
		t.Fatalf("a step down does not name the commands:\n%s", view)
	}
	p.press("left", "enter", "down", "enter", "down", "right", "enter", "down", "enter", "left", "enter")
	if got := strings.Join(f.done, ", "); got != "level look , level build , level build 3h, level wide " {
		t.Fatalf("the panel asked for %q", got)
	}
	f.report.Server = Stopped
	p.run(p.ask())
	p.show(pageLevel)
	p.press("up", "enter")
	if got := f.done[len(f.done)-1]; got != "save level=look" {
		t.Fatalf("without a server, the page changes the start: %q", got)
	}
}

// The server on this port belongs to another data folder. The panel cannot stop it,
// and its own server cannot start here.
func TestTheServerOfAnotherFolder(t *testing.T) {
	f := pretendServer(t)
	f.report.Server, f.report.State = Foreign, instance.State{Connect: "tailscale", Workspace: "/w", Apps: f.report.State.Apps}
	f.report.Settings.Config.ListenPort, f.report.Settings.Config.Level = 7677, "build"
	p := openPanel(f, 100, 40)
	const says = "Another GemFingers server uses port 7677. Choose another port in Settings, or stop it where you started it."
	for page := range pageCount {
		if p.show(page); page == pageSettings || page == pageTools {
			continue
		}
		if view := p.words(); !strings.Contains(view, says) || !strings.Contains(view, "! port in use") || strings.Contains(view, "space.example.com") {
			t.Errorf("%s:\n%s", pageNames[page], view)
		}
	}
	p.show(pageStatus)
	if c := p.content(); len(c.items) != 0 || strings.Contains(p.words(), "does not stop the server") || !strings.Contains(p.words(), "from the start") {
		t.Errorf("Status has %d buttons:\n%s", len(c.items), p.words())
	}
	p.press("enter", "enter")
	p.show(pageGemini)
	if view := p.words(); !strings.Contains(view, "start the server first") || !strings.Contains(view, "Gemini") {
		t.Errorf("the page Gemini:\n%s", view)
	}
	p.show(pageLevel)
	p.press("up", "enter") // The page opens on Build, the level of the next start.
	if got := strings.Join(f.done, ", "); got != "save level=look" {
		t.Errorf("the panel asked for %q", got)
	}
	// It has gone.
	f.report.Server = Stopped
	p.run(p.ask())
	p.show(pageStatus)
	if view := p.words(); strings.Contains(view, "Another") || !strings.Contains(view, "Start the server") {
		t.Errorf("after it has gone:\n%s", view)
	}
}

func TestTheMouse(t *testing.T) {
	f := pretendServer(t)
	p := openPanel(f, 80, 24)
	now := time.Now()
	p.now = func() time.Time { return now }
	click := func(text string) {
		t.Helper()
		now = now.Add(2 * time.Second) // Not a double click.
		for y, line := range strings.Split(plain(p.View()), "\n") {
			if before, _, ok := strings.Cut(line, text); ok {
				_, cmd := p.Update(tea.MouseMsg{X: visibleWidth(before) + 1, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
				p.run(cmd)
				return
			}
		}
		t.Fatalf("%q is not there:\n%s", text, plain(p.View()))
	}
	click("Settings")
	click("SSH keys")
	if len(f.done) != 0 || len(p.stack) != 0 {
		t.Fatal("the first click must only select")
	}
	click("SSH keys")
	click("Change it")
	if strings.Join(f.done, "") != "save allow-ssh=true" {
		t.Fatalf("the panel asked for %q", f.done)
	}
	p.Update(tea.WindowSizeMsg{Width: 50, Height: 20})
	p.press("esc")
	click("Gemini")
	if !p.open || p.page != pageGemini {
		t.Fatal("in a narrow window, a click in the menu opens the page")
	}
	click("Connect Gemini")
	if f.done[len(f.done)-1] != "pair true" {
		t.Fatal("one click on a button must be enough")
	}
	p.Update(tea.WindowSizeMsg{Width: 50, Height: 14})
	p.Update(tea.MouseMsg{Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	if p.View(); p.top().top == 0 {
		t.Fatal("the wheel does not scroll")
	}
}
