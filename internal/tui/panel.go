package tui

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"golang.org/x/term"

	"gemfingers/internal/i18n"
	"gemfingers/internal/instance"
	"gemfingers/internal/phone"
	"gemfingers/internal/runtime"
	"gemfingers/internal/settings"
	"gemfingers/internal/usage"
)

// Backend is everything that the panel does outside of its own window. The real one
// is in cmd/gemfingers. A test never uses that one: it could stop the server of the
// owner. Each call can take long, so the panel never makes one while it draws or
// while it handles a key.
type Backend interface {
	Look() Report
	Level(name, limit string) (string, error)
	// Pair lets one new app connect. With auto it needs only the address, and otherwise
	// the keys.
	Pair(auto bool) (instance.Keys, error)
	// Answer approves or denies the request of an app. The server refuses a code that
	// does not belong to it.
	Answer(id, code string, approve bool) (string, error)
	// Request is all of one thing that waits for the owner, and Decide is his answer to
	// exactly the text with this hash. For a yes, the server asks for his finger, so that
	// can take a minute.
	Request(id string) (instance.Detail, error)
	Decide(id, hash string, approve bool) (string, error)
	Disconnect(id string) (string, error)
	RevokeAll() (string, error)
	AddPhone(name string) (phone.Invitation, error)
	RemovePhone(name string) (string, error)
	Stop() (string, error)
	// Start starts the server for a folder, or for the saved project when it is empty,
	// and waits until it answers. It ends with the app.
	Start(folder string) (string, error)
	// CanStart says why a start cannot work now, such as when Tailscale is off.
	CanStart() error
	// OpenProject makes a folder the project. A running server starts again for it, and
	// this waits until it does. RemoveProject takes one off the list.
	OpenProject(folder string) (string, error)
	RemoveProject(folder string) (string, error)
	// Serve lets Gemini choose one more folder, and Unserve takes it away again. The
	// present project stays.
	Serve(folder string) (string, error)
	Unserve(folder string) (string, error)
	// ChooseFolder shows the folder window of the system. See ErrNothingChosen.
	ChooseFolder() (string, error)
	// Check and Save take the names and the values of "config set". was has the text
	// that the field of a list showed at first. Of such a list, only what the owner
	// added or removed there is changed.
	Check(values, was map[string]string) error
	Save(values, was map[string]string) (Saved, error)
	Calls(log string) []runtime.ClientCall
	Password() (string, error)
	Copy(text string) bool
	// Open shows an address in the browser of the owner.
	Open(address string) bool
}

// Server says what the panel knows about the running server.
type Server int

const (
	Unknown Server = iota // Nobody has asked yet.
	Stopped
	Running
	Old    // From an older version: it does not know the command "state".
	Silent // It runs, but it does not answer.
	// Foreign: it does not run, and the server of another data folder has its port.
	Foreign
)

// Report is what all pages show.
type Report struct {
	Server Server
	Own    bool   // The app has started this server, so it ends with the app.
	Said   string // The warnings of this server.
	Ended  string // Why the server of the app has just ended by itself.
	// State is from the server. When it runs not, or cannot tell it, State has what
	// the files say.
	State     instance.State
	Settings  settings.Set
	NoFolder  bool // The project folder is not there. Only for a server that does not run.
	Phones    []phone.Phone
	PhonesErr error
	// Err says why the settings cannot be read.
	Err error
}

const (
	pageStatus = iota
	pageLive
	pageProjects
	pageLevel
	pagePhone
	pageGemini
	pageSettings
	pageTools
	pageCount
)

var pageNames = [pageCount]string{"panel.status", "panel.live", "panel.projects", "panel.level", "panel.phone", "panel.gemini", "panel.settings", "panel.tools"}

const (
	lookEvery  = 2 * time.Second
	liveEvery  = time.Second / 2  // On the page Live. The server answers from its memory.
	countEvery = 30 * time.Second // The call log can have 10 MB.
	// tooLate is how long Enter or a click can still be for what was there before.
	tooLate = time.Second
)

