package tui

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"gemfingers/internal/config"
	"gemfingers/internal/i18n"
	"gemfingers/internal/instance"
	"gemfingers/internal/pathid"
	"gemfingers/internal/phone"
	"gemfingers/internal/qr"
)

// tr is a text of the panel. args are pairs of a name and its value.
func tr(key string, args ...any) string {
	values := map[string]any{}
	for i := 0; i+1 < len(args); i += 2 {
		values[args[i].(string)] = args[i+1]
	}
	return i18n.T("panel."+key, values)
}

// mode is how others reach the server that runs, or the one that would start.
func (p *Panel) mode() string {
	if p.report.Server == Running {
		return p.report.State.Connect
	}
	return p.report.Settings.Config.Connect
}

// known reports whether the state is complete: from the server, or from the files
// of one that does not run.
func (p *Panel) known() bool { return p.report.Server == Running || p.stopped() }

// stopped reports whether the server of this folder does not run.
func (p *Panel) stopped() bool { return p.report.Server == Stopped || p.report.Server == Foreign }

// foreign says who has the port, and what the owner can do.
func (p *Panel) foreign() string {
	return tr("foreign_server", "port", p.report.Settings.Config.ListenPort)
}

func (p *Panel) local() bool { return p.mode() == "local" }

// trouble says why a page cannot show everything. It reports whether there is
// anything to show at all.
func (p *Panel) trouble(c *content) bool {
	switch p.report.Server {
	case Unknown:
		c.text(c.muted(), tr("asking"))
		return false
	case Old:
		c.text(c.plain(), tr("old_server"))
		c.blank()
	case Silent:
		if p.busy == "" { // During a start, this is normal for a moment.
			c.text(c.plain(), tr("silent_server"))
			c.blank()
		}
	case Foreign:
		c.text(c.plain(), p.foreign())
		c.blank()
	}
	if p.report.Err != nil {
		c.text(c.red(), "! "+cleanLines(p.report.Err.Error()))
		c.blank()
	}
	return true
}

// ago is a time in the past, in the words that a person needs.
func (p *Panel) ago(t time.Time) string {
	switch past := p.now().Sub(t); {
	case past < time.Minute:
		return tr("now")
	case past < time.Hour:
		return tr("minutes_ago", "n", int(past.Minutes()))
	case past < 24*time.Hour:
		return tr("hours_ago", "n", int(past.Hours()))
	}
	return t.Local().Format("2006-01-02")
}

func (p *Panel) used(app instance.App) string {
	if app.Used.IsZero() {
		return tr("never_used")
	}
	return tr("last_used", "when", p.ago(app.Used))
}

func levelName(name string) string {
	switch name {
	case "look", "build", "wide":
		return i18n.T("phone.level_"+name, nil)
	}
	return clean(name)
}

func (p *Panel) levelText() string {
	s := p.report.State
	if !p.known() {
		return tr("unknown")
	}
	if p.stopped() {
		return tr("level_start", "level", levelName(p.report.Settings.Config.Level))
	}
	text := levelName(s.Level)
	if end := instance.LevelEnd(s.Until, levelName(s.Next)); end != "" {
		text += ", " + end
	}
	return text
}

func (p *Panel) phoneNames() string {
	if p.report.PhonesErr != nil {
		return "! " + clean(p.report.PhonesErr.Error())
	}
	names := make([]string, len(p.report.Phones))
	for i, one := range p.report.Phones {
		names[i] = nameOf(one.Name)
	}
	if len(names) == 0 {
		return tr("none")
	}
	return strings.Join(names, ", ")
}

// few keeps a list short: the first lines, and how many more there are.
func few(n, most int, lines []string) []string {
	lines = lines[:min(len(lines), most)]
	if more := n - len(lines); more > 0 {
		lines = append(lines, tr("more", "n", more))
	}
	return lines
}

