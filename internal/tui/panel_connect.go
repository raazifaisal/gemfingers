package tui

import (
	"errors"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"gemfingers/internal/instance"
)

// This file is the way of a new app to its connection: the screens with what the
// owner enters in Gemini, and the requests that he approves with their code.

// pairing is a new connection that the owner lets in now.
type pairing struct {
	auto   bool // Gemini needs only the address.
	before []instance.App
	screen *screen
	until  time.Time // Zero: no report has it yet.
}

// askKey begins the key of an item for a request.
const askKey = "ask "

// showRequest brings a new request into view while the owner reads the steps. The mark
// stays where it is, so that Enter is not for something that he has not seen.
func (p *Panel) showRequest(before []instance.Asking) {
	if a := p.pairing; a == nil || p.top() != a.screen {
		return
	}
	for _, one := range p.report.State.Asking {
		if !slices.ContainsFunc(before, func(old instance.Asking) bool { return old.ID == one.ID }) {
			p.top().top, p.top().free = 0, true
		}
	}
}

// askRows shows the apps that want to connect. The code comes first, because the name
// of an app is only what it says about itself.
func (p *Panel) askRows(c *content) {
	asking := p.report.State.Asking
	if len(asking) == 0 {
		return
	}
	for _, one := range asking {
		lines := wrapWords(tr("ask_row", "code", clean(one.Code)), c.w-2)
		lines = append(lines, c.muted().Render(short(tr("ask_when", "at", one.Since.Local().Format("15:04:05"), "host", clean(one.Host)), c.w-2)))
		c.row(item{key: askKey + one.ID, verb: tr("key_answer"), enter: func() tea.Cmd { p.askApp(one); return nil }}, lines...)
	}
	c.text(c.plain(), tr("ask_only"))
	c.blank()
}

// question is a request that the owner looks at.
type question struct {
	id     string
	screen *screen
}

// askApp asks whether an app may connect. The answer is for the request and the code
// that are on this screen, whatever comes later.
func (p *Panel) askApp(one instance.Asking) {
	s := &screen{pick: 2}
	answer := func(approve bool) func() tea.Cmd {
		return func() tea.Cmd {
			if p.busy != "" {
				return nil // The answer would get lost.
			}
			p.close(s)
			out := p.out
			return p.tell(tr("changing"), func() (string, error) { return out.Answer(one.ID, one.Code, approve) })
		}
	}
	letters := strings.Split(clean(one.Code), "") // "A B C D   E F G H"
	s.build = func(c *content) {
		c.text(c.bold(), tr("ask_title"))
		c.blank()
		c.add("    " + c.accent().Render(short(strings.Join(letters, " "), c.w-4)))
		c.blank()
		c.text(c.plain(), tr("ask_warn"))
		c.blank()
		c.text(c.muted(), tr("ask_about", "at", one.Since.Local().Format("15:04:05"), "host", clean(one.Host), "name", nameOf(one.Name)))
		c.blank()
		c.buttons(
			item{label: tr("ask_yes"), plain: true, enter: answer(true)},
			item{label: tr("ask_no"), plain: true, enter: answer(false)},
			item{label: tr("cancel"), enter: func() tea.Cmd { p.close(s); return nil }},
		)
	}
	p.push(s)
	p.question = &question{one.ID, s}
}

// takeRequests closes the question when its request is over.
func (p *Panel) takeRequests() {
	q := p.question
	if q == nil {
		return
	}
	if !slices.Contains(p.stack, q.screen) {
		p.question = nil // The owner has answered.
		return
	}
	if !p.known() {
		return // The server did not answer in time, and the request can still be open.
	}
	if !slices.ContainsFunc(p.report.State.Asking, func(one instance.Asking) bool { return one.ID == q.id }) {
		p.close(q.screen)
		p.question = nil
		p.say(tr("ask_over"), nil)
	}
}

// takePairing ends the wait for an app, and takes away what does not work any more.
func (p *Panel) takePairing() {
	a, s := p.pairing, &p.report.State
	if a == nil {
		return
	}
	if p.stopped() { // Nothing on the screen works now, and the address can be gone.
		open := slices.Contains(p.stack, a.screen)
		p.close(a.screen)
		if p.pairing = nil; open {
			why := tr("pair_stopped")
			if p.report.Server == Foreign {
				why = p.foreign()
			}
			p.say("", errors.New(why))
		}
		return
	}
	if p.report.Server != Running {
		return
	}
	end := func(text string) {
		p.close(a.screen)
		p.pairing = nil
		p.say(text, nil)
	}
	for _, one := range s.Apps.First {
		if !slices.ContainsFunc(a.before, func(old instance.App) bool { return old.ID == one.ID && old.Since.Equal(one.Since) }) {
			end(tr("app_added", "name", nameOf(one.Name)))
			return
		}
	}
	switch {
	case s.Approved: // Pairing is closed for all others, and the app comes in a moment.
		p.close(a.screen)
	case s.Pairing.IsZero():
		end(tr("pair_over"))
	case a.auto != s.Auto || !a.auto && !a.until.IsZero() && !a.until.Equal(s.Pairing):
		end(tr("pair_other"))
	default:
		a.until = s.Pairing
	}
}

