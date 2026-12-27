package tui

import (
	"time"

	"gemfingers/internal/instance"
)

// livePage shows each step of Gemini when it begins. Its own page shows the work only
// at the end of an answer.
func (p *Panel) livePage(c *content) {
	if !p.trouble(c) {
		return
	}
	p.wantRows(c)
	steps := p.report.State.Steps
	switch {
	case p.report.Server == Stopped:
		c.text(c.plain(), tr("stopped_server"))
		return
	case len(steps) == 0:
		c.text(c.plain(), tr("live_none"))
		return
	}
	c.text(c.bold(), p.liveText())
	c.blank()
	for _, step := range steps {
		mark, took := c.style().Foreground(colorSelected).Render("✓"), p.lasted(step)
		switch {
		case step.End.IsZero():
			mark = c.accent().Render("▸")
		case step.Failed:
			mark = c.red().Render("✗")
		}
		what := clean(step.Text)
		if what == "" {
			what = clean(step.Tool)
		}
		head := c.muted().Render(step.Start.Local().Format("15:04:05")) + " " + mark + " "
		room := max(c.w-visibleWidth(head)-visibleWidth(took)-2, 1)
		c.add(head + padRightCells(short(what, room), room) + "  " + c.muted().Render(took))
	}
}

// liveText is what Gemini does now, in one line.
func (p *Panel) liveText() string {
	steps := p.report.State.Steps
	if len(steps) == 0 {
		return tr("nothing")
	}
	last := steps[0].End
	for _, step := range steps {
		if step.End.IsZero() {
			return tr("live_works")
		}
		if step.End.After(last) {
			last = step.End
		}
	}
	return tr("live_thinks", "when", seconds(p.now().Sub(last)))
}

func (p *Panel) lasted(step instance.Step) string {
	end := step.End
	if end.IsZero() {
		end = p.now()
	}
	return seconds(end.Sub(step.Start))
}

func seconds(d time.Duration) string {
	if d < time.Minute {
		return max(d, 0).Truncate(100 * time.Millisecond).String()
	}
	return d.Truncate(time.Second).String()
}