// summary is beside the name of the page in the menu of a narrow window.
func (p *Panel) summary(page int) string {
	s := &p.report.State
	switch page {
	case pageStatus:
		if s.Waiting.N > 0 {
			return tr("sum_waiting", "n", s.Waiting.N)
		}
		if p.report.Server == Running {
			return tr("sum_running", "n", s.Running.N)
		}
		return ""
	case pageProjects:
		if _, names, now := p.projects(); now >= 0 {
			return clean(names[now])
		}
		return tr("none")
	case pageLevel:
		return p.levelText()
	case pagePhone:
		return p.phoneNames()
	case pageGemini:
		if !p.known() {
			return ""
		} else if n := len(s.Asking); n > 0 {
			return tr("sum_asking", "n", n)
		} else if len(s.Apps.First) == 0 {
			return tr("not_connected")
		}
		return clean(s.Apps.First[0].Name)
	case pageSettings:
		if n := len(s.Changed); n > 0 {
			return tr("sum_changed", "n", n)
		}
	}
	return ""
}

func (p *Panel) statusPage(c *content) {
	if !p.trouble(c) {
		return
	}
	r, s := &p.report, &p.report.State
	if r.Server == Stopped {
		c.text(c.bold(), tr("stopped_server"))
		c.blank()
	}
	p.askRows(c)
	p.wantRows(c)
	width := 0
	for _, key := range []string{"project", "level", "gemini", "phones", "address", "waiting", "commands", "blocked", "files", "said", "served", "now"} {
		width = max(width, visibleWidth(tr("st_"+key))+2)
	}
	pair := func(key string, texts ...string) { c.pair(width, tr("st_"+key), texts...) }
	each := func(lines []string) []string {
		for i, line := range lines {
			lines[i] = short("· "+line, c.w-width)
		}
		return lines
	}

	pair("project", clean(s.Workspace))
	if len(s.Served) > 1 {
		var others []string
		for i, name := range config.ProjectNames(s.Served) {
			if !p.isSaved(s.Served[i]) {
				others = append(others, clean(name))
			}
		}
		pair("served", few(len(others), 5, others)...)
	}
	pair("level", p.levelText())
	var apps []string
	for _, app := range s.Apps.First {
		apps = append(apps, nameOf(app.Name)+", "+p.used(app))
	}
	switch {
	case p.local():
		pair("gemini", tr("local_only"))
	case !p.known():
		pair("gemini", tr("unknown"))
	case s.Apps.N == 0:
		pair("gemini", tr("not_connected"))
	default:
		pair("gemini", few(s.Apps.N, 3, apps)...)
	}
	pair("address", p.address())
	pair("phones", p.phoneNames())
	if s.Files > 0 {
		pair("files", tr("files_wait", "n", s.Files))
	}
	if r.Server == Running {
		c.blank()
		if len(s.Steps) > 0 {
			pair("now", p.liveText())
		}
		if s.Waiting.N == 0 {
			pair("waiting", tr("nothing"))
		} else {
			where := tr("where_console", "url", clean(s.Console))
			if s.Page.Ready {
				where = tr("where_phone", "url", clean(s.Console))
			}
			if s.Touch {
				where = tr("where_app")
			}
			var lines []string
			for _, one := range s.Waiting.First {
				line := p.kind(one.Kind) + ": "
				if one.Why != "" {
					line += clean(one.Why) + " · "
				}
				lines = append(lines, line+clean(one.Text))
			}
			head := tr("requests", "n", s.Waiting.N, "where", where)
			if s.Waiting.N == 1 {
				head = tr("request", "where", where)
			}
			if s.Touch { // They are at the top.
				pair("waiting", head)
			} else {
				pair("waiting", append([]string{head}, each(few(s.Waiting.N, 3, lines))...)...)
			}
		}
		if s.Running.N == 0 {
			pair("commands", tr("nothing"))
		} else {
			pair("commands", append([]string{strconv.Itoa(s.Running.N)}, each(few(s.Running.N, 3, cleanAll(s.Running.First)))...)...)
		}
		if s.Blocked == 0 {
			pair("blocked", tr("nothing"))
		} else {
			pair("blocked", tr("blocked_see", "n", s.Blocked, "url", clean(s.Console)))
		}
	}
	if r.Said != "" {
		lines := strings.Split(r.Said, "\n")
		lines = lines[max(0, len(lines)-5):]
		for i, line := range lines {
			lines[i] = clean(line)
		}
		c.blank()
		pair("said", lines...)
	}
	c.blank()
	switch r.Server {
	case Stopped:
		c.buttons(p.starts()...)
	case Foreign: // Nothing to start on this port, and nothing to stop.
	default:
		c.buttons(item{label: tr("stop"), enter: p.askStop})
		if c.foot = tr("close_safe"); r.Own {
			c.foot = tr("close_stops")
		}
	}
	if r.Server == Running && s.Waiting.N > 0 {
		c.hot = append(c.hot, p.openConsole())
	}
	c.hot = append(c.hot, p.copyAddress())
}

