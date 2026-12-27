package web

import (
	"html"
	"net/http"
	"strings"

	"gemfingers/internal/i18n"
	"gemfingers/internal/instance"
	"gemfingers/internal/runtime"
)

// SetLevel does what the owner chose on the console or in a terminal. stopped is
// the number of commands that this ended.
func SetLevel(rt *runtime.Runtime, name, limit string) (stopped int, err error) {
	level, err := runtime.ParseLevel(name)
	if err != nil {
		return 0, err
	}
	d, err := runtime.ParseLevelTime(limit)
	if err != nil {
		return 0, err
	}
	stopped = len(rt.StoppedBy(level))
	if err := rt.SetLevel(level, d); err != nil {
		return 0, err
	}
	return stopped, nil
}

// LevelText names the level, its end, and what it means.
func LevelText(rt *runtime.Runtime) string {
	level, until := rt.Level()
	name := func(l runtime.Level) string { return i18n.T("phone.level_"+l.String(), nil) }
	text := i18n.T("level.now", map[string]any{"level": name(level)})
	if end := instance.LevelEnd(until, name(rt.AfterLevel())); end != "" {
		text += ", " + end
	}
	return text + "\n" + i18n.T("level."+level.String(), nil)
}

func (g *Gate) setLevel(r *http.Request) error {
	_, err := SetLevel(g.rt, r.FormValue("level"), r.FormValue("for"))
	return err
}

// levelSection is the first thing on the console: the level, its end, and the
// buttons. It says before the click which commands a step down stops.
func (g *Gate) levelSection() string {
	first, about, _ := strings.Cut(LevelText(g.rt), "\n")
	text := "<div style='margin:8px 0;padding:8px;border:1px solid #9bd;background:#f6faff'><strong>" + html.EscapeString(first) + "</strong><br>" + html.EscapeString(about)
	button := func(level runtime.Level, limit, label string) string {
		return "<form method='post' action='/web/level' style='display:inline;margin-right:8px'><input type='hidden' name='level' value='" + level.String() +
			"'><input type='hidden' name='for' value='" + limit + "'><button>" + html.EscapeString(label) + "</button></form>"
	}
	text += "<div style='margin:8px 0 0'>" + button(runtime.Look, "", i18n.T("web.level_button_look", nil)) +
		button(runtime.Build, "", i18n.T("web.level_button_build", nil))
	for _, hours := range []string{"1", "3", "8"} {
		text += button(runtime.Build, hours+"h", i18n.T("web.level_button_hours", map[string]any{"n": hours}))
	}
	text += button(runtime.Wide, "", i18n.T("web.level_button_wide", nil)) + "</div>"
	if stops := g.rt.StoppedBy(runtime.Look); len(stops) > 0 {
		text += "<p style='margin:8px 0 0'>" + html.EscapeString(i18n.T("web.level_stops", map[string]any{"n": len(stops)}))
		for _, task := range stops {
			text += "<br><code>" + html.EscapeString(shortID(strings.Join(strings.Fields(task.Command), " "), 120)) + "</code>"
		}
		text += "</p>"
	}
	return text + "</div>"
}
