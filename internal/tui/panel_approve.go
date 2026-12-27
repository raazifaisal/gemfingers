package tui

import (
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"gemfingers/internal/i18n"
	"gemfingers/internal/instance"
)

// This file is where the owner decides about what Gemini wants to do. The server asks for
// the finger, so the panel only shows the request and sends the answer.

// wantRows shows what waits for the owner, first on the page.
func (p *Panel) wantRows(c *content) {
	s := &p.report.State
	if !s.Touch || s.Waiting.N == 0 || p.report.Server != Running {
		return
	}
	c.text(c.accent(), tr("wants"))
	for _, one := range s.Waiting.First {
		lines := []string{short(p.kind(one.Kind)+": "+clean(one.Text), c.w-2)}
		if why := clean(one.Why); why != "" {
			lines = append(lines, c.muted().Render(short(i18n.T("phone.why", map[string]any{"text": why}), c.w-2)))
		}
		c.row(item{key: askKey + "want " + one.ID, verb: tr("key_answer"), enter: func() tea.Cmd { return p.openWant(one.ID) }}, lines...)
	}
	if more := s.Waiting.N - len(s.Waiting.First); more > 0 {
		c.text(c.muted(), tr("more", "n", more))
	}
	c.blank()
}

// openWant gets the whole request. The state has only its first line.
func (p *Panel) openWant(id string) tea.Cmd {
	out := p.out
	return p.do(tr("asking"), func() func() tea.Cmd {
		d, err := out.Request(id)
		return func() tea.Cmd {
			if err != nil {
				p.say("", err)
				return nil
			}
			p.showWant(d)
			return nil
		}
	})
}

// showWant asks about one request. The answer is for the text on this screen, whatever
// comes later.
func (p *Panel) showWant(d instance.Detail) {
	s := &screen{pick: 2, free: true} // From the first line. Enter first goes to the buttons.
	answer := func(approve bool) func() tea.Cmd {
		return func() tea.Cmd {
			if p.busy != "" {
				return nil // The answer would get lost.
			}
			p.close(s)
			out, busy := p.out, tr("changing")
			if approve {
				busy = tr("touch_wait")
			}
			return p.tell(busy, func() (string, error) { return out.Decide(d.ID, d.Hash, approve) })
		}
	}
	command, lines, width := exact(d.Text), []string(nil), 0
	s.build = func(c *content) {
		if c.w != width { // The text can be long, and the panel builds this often.
			lines, width = wrapExact(command, c.w), c.w
		}
		c.text(c.bold(), tr("want_title"))
		c.blank()
		if d.Why != "" {
			c.text(c.plain(), i18n.T("phone.why", map[string]any{"text": clean(d.Why)}))
		}
		if len(d.Before) > 0 {
			c.text(c.muted(), i18n.T("phone.before", map[string]any{"steps": strings.Join(cleanAll(d.Before), " → ")}))
		}
		if d.Why != "" || len(d.Before) > 0 {
			c.blank()
		}
		c.text(c.bold(), p.kind(d.Kind)+":")
		for _, line := range lines {
			c.add(c.accent().Render(line))
		}
		c.blank()
		if d.Reason != "" {
			c.text(c.plain(), tr("want_reason", "text", clean(d.Reason)))
		}
		c.text(c.muted(), clean(d.Folder))
		c.blank()
		c.buttons(
			item{label: tr("want_yes"), plain: true, enter: answer(true)},
			item{label: tr("ask_no"), plain: true, enter: answer(false)},
			item{label: tr("cancel"), enter: func() tea.Cmd { p.close(s); return nil }},
		)
	}
	p.push(s)
	p.want = &question{d.ID, s}
}

// takeWants closes the request on the screen when it is over: decided on the phone, or
// too old.
func (p *Panel) takeWants() {
	w := p.want
	if w == nil {
		return
	}
	if !slices.Contains(p.stack, w.screen) {
		p.want = nil // The owner has answered.
		return
	}
	waiting := p.report.State.Waiting
	if !p.known() || waiting.N > len(waiting.First) {
		return // It can still be open.
	}
	if !slices.ContainsFunc(waiting.First, func(one instance.Request) bool { return one.ID == w.id }) {
		p.close(w.screen)
		p.want = nil
		p.say(tr("ask_over"), nil)
	}
}

// wrapExact breaks a text of exact into lines without a change. wrapWords takes spaces
// away, and the owner must see a command exactly.
func wrapExact(text string, width int) (lines []string) {
	for line := range strings.SplitSeq(text, "\n") {
		from, used := 0, 0
		for at, r := range line {
			wide := 1
			if r >= 0x80 {
				wide = visibleWidth(string(r))
			}
			if used+wide > width && at > from {
				lines = append(lines, line[from:at])
				from, used = at, 0
			}
			used += wide
		}
		lines = append(lines, line[from:])
	}
	return lines
}