func cleanAll(texts []string) []string {
	out := make([]string, len(texts))
	for i, text := range texts {
		out[i] = clean(text)
	}
	return out
}

func (p *Panel) kind(kind string) string {
	switch kind {
	case "command", "file", "role":
		return tr("kind_" + kind)
	}
	return clean(kind)
}

func (p *Panel) address() string {
	if p.report.State.Address == "" {
		return tr("address_later")
	}
	return clean(p.report.State.Address)
}

func (p *Panel) copyAddress() hotkey {
	return hotkey{"c", tr("key_copy_address"), func() tea.Cmd {
		if p.report.State.Address == "" {
			p.say(tr("address_later"), nil)
			return nil
		}
		return p.copy(p.report.State.Address, tr("copied_address"))
	}}
}

func (p *Panel) openConsole() hotkey {
	return hotkey{"o", tr("key_console"), func() tea.Cmd {
		out, address := p.out, p.report.State.Console
		return p.tell(tr("opening"), func() (string, error) {
			if !out.Open(address) {
				return "", errors.New(tr("not_opened", "url", clean(address)))
			}
			return tr("opened"), nil
		})
	}}
}

func (p *Panel) copy(text, done string) tea.Cmd {
	out := p.out
	return p.tell(tr("copying"), func() (string, error) { return copied(out, text, done) })
}

func copied(out Backend, text, done string) (string, error) {
	if !out.Copy(text) {
		return "", errors.New(tr("not_copied"))
	}
	return done, nil
}

// starts are the buttons for a start: first for the folder where the owner is, then for
// the saved project.
func (p *Panel) starts() (buttons []item) {
	saved := p.report.State.Workspace
	add := func(folder, path string) {
		label := tr("start")
		if path != "" {
			label = tr("start_for", "name", short(clean(p.nameOf(path)), 30))
		}
		buttons = append(buttons, item{key: "start " + path, label: label, enter: func() tea.Cmd { return p.askStart(folder, path, false) }})
	}
	if here := p.opening.Here; here != "" && !p.isSaved(here) {
		add(here, here)
	}
	if saved != "" || len(buttons) == 0 {
		add("", saved)
	}
	return buttons
}

// nameOf is the short name of a folder, as on the page Projects.
func (p *Panel) nameOf(folder string) string {
	folders := p.report.Settings.Config.Projects
	known, ok := config.KnownProject(folders, folder)
	if !ok {
		known, folders = folder, append(slices.Clone(folders), folder)
	}
	return config.ProjectNames(folders)[slices.Index(folders, known)]
}

func (p *Panel) isSaved(folder string) bool {
	saved := p.report.State.Workspace
	return saved != "" && pathid.Same(pathid.Canonical(saved), pathid.Canonical(folder))
}