// pair lets one new app connect, and shows what to do in Gemini.
func (p *Panel) pair(auto bool) func() tea.Cmd {
	return func() tea.Cmd {
		out, before := p.out, p.report.State.Apps.First
		return p.do(tr("asking"), func() func() tea.Cmd {
			keys, err := out.Pair(auto)
			return func() tea.Cmd {
				if err != nil {
					p.say("", err)
					return nil
				}
				if p.pairing != nil {
					p.close(p.pairing.screen)
				}
				p.showPairing(auto, keys, before)
				return nil
			}
		})
	}
}

func (p *Panel) showPairing(auto bool, keys instance.Keys, before []instance.App) {
	s := &screen{full: func(int) bool { return true }}
	p.pairing = &pairing{auto: auto, before: before, screen: s}
	s.build = p.addressScreen
	if !auto {
		s.build = func(c *content) { p.keysScreen(c, keys) }
	}
	p.push(s)
}

// timeLeft says until when a new app can connect.
func (p *Panel) timeLeft() string {
	until := p.report.State.Pairing
	if until.IsZero() {
		return ""
	}
	left := max(0, (until.Sub(p.now())+time.Minute-1)/time.Minute)
	return tr("pair_left", "until", until.Local().Format("15:04"), "n", int(left))
}

// addressScreen is the first way: only the address. A request comes first, because in a
// small window there is no room for it under the steps.
func (p *Panel) addressScreen(c *content) {
	c.text(c.bold(), tr("pair"))
	c.blank()
	p.askRows(c)
	c.text(c.plain(), tr("connect_1"))
	c.text(c.plain(), tr("connect_2"))
	c.blank()
	p.valueRows(c, value{tr("st_address"), p.address(), p.copyAddress().act})
	c.blank()
	c.text(c.plain(), tr("connect_3"))
	c.blank()
	c.text(c.muted(), p.timeLeft())
}

// keysScreen is the second way: a client ID and a secret, and then the password.
func (p *Panel) keysScreen(c *content, keys instance.Keys) {
	base := strings.TrimSuffix(clean(p.report.State.Address), "/mcp")
	one := func(label, text string) value {
		return value{label, text, func() tea.Cmd { return p.copy(text, tr("copied", "what", label)) }}
	}
	c.text(c.bold(), tr("pair_keys"))
	c.blank()
	c.text(c.plain(), tr("connect_1"))
	c.text(c.plain(), tr("keys_2"))
	c.blank()
	p.valueRows(c,
		one("MCP server URL", base+"/mcp"), one("Client ID", keys.ID), one("Client secret", keys.Secret),
		one("Authorization URL", base+"/authorize"), one("Token URL", base+"/token"))
	c.blank()
	c.text(c.plain(), tr("keys_3"))
	c.blank()
	p.valueRows(c, value{tr("password"), tr("hidden"), p.copyPassword})
	c.blank()
	c.text(c.muted(), strings.TrimSpace(p.timeLeft()+p.stays()))
}

// stays says that the present connection goes on, when there is one.
func (p *Panel) stays() string {
	if p.report.State.Apps.N == 0 {
		return ""
	}
	return " " + tr("pair_stays")
}

// value is something for a field in Gemini.
type value struct {
	label, text string
	copy        func() tea.Cmd
}

// valueRows shows values. Enter copies the selected one.
func (p *Panel) valueRows(c *content, values ...value) {
	width := 0
	for _, one := range values {
		width = max(width, visibleWidth(one.label)+2)
	}
	for _, one := range values {
		lines := []string{c.muted().Render(padRightCells(one.label, width)) + one.text}
		if visibleWidth(lines[0]) > c.w-2 { // The value gets lines of its own.
			lines = []string{c.muted().Render(one.label)}
			for _, part := range wrapWords(one.text, c.w-4) {
				lines = append(lines, "  "+part)
			}
		}
		c.row(item{key: one.label, verb: tr("key_copy"), enter: one.copy}, lines...)
	}
}

func (p *Panel) copyPassword() tea.Cmd {
	out := p.out
	return p.tell(tr("copying"), func() (string, error) {
		text, err := out.Password()
		if err != nil {
			return "", err
		}
		return copied(out, text, tr("copied_password"))
	})
}

