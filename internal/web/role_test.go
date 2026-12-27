package web

import (
	"html"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"gemfingers/internal/runtime"
)

func TestTheOwnerReadsCorrectsAndAcceptsARole(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	rt := runtime.New(1000, t.TempDir())
	rt.SetAddresses("http://127.0.0.1:22503/web", "")
	c := newConsole(t, rt, nil)
	page := func() string { _, text := c.do(http.MethodGet, "/web", nil, nil); return text }
	draft := func(text string) string {
		t.Helper()
		if _, err := rt.DraftRole("s", text); err != nil {
			t.Fatal(err)
		}
		return rt.PendingApprovals()[0].ID
	}
	accept := func(id, text string, change func(*http.Request)) (int, string) {
		return c.do(http.MethodPost, "/web/role", url.Values{"approval_id": {id}, "text": {text}}, change)
	}
	wide := "name: docs\nuse when: a <b>text</b> changes\nlevel: wide\nrules:\n- </textarea><script>x</script>\n"
	id := draft(wide)
	if status, _ := accept(id, wide, nil); status != http.StatusSeeOther || len(rt.Roles()) != 0 {
		t.Fatalf("without the password: %d %v", status, rt.Roles())
	}
	c.signIn(password, nil)
	if status, _ := accept(id, wide, func(r *http.Request) { r.Header.Set("Origin", "http://127.0.0.1:9") }); status != http.StatusForbidden || len(rt.Roles()) != 0 {
		t.Fatalf("a form of another page: %d", status)
	}
	text := page()
	_, field, _ := strings.Cut(text, "<textarea")
	_, field, _ = strings.Cut(field, ">")
	field, _, _ = strings.Cut(field, "</textarea>")
	if html.UnescapeString(field) != wide || strings.Contains(text, "<script>") || strings.Contains(text, "action='/web/approve'") {
		t.Fatalf("the field has %q", field)
	}
	if !strings.Contains(text, "enforce: level: wide; tools: all; files change only in: the whole project; do not change: nothing named") {
		t.Error("the owner does not see what the server reads from the text")
	}
	// The whole text is in view without scrolling, also below a very long line.
	if rows := fieldRows("a\n" + strings.Repeat("b", 3000) + "\n" + strings.Repeat("\u4e2d", 100) + "\n- rule\n"); rows < 2+50+3 {
		t.Errorf("a long line pushes the rules out of the field: %d rows", rows)
	}
	if !strings.Contains(text, "<textarea name='text' rows='"+strconv.Itoa(fieldRows(wide))+"'") {
		t.Error("the field has another height")
	}
	// A browser sends the lines of a text field with \r\n.
	if status, answer := accept(id, "name: docs\r\nuse when: x\r\nlevel: wide\r\nlevel: look\r\n", nil); status != http.StatusBadRequest || !strings.Contains(answer, "two lines") {
		t.Fatalf("%d %s", status, answer)
	}
	if status, answer := accept(id, "name: docs\r\nuse when: x\r\nlevel: look\r\n", nil); status != http.StatusSeeOther {
		t.Fatalf("%d %s", status, answer)
	}
	if r, err := rt.Role("docs"); err != nil || r.Text != "name: docs\nuse when: x\nlevel: look\n" {
		t.Fatalf("%+v %v", r, err)
	}
	if text := page(); !strings.Contains(text, "Accepted roles: docs") || strings.Contains(text, "<textarea") {
		t.Errorf("%.3000s", text)
	}

	// A new text: the page shows the old one too, and the active role stays as it is.
	if _, err := rt.UseRole("s", "docs"); err != nil {
		t.Fatal(err)
	}
	id = draft(wide)
	if text := page(); !strings.Contains(text, "Active role: docs") || !strings.Contains(text, "replaces the text that you have accepted") || !strings.Contains(text, "<pre>name: docs\nuse when: x\nlevel: look\n</pre>") {
		t.Errorf("%.3000s", text)
	}
	if status, _ := accept(id, wide, nil); status != http.StatusSeeOther || rt.Effective() != runtime.Look {
		t.Fatalf("%d %s", status, rt.Effective())
	}
	if text := page(); !strings.Contains(text, "newer text") {
		t.Errorf("%.3000s", text)
	}
	if status, answer := accept(id, wide, nil); status != http.StatusBadRequest || !strings.Contains(answer, "not there any more") {
		t.Errorf("the same draft twice: %d %s", status, answer)
	}

	// More access is a question with a button, and the page shows all of it.
	if _, err := rt.LeaveRole("s"); err == nil {
		t.Fatal("the role ended without a click")
	}
	waits := rt.PendingApprovals()[0]
	if text := page(); !strings.Contains(text, html.EscapeString(waits.Text)) || !strings.Contains(text, "action='/web/approve'") {
		t.Errorf("%.3000s", text)
	}
	c.do(http.MethodPost, "/web/approve", url.Values{"approval_id": {waits.ID}}, nil)
	if _, err := rt.LeaveRole("s"); err != nil {
		t.Error(err)
	}
	id = draft(strings.Replace(wide, "docs", "other", 1))
	c.do(http.MethodPost, "/web/deny", url.Values{"approval_id": {id}}, nil)
	if len(rt.PendingApprovals()) != 0 || len(rt.Roles()) != 1 {
		t.Error("the draft was not deleted")
	}
}
