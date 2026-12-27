package tui

import (
	"net"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"gemfingers/internal/i18n"
	"gemfingers/internal/settings"
	"gemfingers/internal/setup"
	"gemfingers/internal/tunnel"
)

// setting is one of config.SetKeys. Its texts are panel.set_KEY for the name,
// panel.about_KEY for the sentence that explains it, and panel.risk_KEY for what
// the owner confirms.
type setting struct {
	key     string
	choices []string // Empty: the owner types the value.
}

func offOn(off, on string) []string { return []string{off, on} }

// settingGroups has every key of config.SetKeys one time.
var settingGroups = []struct {
	name string
	all  []setting
}{
	{"project", []setting{{key: "workspace"}}},
	{"connection", []setting{{key: "connect", choices: setup.Modes}, {key: "public-url"}, {key: "port"}, {key: "listen-host"}, {key: "bearer-token"}}},
	{"internet", []setting{{key: "network", choices: []string{"list", "off", "open"}}, {key: "allow-hosts"}, {key: "allow-ports"}}},
	{"access", []setting{{key: "level", choices: []string{"look", "build"}}, {key: "pass-env"},
		{key: "allow-ssh", choices: offOn("false", "true")}, {key: "show-home", choices: offOn("false", "true")}}},
	{"phone", []setting{{key: "approval-page", choices: offOn("off", "tailnet")}, {key: "remote-console", choices: offOn("false", "true")}}},
	{"checks", []setting{{key: "check-command"}, {key: "hold-ms"}}},
	{"language", []setting{{key: "language", choices: []string{"en", "zh"}}}},
	{"cloudflare", []setting{{key: "cf-token"}, {key: "cf-protocol", choices: []string{"auto", "http2", "quic"}}, {key: "cf-proxy"}}},
}

// Saved is what Backend.Save did.
type Saved struct {
	Settings settings.Set
	Made     string // A new Bearer token.
	Warning  error  // The change is saved, but something else did not work.
}

// value is the value of a setting now, in the form of "config set".
func (p *Panel) value(key string) string { return p.report.Settings.Value(key) }

// inWords is a value as the owner reads it.
func inWords(key, value string) string {
	switch {
	case settings.Hidden(key) && value != "":
		return tr("is_set")
	case settings.Hidden(key):
		return tr("not_set")
	case key == "connect":
		return i18n.T("mode."+value, nil)
	case key == "network":
		return tr("network_" + value)
	case key == "level":
		return levelName(value)
	case key == "language":
		return map[string]string{"en": "English", "zh": "中文"}[value]
	case value == "true" || value == "tailnet":
		return tr("on")
	case value == "false" || value == "off":
		return tr("off")
	case key == "cf-proxy" && value != "":
		return clean(tunnel.MaskProxyURL(value))
	case key == "hold-ms":
		return value + " ms"
	case key == "check-command" && value == "":
		return tr("by_itself")
	case key == "listen-host" && value == "":
		return "127.0.0.1"
	case value == "":
		return tr("none")
	}
	return clean(strings.ReplaceAll(value, ",", ", "))
}

func (p *Panel) settingsPage(c *content) {
	if !p.trouble(c) || p.report.Err != nil {
		return
	}
	for i, group := range settingGroups {
		if i > 0 {
			c.blank()
		}
		c.text(c.accent(), tr("group_"+group.name))
		for _, one := range group.all {
			p.settingRow(c, one)
		}
	}
}

func (p *Panel) settingRow(c *content, one setting) {
	name := tr("set_" + one.key)
	width := 0
	for _, group := range settingGroups {
		for _, other := range group.all {
			width = max(width, visibleWidth(tr("set_"+other.key)))
		}
	}
	if p.page != pageSettings { // It stands alone there.
		width = visibleWidth(name)
	}
	width = min(width, (c.w-2)/2)
	value := inWords(one.key, p.value(one.key))
	it := item{about: tr("about_" + one.key), verb: tr("key_change"), enter: func() tea.Cmd { return p.edit(one) }}
	if len(one.choices) > 0 && one.key != "connect" {
		it.side = func(step int) tea.Cmd { return p.turn(one, step) }
	}
	line := padRightCells(short(name, width), width+2) + short(value, c.w-2-width-2)
	if visibleWidth(value) > c.w-2-width-2 {
		it.about += "\n" + value
	}
	lines := []string{line}
	if p.report.Server == Running && slices.Contains(p.report.State.Changed, one.key) {
		mark := c.accent().Render("↻ " + tr("next_start"))
		if visibleWidth(line)+2+visibleWidth(mark) <= c.w-2 {
			lines[0] += "  " + mark
		} else {
			lines = append(lines, "  "+mark)
		}
	}
	c.row(it, lines...)
}

// turn takes the next choice, or the one before.
func (p *Panel) turn(one setting, step int) tea.Cmd {
	n := len(one.choices)
	at := max(slices.Index(one.choices, p.value(one.key)), 0)
	return p.change(map[string]string{one.key: one.choices[(at+step+n)%n]}, nil)
}