// begin does what the owner wanted when the app opened, one time.
func (p *Panel) begin() tea.Cmd {
	if !p.opening.Start || p.report.Server == Unknown {
		return nil
	}
	p.opening.Start = false
	here := p.opening.Here
	_, known := config.KnownProject(p.report.Settings.Config.Projects, here)
	if p.opening.Refused != "" && p.report.Server != Running {
		cmd := p.turnTo(pageProjects)
		p.open = true
		p.say("", errors.New(tr("not_here", "path", clean(p.opening.Refused))))
		return cmd
	}
	switch p.report.Server {
	case Stopped, Foreign: // A flag can give this one another port.
		if here == "" || p.isSaved(here) {
			return p.askStart("", p.report.State.Workspace, true)
		}
		return p.askStart(here, here, known) // Gemini gets a new folder only after a question.
	case Running:
		if here == "" || p.isSaved(here) || p.isServed(here) {
			p.say(tr("runs_already"), nil)
			return nil
		}
		serve := func() tea.Cmd { return p.pickProject(here, p.nameOf(here), nil) }
		if known {
			return serve()
		}
		p.confirm(tr("serve_title", "name", clean(p.nameOf(here))), []string{tr("serve_effect", "path", clean(here))}, tr("serve_yes"), 0, serve)
	}
	return nil
}

// askStart starts the server for a folder, or for the saved project when it is empty.
// path is the folder for the eyes of the owner. sure means that there is no question,
// because the owner has typed the command for it.
func (p *Panel) askStart(folder, path string, sure bool) tea.Cmd {
	if folder == "" && p.report.NoFolder {
		p.say("", errors.New(tr("start_no_folder", "path", inWords("workspace", p.report.Settings.Config.Workspace))))
		return nil
	}
	start := func() tea.Cmd {
		return p.tell(tr("starting"), func() (string, error) { return p.out.Start(folder) })
	}
	return p.checkStart(func() tea.Cmd {
		if sure {
			return start()
		}
		p.confirmStart(path, start)
		return nil
	})
}

// confirmStart names what the start opens.
func (p *Panel) confirmStart(path string, start func() tea.Cmd) {
	cfg := p.report.Settings.Config
	var lines []string
	if path != "" {
		lines = append(lines, tr("start_project", "path", clean(path)))
	}
	switch {
	case cfg.Connect == "local":
		lines = append(lines, tr("start_local"))
	case p.report.State.Address == "":
		lines = append(lines, tr("start_open_new"))
	default:
		lines = append(lines, tr("start_open", "url", clean(p.report.State.Address)))
	}
	if cfg.Connect != "local" && cfg.RemoteConsole {
		lines = append(lines, tr("start_console"))
	}
	if cfg.Connect != "local" && cfg.PhonePage {
		lines = append(lines, tr("start_page"))
	}
	if opensNetwork(cfg.ListenHost) {
		lines = append(lines, tr("start_network", "host", clean(cfg.ListenHost), "port", cfg.ListenPort))
	}
	lines = append(lines, tr("start_here"))
	p.confirm(tr("start_title"), lines, tr("start_yes"), 0, start)
}

func (p *Panel) askStop() tea.Cmd {
	lines := []string{tr("stop_effect")}
	if p.report.Server == Running {
		lines = append(lines, p.ends(p.report.State.Running)...)
	} else {
		lines = append(lines, tr("stop_unknown"))
	}
	p.confirm(tr("stop_title"), lines, tr("stop_yes"), 1, func() tea.Cmd { return p.tell(tr("stopping"), p.out.Stop) })
	return nil
}

// ends names the commands that a step stops.
func (p *Panel) ends(commands instance.Commands) []string {
	if commands.N == 0 {
		return nil
	}
	lines := []string{"", tr("ends", "n", commands.N)}
	for _, line := range few(commands.N, 5, cleanAll(commands.First)) {
		lines = append(lines, "  · "+line)
	}
	return lines
}