func (p *Panel) geminiPage(c *content) {
	if !p.trouble(c) {
		return
	}
	s := &p.report.State
	if p.local() {
		c.text(c.plain(), tr("gemini_local"))
		c.blank()
	} else {
		p.askRows(c)
	}
	width := max(visibleWidth(tr("st_address")), visibleWidth(tr("password"))) + 2
	row := func(label, value, about string, act func() tea.Cmd) {
		lines := wrapWords(value, c.w-2-width)
		for i := range lines {
			name := ""
			if i == 0 {
				name = label
			}
			lines[i] = c.muted().Render(padRightCells(name, width)) + lines[i]
		}
		c.row(item{key: label, verb: tr("key_copy"), about: about, enter: act}, lines...)
	}
	address := p.copyAddress()
	if p.local() {
		row(tr("st_address"), p.address(), tr("address_local"), address.act)
		c.hot = []hotkey{address}
		return
	}
	row(tr("st_address"), p.address(), tr("address_about"), address.act)
	out, password := p.out, tr("hidden")
	if p.password != "" {
		password = clean(p.password)
	}
	row(tr("password"), password, tr("password_about"), p.copyPassword)
	show := hotkey{"s", tr("key_show"), func() tea.Cmd {
		return p.do(tr("asking"), func() func() tea.Cmd {
			text, err := out.Password()
			return func() tea.Cmd {
				if p.password = text; err != nil {
					p.say("", err)
				}
				return nil
			}
		})
	}}
	if p.password != "" {
		show = hotkey{"s", tr("key_hide"), func() tea.Cmd { p.password = ""; return nil }}
	}
	if c.focus && c.pick < len(c.items) && c.items[c.pick].key == tr("password") {
		address = hotkey{"c", tr("key_copy_password"), p.copyPassword}
	}
	c.hot = []hotkey{address, show}

	if !p.known() {
		return
	}
	c.blank()
	about := tr("pair_about") + p.stays()
	first := item{label: tr("pair"), about: about, enter: p.pair(true)}
	second := item{label: tr("pair_keys"), about: tr("pair_keys_about"), enter: p.pair(false), plain: true}
	switch {
	case p.report.Server != Running:
		c.text(c.plain(), tr("pair_later"))
	case s.Approved:
		c.text(c.plain(), tr("pair_approved"))
		c.buttons(first, second)
	case s.Pairing.IsZero():
		c.buttons(first, second)
	case s.Auto:
		c.text(c.plain(), tr("pair_open_auto")+" "+p.timeLeft())
		c.buttons(item{label: tr("pair_steps"), enter: func() tea.Cmd { p.showPairing(true, instance.Keys{}, s.Apps.First); return nil }}, second)
	case p.pairing != nil:
		c.text(c.plain(), tr("pair_open")+" "+p.timeLeft())
		c.buttons(item{label: tr("pair_show"), enter: func() tea.Cmd { p.push(p.pairing.screen); return nil }}, item{label: tr("pair_again"), enter: p.pair(false), plain: true},
			item{label: tr("pair"), about: about, enter: p.pair(true), plain: true})
	default:
		c.text(c.plain(), tr("pair_open")+" "+p.timeLeft())
		c.buttons(item{label: tr("pair_again"), enter: p.pair(false)}, item{label: tr("pair"), about: about, enter: p.pair(true), plain: true})
	}
	c.blank()
	if s.Apps.N == 0 {
		c.text(c.plain(), tr("no_apps"))
		return
	}
	c.text(c.bold(), tr("apps"))
	for _, app := range s.Apps.First {
		about := tr("since", "day", app.Since.Local().Format("2006-01-02")) + ", " + p.used(app)
		name := short(clean(app.Name), max(c.w-4-visibleWidth(about), 10))
		c.row(item{key: "app " + app.ID, verb: tr("key_disconnect"), enter: func() tea.Cmd { p.askDisconnect(app); return nil }},
			name+"  "+c.muted().Render(short(about, c.w-4-visibleWidth(name))))
	}
	if more := s.Apps.N - len(s.Apps.First); more > 0 {
		c.add("  " + tr("more", "n", more))
	}
	c.blank()
	c.buttons(item{label: tr("end_all"), enter: p.askEndAll})
}

func (p *Panel) askDisconnect(app instance.App) {
	p.confirm(tr("disconnect_title", "name", nameOf(app.Name)), []string{tr("disconnect_effect")}, tr("disconnect_yes"), 1, func() tea.Cmd {
		out := p.out
		return p.tell(tr("changing"), func() (string, error) { return out.Disconnect(app.ID) })
	})
}

func (p *Panel) askEndAll() tea.Cmd {
	p.confirm(tr("end_title"), []string{tr("end_effect")}, tr("end_yes"), 1, func() tea.Cmd {
		return p.tell(tr("changing"), p.out.RevokeAll)
	})
	return nil
}