// edit changes a setting after Enter: the next choice, a list, or a text field.
func (p *Panel) edit(one setting) tea.Cmd {
	key, old := one.key, p.value(one.key)
	switch {
	case key == "connect":
		p.pickConnection()
		return nil
	case len(one.choices) > 0:
		return p.turn(one, 1)
	case key == "public-url" && p.report.Settings.Config.Connect == "local":
		p.say(tr("url_local"), nil)
		return nil
	}
	hidden, shown := settings.Hidden(key), old
	if hidden || key == "cf-proxy" && inWords(key, old) != clean(old) { // It has a password.
		shown = ""
	}
	about := tr("about_" + key)
	if hidden {
		about += " " + tr("type_hidden")
	}
	p.field(tr("set_"+key), about, shown, hidden, func(s *screen, text string) tea.Cmd {
		text = strings.TrimSpace(text)
		switch {
		case text == "" && old != "" && shown == "":
			p.confirm(tr("delete_title", "name", tr("set_"+key)), []string{tr("delete_effect")}, tr("delete_yes"), 1,
				func() tea.Cmd { return p.save(map[string]string{key: ""}, s) })
			return nil
		case text == shown:
			p.close(s)
			return nil
		}
		switch key {
		case "allow-hosts", "allow-ports", "pass-env":
			s.was = map[string]string{key: shown}
		}
		return p.change(map[string]string{key: text}, s)
	})
	return nil
}

func (p *Panel) pickConnection() {
	now := p.value("connect")
	s := &screen{pick: max(slices.Index(setup.Modes, now), 0)}
	s.build = func(c *content) {
		c.text(c.bold(), tr("set_connect"))
		c.blank()
		for _, mode := range setup.Modes {
			label := "○ " + inWords("connect", mode)
			if mode == now {
				label = "● " + inWords("connect", mode) + "  " + tr("active")
			}
			lines := []string{label}
			for _, line := range wrapWords(tr("mode_"+mode), c.w-4) {
				lines = append(lines, "  "+line)
			}
			c.row(item{enter: func() tea.Cmd { return p.connect(s, mode, now) }}, lines...)
			c.blank()
		}
	}
	p.push(s)
}

// connect changes how others reach the server. Only the mode public needs an
// address from the owner, and both are saved in one step.
func (p *Panel) connect(from *screen, mode, now string) tea.Cmd {
	switch mode {
	case now:
		p.close(from)
		return nil
	case "public":
		p.field(tr("set_public-url"), tr("about_public-url"), "https://", false, func(s *screen, text string) tea.Cmd {
			return p.change(map[string]string{"connect": mode, "public-url": strings.TrimSpace(text)}, s)
		})
		return nil
	}
	return p.change(map[string]string{"connect": mode}, from)
}

// risk is what the owner must confirm: a change that gives Gemini or the internet
// more. Without one, it is empty. was is as for Backend.Save.
func (p *Panel) risk(key, value string, was map[string]string) string {
	old := p.value(key)
	if text, ok := was[key]; ok {
		old = text
	}
	more := false
	switch key {
	case "network":
		more = value == "open"
	case "show-home", "allow-ssh", "remote-console":
		more = value == "true"
	case "connect":
		more = value != "local"
	case "listen-host":
		more = opensNetwork(value)
	case "bearer-token":
		more = value != ""
	case "allow-ports", "pass-env":
		had := strings.Split(old, ",")
		more = slices.ContainsFunc(strings.Split(value, ","), func(one string) bool {
			one = strings.TrimSpace(one)
			return one != "" && !slices.Contains(had, one)
		})
	}
	if !more || value == old {
		return ""
	}
	return tr("risk_" + key)
}

// opensNetwork reports whether other computers can reach a server that listens
// here.
func opensNetwork(host string) bool {
	host = strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
	ip := net.ParseIP(host)
	return host != "" && host != "localhost" && (ip == nil || !ip.IsLoopback())
}

// change saves a value. When it gives more, the owner confirms it first, but only a
// value that is good. from is the screen with the text field, or nil.
func (p *Panel) change(values map[string]string, from *screen) tea.Cmd {
	var was map[string]string
	if from != nil {
		was = from.was
	}
	var title string
	var risks []string
	for _, group := range settingGroups {
		for _, one := range group.all {
			value, ok := values[one.key]
			if !ok {
				continue
			}
			if risk := p.risk(one.key, value, was); risk != "" {
				title = tr("set_"+one.key) + ": " + short(inWords(one.key, value), 60)
				risks = append(risks, risk)
			}
		}
	}
	if len(risks) == 0 {
		return p.save(values, from)
	}
	out := p.out
	return p.do(tr("saving"), func() func() tea.Cmd {
		err := out.Check(values, was)
		return func() tea.Cmd {
			switch {
			case err != nil:
				p.refuse(from, err)
			case from == nil || slices.Contains(p.stack, from): // Otherwise the owner has gone back.
				p.confirm(title, risks, tr("yes_change"), 1, func() tea.Cmd { return p.save(values, from) })
			}
			return nil
		}
	})
}

func (p *Panel) save(values map[string]string, from *screen) tea.Cmd {
	var was map[string]string
	if from != nil {
		was = from.was
	}
	out := p.out
	return p.do(tr("saving"), func() func() tea.Cmd {
		saved, err := out.Save(values, was)
		note := ""
		if saved.Made != "" {
			if note = tr("bearer_copied"); !out.Copy(saved.Made) {
				note = tr("bearer_shown", "token", saved.Made)
			}
		}
		return func() tea.Cmd {
			if err != nil {
				p.refuse(from, err)
				return nil
			}
			if slices.Contains(p.stack, from) {
				p.stack = nil
			}
			p.report.Settings = saved.Settings
			i18n.ApplyConfig(saved.Settings.Config.Language)
			switch {
			case saved.Warning != nil:
				p.say("", saved.Warning)
			case saved.Made != "":
				p.say(note, nil)
			case p.report.Server == Old || p.report.Server == Silent: // Its rows get no mark.
				p.say(tr("saved_next"), nil)
			default:
				p.say(tr("saved"), nil)
			}
			return nil
		}
	})
}