func (p *Panel) levelPage(c *content) {
	if !p.trouble(c) || p.report.Server == Old || p.report.Server == Silent {
		return
	}
	s := p.report.State
	level, running := s.Level, p.report.Server == Running
	if running {
		c.text(c.bold(), tr("level_now", "level", p.levelText()))
	} else {
		level = p.report.Settings.Config.Level
		c.text(c.bold(), tr("level_stopped"))
	}
	c.blank()
	mark := func(on bool) string {
		if on {
			return c.style().Foreground(colorSelected).Render("●") + " "
		}
		return "○ "
	}
	about := func(key string) []string {
		return wrapWords(i18n.T(key, nil), c.w-4)
	}
	row := func(name, label string, on bool, act func() tea.Cmd) {
		if label = mark(on) + label; on {
			label += "  " + tr("active")
		}
		lines := []string{label}
		for _, line := range about("level." + name) {
			lines = append(lines, "  "+line)
		}
		if on {
			c.start = len(c.items)
		}
		c.row(item{enter: act}, lines...)
		c.blank()
	}
	set := func(name, limit string, stops instance.Commands) func() tea.Cmd {
		return func() tea.Cmd {
			out := p.out
			act := func() tea.Cmd {
				return p.tell(tr("changing"), func() (string, error) {
					text, err := out.Level(name, limit)
					if lines := strings.Split(text, "\n"); len(lines) > 1 { // The second one says what the page says.
						text = strings.Join(slices.Delete(lines, 1, 2), "\n")
					}
					return text, err
				})
			}
			if stops.N == 0 {
				return act()
			}
			p.confirm(tr("level_title", "level", levelName(name)), p.ends(stops)[1:], tr("yes_change"), 1, act)
			return nil
		}
	}
	if !running {
		for _, name := range []string{"look", "build"} {
			row(name, levelName(name), level == name, func() tea.Cmd { return p.change(map[string]string{"level": name}, nil) })
		}
		return
	}
	open := level == "build" && s.Until.IsZero()
	row("look", levelName("look"), level == "look", set("look", "", s.Stops))
	row("build", levelName("build"), open, set("build", "", s.StopsBuild))
	timed := level == "build" && !open
	var hours []item
	for _, n := range []string{"1", "3", "8"} {
		hours = append(hours, item{label: i18n.T("phone.hours", map[string]any{"hours": n}), plain: true, enter: set("build", n+"h", s.StopsBuild)})
	}
	if timed {
		c.start = len(c.items)
	}
	c.inline("  "+mark(timed)+tr("level_hours")+"  ", hours...)
	for _, line := range about("panel.level_hours_about") {
		c.add("    " + line)
	}
	c.blank()
	row("wide", tr("level_wide"), level == "wide", func() tea.Cmd {
		p.confirm(tr("wide_title"), []string{tr("risk_network")}, tr("yes_change"), 1, set("wide", "", instance.Commands{}))
		return nil
	})
}

// adding is a phone that the owner lets in now.
type adding struct {
	before []phone.Phone
	screen *screen
}

func (p *Panel) phonePage(c *content) {
	if !p.trouble(c) {
		return
	}
	r := &p.report
	page := r.State.Page
	switch {
	case r.PhonesErr != nil:
		c.text(c.red(), "! "+cleanLines(r.PhonesErr.Error()))
	case len(r.Phones) == 0:
		c.text(c.plain(), tr("no_phones"))
	default:
		c.text(c.plain(), tr("phones_can"))
	}
	c.blank()
	nameWidth := 0
	for _, one := range r.Phones {
		nameWidth = min(max(nameWidth, visibleWidth(nameOf(one.Name))), c.w/2)
	}
	for _, one := range r.Phones {
		c.row(item{verb: tr("key_remove"), enter: func() tea.Cmd { p.askRemove(one.Name); return nil }},
			padRightCells(short(nameOf(one.Name), nameWidth), nameWidth+2)+short(tr("since", "day", clean(one.Added)), c.w-nameWidth-4))
	}
	if len(r.Phones) > 0 {
		c.blank()
	}
	c.buttons(item{label: tr("add_phone"), enter: p.askPhone})
	c.blank()
	p.settingRow(c, setting{key: "approval-page", choices: offOn("off", "tailnet")})
	if r.Server == Running && !p.local() {
		c.blank()
		switch {
		case page.Address != "" && !page.Ready && len(r.Phones) > 0:
			c.text(c.plain(), tr("page_new_name"))
		case page.Address != "":
			c.text(c.plain(), tr("page_open", "url", clean(page.Address)))
		case page.Wanted:
			c.text(c.red(), "! "+i18n.T("phone.off", map[string]any{"reason": cleanLines(page.Why)}))
		}
	}
}