// Panel is the control panel. It implements tea.Model.
type Panel struct {
	out      Backend
	renderer *lipgloss.Renderer
	width    int
	height   int
	every    time.Duration
	now      func() time.Time

	report Report
	asking bool // One question at a time.
	again  bool // Something has changed since the question.
	asked  int  // Counts the questions, so that only one timer leads to the next.

	page  int
	open  bool // The keys go to the page and not to the menu.
	pages [pageCount]*screen
	stack []*screen // What lies over the page: a question, a text field, a code.
	hits  []panelHit

	gone    time.Time // When a report took away what the owner had selected.
	changed time.Time // When something else came under the mouse: a screen, or other buttons.
	busy    string    // What runs now.
	note    string    // What happened last.
	failed  bool      // The note is an error.

	password string // Only while the owner wants to see it.
	adding   *adding
	pairing  *pairing
	question *question
	want     *question // The request of Gemini that the owner reads.

	table   *usage.Table
	counted time.Time
	count   bool // The log is being read.

	opening Opening
	leaving *screen // The question before the app closes.
	done    bool
}

// Opening is what the owner wants when the app opens.
type Opening struct {
	Here  string // The folder where the owner is, or empty when it is no project.
	Start bool   // Serve that folder at once, or without one the saved project.
	// Refused is the folder where the owner wanted a start, when it can be no project.
	Refused string
}

// screen is a page, or something that lies over it.
type screen struct {
	build func(c *content)
	// full says whether the screen needs the columns of the menu too.
	full func(width int) bool
	// rows is how many lines the screen must have at least.
	rows func(width int) int
	pick int  // The selected item.
	top  int  // The first line in view.
	view int  // How many lines are in view.
	free bool // The owner reads or has scrolled, so the selected item may be out of view.
	// fresh is a page that the owner has just opened. See content.start.
	fresh bool
	// key is the selected item at the last look, and seen its place. See same.
	key  string
	seen int

	input *textinput.Model // Nil: no text field.
	enter func(text string) tea.Cmd
	bad   string // What is wrong with the text.
	// was is the text that the field of a list showed at first. See Backend.Save.
	was map[string]string
}

type (
	reportMsg Report
	tickMsg   int
	doneMsg   func() tea.Cmd
	countMsg  []runtime.ClientCall
)

// NewPanel returns the panel with the page Status.
func NewPanel(out Backend) *Panel {
	p := &Panel{out: out, renderer: lipgloss.DefaultRenderer(), every: lookEvery, now: time.Now}
	for i, build := range []func(c *content){p.statusPage, p.livePage, p.projectsPage, p.levelPage, p.phonePage, p.geminiPage, p.settingsPage, p.toolsPage} {
		p.pages[i] = &screen{build: build, free: true}
	}
	return p
}

// RunPanel shows the panel until the owner closes it.
func RunPanel(out Backend, opening Opening, in io.Reader, screen io.Writer) error {
	file, ok := in.(*os.File)
	if !ok || !term.IsTerminal(int(file.Fd())) {
		return fmt.Errorf("the panel needs a terminal")
	}
	p := NewPanel(out)
	p.opening = opening
	p.renderer = lipgloss.NewRenderer(screen)
	p.width, p.height = readTermSize(int(file.Fd()))
	_, err := run(p, file, screen)
	return err
}

// Init asks for the first time.
func (p *Panel) Init() tea.Cmd { return p.ask() }

