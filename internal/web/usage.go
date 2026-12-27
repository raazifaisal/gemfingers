package web

import (
	"html"
	"time"

	"gemfingers/internal/i18n"
	"gemfingers/internal/usage"
)

// usageSection shows which tool takes the time and which one fills the context.
func (g *Gate) usageSection() string {
	text := "<h2>" + html.EscapeString(i18n.T("web.usage", nil)) + "</h2>"
	calls, logging := g.rt.ClientCalls(time.Now().Add(-usage.Time))
	if !logging {
		return text + "<p>" + html.EscapeString(i18n.T("web.usage_off", nil)) + "</p>"
	}
	if len(calls) == 0 {
		return text + "<p>" + html.EscapeString(i18n.T("web.usage_none", nil)) + "</p>"
	}
	table := usage.Count(calls)
	text += "<p>" + html.EscapeString(table.SinceText()) + "</p><p>" + html.EscapeString(table.StepsText()) + "</p><table><tr>"
	for _, key := range []string{"web.tool", "web.calls", "web.failed", "web.total_time", "web.longest", "web.size", "web.share"} {
		text += "<th>" + html.EscapeString(i18n.T(key, nil)) + "</th>"
	}
	text += "</tr>"
	for _, use := range table.Tools {
		text += "<tr>"
		for _, cell := range table.Cells(use) {
			text += "<td>" + html.EscapeString(cell) + "</td>"
		}
		text += "</tr>"
	}
	return text + "</table>"
}