func (p *Panel) askRemove(name string) {
	p.confirm(tr("remove_title", "name", nameOf(name)), []string{tr("remove_effect")}, tr("remove_yes"), 1, func() tea.Cmd {
		out := p.out
		return p.tell(tr("changing"), func() (string, error) { return out.RemovePhone(name) })
	})
}

// askPhone asks for the name, and then the server for a code. Before that it says
// what is missing.
func (p *Panel) askPhone() tea.Cmd {
	r := &p.report
	missing := ""
	switch {
	case r.Server == Old:
		missing = tr("old_server")
	case r.Server == Silent:
		missing = tr("silent_server")
	case r.Server == Foreign:
		missing = p.foreign()
	case r.Settings.Config.Connect == "local" || p.local():
		missing = tr("add_local")
	case !r.Settings.Config.PhonePage:
		missing = tr("add_page_off")
	case r.Server == Stopped:
		missing = tr("add_stopped")
	case !r.State.Page.Wanted:
		missing = tr("add_restart")
	}
	if missing != "" {
		p.say("", errors.New(missing))
		return nil
	}
	name := "iPhone"
	for n := 2; slices.ContainsFunc(r.Phones, func(one phone.Phone) bool { return strings.EqualFold(one.Name, name) }); n++ {
		name = "iPhone " + strconv.Itoa(n)
	}
	p.field(tr("add_title"), tr("add_about"), name, false, func(s *screen, text string) tea.Cmd { return p.invite(s, text) })
	return nil
}

func (p *Panel) invite(from *screen, name string) tea.Cmd {
	out, before := p.out, p.report.Phones
	return p.do(tr("asking"), func() func() tea.Cmd {
		invitation, err := out.AddPhone(strings.TrimSpace(name))
		return func() tea.Cmd {
			if err != nil {
				p.refuse(from, err)
				return nil
			}
			p.close(from)
			p.showCode(invitation, before)
			return nil
		}
	})
}