// Update implements tea.Model.
func (p *Panel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		p.width, p.height = msg.Width, msg.Height
	case tea.KeyMsg:
		return p, p.key(msg)
	case tea.MouseMsg:
		return p, p.mouse(msg)
	case tickMsg:
		if int(msg) == p.asked {
			return p, p.ask()
		}
	case reportMsg:
		p.asking = false
		p.take(Report(msg))
		begin := p.begin()
		if p.again {
			return p, tea.Batch(begin, p.ask(), p.countCalls())
		}
		if p.every == 0 { // In tests.
			return p, tea.Batch(begin, p.countCalls())
		}
		asked, every := p.asked, p.every
		if p.page == pageLive {
			every = min(every, liveEvery)
		}
		return p, tea.Batch(begin, p.countCalls(), tea.Tick(every, func(time.Time) tea.Msg { return tickMsg(asked) }))
	case doneMsg:
		p.busy = ""
		return p, tea.Batch(msg(), p.ask())
	case countMsg:
		p.count, p.counted = false, p.now()
		table := usage.Count(msg)
		p.table = &table
	}
	return p, nil
}

// ask gets a new report. When one is on the way, the next one follows at once.
func (p *Panel) ask() tea.Cmd {
	if p.asking {
		p.again = true
		return nil
	}
	p.asking, p.again = true, false
	p.asked++
	out := p.out
	return func() tea.Msg { return reportMsg(out.Look()) }
}

// take shows a new report. It also ends the wait for a phone or an app.
func (p *Panel) take(r Report) {
	if p.again { // The question was asked before the last change.
		r.Settings = p.report.Settings
	}
	top, key, before, asking := p.top(), p.top().key, p.content().keys(), p.report.State.Asking
	p.report = r
	if r.Ended != "" {
		p.say("", errors.New(tr("ended", "why", r.Ended)))
	}
	if a := p.adding; a != nil && r.PhonesErr == nil {
		for _, one := range r.Phones {
			if !slices.Contains(a.before, one) {
				p.close(a.screen)
				p.adding = nil
				p.say(i18n.T("panel.phone_added", map[string]any{"name": nameOf(one.Name)}), nil)
				break
			}
		}
	}
	if !p.again {
		p.takeRequests()
		p.takeWants()
		p.takePairing()
	}
	p.showRequest(asking)
	now := p.content().keys()
	if !slices.Equal(now, before) {
		p.changed = p.now()
	}
	if p.top() != top || key != "" && !slices.Contains(now, key) {
		p.gone = p.now()
	}
}

// do starts something that can take time. work runs beside the panel and returns
// what the panel does after it. Only one runs at a time.
func (p *Panel) do(busy string, work func() func() tea.Cmd) tea.Cmd {
	if p.busy != "" {
		return nil
	}
	p.busy, p.note = busy, ""
	return func() tea.Msg { return doneMsg(work()) }
}

// tell is do for something whose text the owner reads after it.
func (p *Panel) tell(busy string, work func() (string, error)) tea.Cmd {
	return p.do(busy, func() func() tea.Cmd {
		text, err := work()
		return func() tea.Cmd { p.say(text, err); return nil }
	})
}

// say shows what happened until the next key. An error replaces the text.
func (p *Panel) say(text string, err error) {
	p.note, p.failed = text, err != nil
	if err != nil {
		p.note = err.Error()
	}
}

// countCalls reads the call log for the page Tool use, when it is in view.
func (p *Panel) countCalls() tea.Cmd {
	log := p.report.State.Log
	if p.page != pageTools || log == "" || p.count || p.table != nil && p.now().Sub(p.counted) < countEvery {
		return nil
	}
	p.count = true
	out := p.out
	return func() tea.Msg { return countMsg(out.Calls(log)) }
}

// leave closes the app, and asks first when that ends the server. A second q is enough.
func (p *Panel) leave() tea.Cmd {
	if !p.report.Own || p.leaving != nil && p.top() == p.leaving {
		return p.quit()
	}
	pick, lines := min(p.report.State.Running.N, 1), []string{tr("leave_effect")}
	if served := p.report.State.Served; len(served) > 1 {
		lines = append(lines, "", tr("leave_served"))
		for _, one := range few(len(served), 5, cleanAll(served)) {
			lines = append(lines, "  · "+one)
		}
	}
	p.confirm(tr("leave_title"), append(lines, p.ends(p.report.State.Running)...), tr("leave_yes"), pick, p.quit)
	p.leaving = p.top()
	return nil
}

