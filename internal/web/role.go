package web

import (
	"html"
	"strconv"
	"strings"

	"gemfingers/internal/i18n"
	"gemfingers/internal/trust"
)

// roleSection shows the active role, the accepted ones, and the drafts. The owner
// accepts the text that is in the text field at that moment.
func (g *Gate) roleSection() string {
	var out strings.Builder
	line := func(key string, params map[string]any) {
		out.WriteString("<p>" + html.EscapeString(i18n.T(key, params)) + "</p>")
	}
	shown := func(text string) string { return html.EscapeString(trust.Visible([]byte(text))) }
	var names []string
	for _, role := range g.rt.Roles() {
		names = append(names, role.Name)
	}
	if role, ok := g.rt.ActiveRole(); ok {
		line("web.role_active", map[string]any{"name": role.Name, "limits": role.RoleLimits.String()})
		if stored, err := g.rt.Role(role.Name); err == nil && stored.Text != role.Text {
			line("web.role_newer", nil)
		}
	}
	if len(names) > 0 {
		line("web.role_accepted", map[string]any{"names": strings.Join(names, ", ")})
	}
	for _, item := range g.rt.PendingApprovals() {
		if !item.IsDraft() {
			continue
		}
		id := "<input type='hidden' name='approval_id' value='" + html.EscapeString(item.ID) + "'>"
		out.WriteString("<div style='margin:8px 0;padding:8px;border:1px solid #d99;background:#fff8f8'><strong>" + html.EscapeString(item.ID) + "</strong> — " + shown(i18n.Reason(item.Reason)))
		name, _, _ := strings.Cut(strings.TrimPrefix(item.Text, "name: "), "\n")
		if old, err := g.rt.Role(name); err == nil {
			out.WriteString("<details><summary>" + html.EscapeString(i18n.T("web.role_old", nil)) + "</summary><pre>" + shown(old.Text) + "</pre></details>")
		}
		out.WriteString("<p>" + html.EscapeString(i18n.T("web.role_hint", nil)) + "</p><form method='post' action='/web/role'>" + id +
			"<textarea name='text' rows='" + strconv.Itoa(fieldRows(item.Text)) + "' style='width:100%;box-sizing:border-box;font:13px monospace'>" + shown(item.Text) + "</textarea><button>" +
			html.EscapeString(i18n.T("web.role_accept", nil)) + "</button></form><form method='post' action='/web/deny'>" + id + "<button>" +
			html.EscapeString(i18n.T("web.role_delete", nil)) + "</button></form></div>")
	}
	if out.Len() == 0 {
		return ""
	}
	return "<h2>" + html.EscapeString(i18n.T("web.roles", nil)) + "</h2>" + out.String()
}

// fieldRows is the height of the text field. All of the text must be in view: a
// long line that wraps must not push the lines after it out of sight.
func fieldRows(text string) int {
	rows := 4
	for line := range strings.Lines(text) {
		width := 0
		for _, c := range line {
			if width++; c >= 0x1100 { // Chinese and other wide letters.
				width++
			}
		}
		rows += 1 + width/50 // Also in a narrow window.
	}
	return rows
}