// showCode shows the QR code beside the steps. A code that is cut or scrolled does
// not work, so it is there only when all of it fits.
func (p *Panel) showCode(invitation phone.Invitation, before []phone.Phone) {
	const gap, narrowest, widest = 3, 26, 48
	code, codeWidth, err := qr.Lines(invitation.Link(), 2)
	title, address, digits := tr("scan_title", "name", nameOf(invitation.Name)), clean(invitation.URL), clean(invitation.Code)
	left := func() int {
		if p.report.Server != Running {
			return 0
		}
		return int((invitation.Until.Sub(p.now()) + time.Minute - 1) / time.Minute)
	}
	wrapAll := func(width int, texts ...string) (lines []string) {
		for _, text := range texts {
			lines = append(lines, wrapWords(text, width)...)
		}
		return lines
	}
	// The way without a camera is under the code, where a long address has room, or
	// beside it when the window is too low for that.
	arrange := func(width, height int) (beside, below []string, rows int) {
		side, other := min(width-codeWidth-gap, widest), tr("scan_else", "url", address, "code", digits)
		steps, time := []string{title, "", tr("scan_1"), tr("scan_2"), tr("scan_3"), ""}, tr("code_left", "n", left())
		beside, below = wrapAll(side, append(steps, time)...), wrapAll(width, "", other)
		if rows = max(len(code), len(beside)) + len(below); rows <= height {
			return beside, below, rows
		}
		beside = wrapAll(side, append(steps, other, "", time)...)
		return beside, nil, max(len(code), len(beside))
	}
	fits := func(width, height, rows int) bool {
		return err == nil && width >= codeWidth+gap+narrowest && rows <= height
	}
	s := &screen{}
	s.full = func(width int) bool {
		return width-3-p.menuWidth()-visibleWidth(menuGap) < codeWidth+gap+narrowest
	}
	s.rows = func(width int) int {
		_, height := p.size()
		if _, _, rows := arrange(width, height-2); fits(width, height-2, rows) {
			return rows
		}
		return 0 // Only the text, which can scroll.
	}
	s.build = func(c *content) {
		if left() <= 0 {
			c.text(c.plain(), tr("code_over"))
			c.blank()
			c.buttons(item{label: tr("new_code"), enter: func() tea.Cmd { return p.invite(s, invitation.Name) }})
			return
		}
		beside, below, rows := arrange(c.w, c.h)
		if !fits(c.w, c.h, rows) {
			c.text(c.bold(), title)
			c.blank()
			for _, text := range []string{tr("scan_1"), tr("type_2", "url", address), tr("type_3", "code", digits), "", tr("code_left", "n", left())} {
				c.text(c.plain(), text)
			}
			if err == nil {
				_, _, low := arrange(codeWidth+gap+narrowest, 0)
				c.blank()
				c.text(c.muted(), tr("code_size", "w", codeWidth+gap+narrowest+3, "h", low+2))
			}
			return
		}
		beside[0] = c.bold().Render(beside[0])
		for i := range max(len(code), len(beside)) {
			line := strings.Repeat(" ", codeWidth)
			if i < len(code) {
				line = code[i]
			}
			if i < len(beside) {
				line += strings.Repeat(" ", gap) + beside[i]
			}
			c.add(line)
		}
		for _, line := range below {
			c.add(line)
		}
	}
	p.push(s)
	p.adding = &adding{before: before, screen: s}
}

func (p *Panel) toolsPage(c *content) {
	if !p.trouble(c) {
		return
	}
	c.text(c.bold(), i18n.T("web.usage", nil))
	switch t := p.table; {
	case p.report.State.Log == "":
		c.text(c.plain(), i18n.T("web.usage_off", nil))
	case t == nil:
		c.text(c.muted(), tr("counting"))
	case t.Calls == 0:
		c.text(c.plain(), i18n.T("web.usage_none", nil))
	default:
		c.text(c.muted(), t.SinceText()+" "+t.StepsText())
		c.blank()
		head := []string{}
		for _, key := range []string{"tool", "calls", "failed", "time", "longest", "size", "share"} {
			head = append(head, tr("col_"+key))
		}
		rows := [][]string{head}
		for _, use := range t.Tools {
			rows = append(rows, t.Cells(use))
		}
		c.table(rows, 4, 3, 2) // First the longest call goes, then the time, then the failed calls.
	}
}

// table adds rows of texts. The first column is a name, and the others are numbers.
// When it is too wide, the columns in drop go away one after the other.
func (c *content) table(rows [][]string, drop ...int) {
	const gap, shortest = 2, 10
	widths := make([]int, len(rows[0]))
	for _, row := range rows {
		for i, cell := range row {
			widths[i] = max(widths[i], visibleWidth(cell))
		}
	}
	gone := map[int]bool{}
	numbers := func() (sum int) {
		for i := 1; i < len(widths); i++ {
			if !gone[i] {
				sum += gap + widths[i]
			}
		}
		return sum
	}
	for _, i := range drop {
		if min(widths[0], 17)+numbers() > c.w {
			gone[i] = true
		}
	}
	name := min(widths[0], max(c.w-numbers(), shortest))
	for y, row := range rows {
		line := padRightCells(short(row[0], name), name)
		for i := 1; i < len(row); i++ {
			if !gone[i] {
				line += strings.Repeat(" ", gap+widths[i]-visibleWidth(row[i])) + row[i]
			}
		}
		if y == 0 {
			line = c.muted().Render(line)
		}
		c.add(line)
	}
}