func (p *Panel) quit() tea.Cmd {
	p.done = true
	return tea.Quit
}

// inMenu reports whether the keys go to the menu.
func (p *Panel) inMenu() bool { return len(p.stack) == 0 && !p.open }

// top is the screen in view.
func (p *Panel) top() *screen {
	if n := len(p.stack); n > 0 {
		return p.stack[n-1]
	}
	return p.pages[p.page]
}

func (p *Panel) push(s *screen) {
	p.stack, p.open, p.changed = append(p.stack, s), true, p.now()
}

// close takes a screen away, with everything over it.
func (p *Panel) close(s *screen) {
	if i := slices.Index(p.stack, s); i >= 0 {
		p.stack, p.changed = p.stack[:i], p.now()
	}
}

func (p *Panel) turnTo(page int) tea.Cmd {
	p.page, p.stack, p.password, p.gone = page, nil, "", time.Time{}
	s := p.pages[page]
	s.pick, s.top, s.free, s.fresh, s.key = 0, 0, true, true, "" // From the first line, also when the only button is at the end.
	return p.countCalls()
}

func (p *Panel) key(msg tea.KeyMsg) tea.Cmd {
	s, key, covered := p.top(), msg.String(), p.covered()
	if key == "ctrl+c" {
		return p.quit()
	}
	if (key == "enter" || key == " ") && s.input == nil && p.now().Sub(p.gone) < tooLate {
		return nil // The owner pressed it for what has just gone.
	}
	p.note = ""
	if covered && key != "q" {
		return nil // First the owner must see the page again.
	}
	if s.input != nil {
		return p.typed(s, msg)
	}
	switch key {
	case "q":
		return p.leave()
	case "pgup":
		s.scroll(-5)
		return nil
	case "pgdown":
		s.scroll(5)
		return nil
	case "esc":
		if len(p.stack) > 0 {
			p.close(s)
		} else {
			p.open, p.password = false, ""
		}
		return nil
	}
	if p.inMenu() {
		switch key {
		case "up", "shift+tab":
			return p.turnTo((p.page + pageCount - 1) % pageCount)
		case "down", "tab":
			return p.turnTo((p.page + 1) % pageCount)
		case "enter", "right", " ":
			p.open, s.fresh = true, true
			return nil
		}
	}
	c := p.content()
	for _, hot := range c.hot {
		if hot.key == key && (p.open || p.split(s)) { // Not for a page that nobody sees.
			return hot.act()
		}
	}
	if p.inMenu() {
		return nil
	}
	if len(c.items) == 0 {
		switch key {
		case "up":
			s.scroll(-1)
		case "down":
			s.scroll(1)
		}
		return nil
	}
	it := c.items[c.pick]
	switch key {
	case "up", "down":
		if next := c.beside(key == "down"); next != c.pick {
			s.pick, s.free = next, false
		} else if key == "up" {
			s.scroll(-1)
		} else {
			s.scroll(1)
		}
	case "tab":
		s.pick, s.free = (c.pick+1)%len(c.items), false
	case "shift+tab":
		s.pick, s.free = (c.pick+len(c.items)-1)%len(c.items), false
	case "left", "right":
		step := 1
		if key == "left" {
			step = -1
		}
		if it.side != nil {
			return it.side(step)
		}
		if next := c.pick + step; next >= 0 && next < len(c.items) && c.items[next].line == it.line {
			s.pick, s.free = next, false
		}
	case "enter", " ":
		if it.line < s.top || s.view > 0 && it.line >= s.top+s.view {
			s.free = false // First the owner must see what it is.
		} else if it.enter != nil {
			return it.enter()
		}
	}
	return nil
}

// typed is a key in a text field.
func (p *Panel) typed(s *screen, msg tea.KeyMsg) tea.Cmd {
	switch msg.Type {
	case tea.KeyEsc:
		p.close(s)
		return nil
	case tea.KeyEnter:
		return s.enter(s.input.Value())
	case tea.KeyPgUp:
		s.scroll(-5)
		return nil
	case tea.KeyPgDown:
		s.scroll(5)
		return nil
	}
	s.free = false
	before := s.input.Value()
	next, _ := s.input.Update(msg)
	if *s.input = next; next.Value() != before {
		s.bad = ""
	}
	return nil
}

func (p *Panel) mouse(msg tea.MouseMsg) tea.Cmd {
	switch {
	case msg.Button == tea.MouseButtonWheelUp:
		p.top().scroll(-3)
		return nil
	case msg.Button == tea.MouseButtonWheelDown:
		p.top().scroll(3)
		return nil
	case msg.Action != tea.MouseActionPress || msg.Button != tea.MouseButtonLeft:
		return nil
	}
	for _, hit := range p.hits {
		if !hit.contains(msg.X, msg.Y) {
			continue
		}
		late := p.now().Sub(p.changed) < tooLate // The second half of a double click, or a click on what was there before.
		if hit.menu && !(late && len(p.stack) > 0) {
			p.note = ""
			if p.open = !p.split(p.pages[hit.index]); p.open { // Without the menu beside it, the page opens in its place.
				p.changed = p.now()
			}
			return p.turnTo(hit.index)
		}
		if late {
			return nil
		}
		p.note = ""
		s, c := p.top(), p.content()
		if hit.index >= len(c.items) || c.items[hit.index].key != hit.key {
			return nil // The page has changed since it was drawn.
		}
		was := p.open && c.pick == hit.index
		s.pick, s.free, s.fresh, p.open = hit.index, false, false, true
		// A click on a button is enough. In a list, the first click only selects.
		if it := c.items[hit.index]; (it.button || was) && it.enter != nil {
			return it.enter()
		}
		return nil
	}
	return nil
}

func (s *screen) scroll(lines int) { s.top, s.free = max(0, s.top+lines), true }

// confirm asks before something happens. The answer that changes nothing is
// selected first, unless the owner only starts something.
func (p *Panel) confirm(title string, lines []string, yes string, pick int, act func() tea.Cmd) {
	s := &screen{pick: pick}
	s.build = func(c *content) {
		c.text(c.bold(), title)
		c.blank()
		for _, line := range lines {
			if strings.HasPrefix(line, " ") { // A command, which can be long.
				c.add(short(line, c.w))
			} else {
				c.text(c.plain(), line)
			}
		}
		c.blank()
		c.buttons(
			item{label: yes, plain: pick > 0, enter: func() tea.Cmd { p.close(s); return act() }},
			item{label: i18n.T("panel.cancel", nil), enter: func() tea.Cmd { p.close(s); return nil }},
		)
	}
	p.push(s)
}

// field opens a text field. enter gets the text and closes the screen when the text
// is good.
func (p *Panel) field(title, about, value string, hidden bool, enter func(s *screen, text string) tea.Cmd) {
	input := newConfiguredInput(p.renderer, 4096)
	if hidden {
		input.EchoMode = textinput.EchoPassword
	}
	input.SetValue(value)
	input.CursorEnd()
	_ = input.Focus()
	s := &screen{input: &input}
	s.enter = func(text string) tea.Cmd { return enter(s, text) }
	s.build = func(c *content) {
		c.text(c.bold(), title)
		if about != "" {
			c.text(c.muted(), about)
		}
		c.blank()
		c.box(input)
		if s.bad != "" {
			c.text(c.red(), "! "+s.bad)
		}
	}
	p.push(s)
}

// refuse shows an error beside the text field that caused it.
func (p *Panel) refuse(s *screen, err error) {
	if s != nil && s.input != nil && slices.Contains(p.stack, s) {
		s.bad = cleanLines(err.Error())
		return
	}
	p.say("", err)
}
