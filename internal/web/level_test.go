package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/i18n"
	"gemfingers/internal/runtime"
)

func TestTheConsoleShowsAndChangesTheLevel(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	rt := runtime.New(1000, t.TempDir())
	t.Cleanup(func() { rt.KillAll() })
	c := newConsole(t, rt, nil)
	set := func(level, limit string, change func(*http.Request)) (int, string) {
		return c.do(http.MethodPost, "/web/level", url.Values{"level": {level}, "for": {limit}}, change)
	}
	// Without the password, nothing changes.
	if status, _ := set("look", "", nil); status != http.StatusSeeOther || rt.Effective() != runtime.Build {
		t.Fatalf("status %d, level %s", status, rt.Effective())
	}
	c.signIn(password, nil)
	if status, _ := set("look", "", func(r *http.Request) { r.Header.Set("Origin", "http://127.0.0.1:9") }); status != http.StatusForbidden || rt.Effective() != runtime.Build {
		t.Fatalf("a form of another page: status %d, level %s", status, rt.Effective())
	}
	if status, _ := c.do(http.MethodGet, "/web/level?level=look", nil, nil); status != http.StatusMethodNotAllowed || rt.Effective() != runtime.Build {
		t.Fatalf("a link: status %d, level %s", status, rt.Effective())
	}
	page := func() string { _, text := c.do(http.MethodGet, "/web", nil, nil); return text }
	if text := page(); !strings.Contains(text, "Level: Build<") || strings.Index(text, "Level: Build") > strings.Index(text, "<table>") || strings.Count(text, "action='/web/level'") != 6 || strings.Contains(text, "Look stops") {
		t.Errorf("the page in build: %d buttons %.3500s", strings.Count(text, "action='/web/level'"), text)
	}
	if rt.SandboxActive() {
		if _, err := runtime.RunCommand(rt, rt.Session("s"), "sleep 30 # <b>", true, 500, false); err != nil {
			t.Fatal(err)
		}
		if text := page(); !strings.Contains(text, "Look stops 1 running command(s):<br><code>sleep 30 # &lt;b&gt;</code>") {
			t.Errorf("the page does not say what the click stops: %.1500s", text)
		}
	}
	if status, text := set("look", "", nil); status != http.StatusSeeOther || rt.Effective() != runtime.Look || len(rt.RunningTasks()) != 0 {
		t.Fatalf("status %d %s, level %s, %d commands", status, text, rt.Effective(), len(rt.RunningTasks()))
	}
	if status, _ := set("build", "3h", nil); status != http.StatusSeeOther {
		t.Fatal(status)
	}
	if level, until := rt.Level(); level != runtime.Build || time.Until(until) < 179*time.Minute || time.Until(until) > 3*time.Hour {
		t.Errorf("%s until %s", level, until)
	}
	if text := page(); !strings.Contains(text, "(3:00 h left), then Look") {
		t.Errorf("the page does not show the time: %.900s", text)
	}
	for _, bad := range [][2]string{{"build", "4h"}, {"all", ""}, {"", ""}, {"look", "1h"}, {"wide", "8h"}} {
		if status, _ := set(bad[0], bad[1], nil); status != http.StatusBadRequest {
			t.Errorf("%q: status %d", bad, status)
		}
	}
	if level, until := rt.Level(); level != runtime.Build || until.IsZero() {
		t.Errorf("a wrong form changed the level: %s until %s", level, until)
	}
}

// The owner reads the same names as on the buttons, in his language.
func TestTheLevelHasItsName(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	defer i18n.Set("en")
	rt := runtime.New(1000, t.TempDir())
	t.Cleanup(func() { rt.KillAll() })
	if _, err := SetLevel(rt, "build", "3h"); err != nil {
		t.Fatal(err)
	}
	for language, want := range map[string][]string{"en": {"Level: Build, ", "then Look"}, "zh": {"级别: 构建", "查看"}} {
		i18n.Set(language)
		first, _, _ := strings.Cut(LevelText(rt), "\n")
		if !strings.HasPrefix(first, want[0]) || !strings.HasSuffix(first, want[1]) {
			t.Errorf("%s: %q", language, first)
		}
	}
}

// The reason is what the owner must understand before he approves.
func TestTheConsoleShowsTheReasonInHisLanguage(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	defer i18n.Set("en")
	rt := runtime.New(1000, t.TempDir())
	t.Cleanup(func() { rt.KillAll() })
	c := newConsole(t, rt, nil)
	c.signIn(password, nil)
	item := rt.RequestApproval("s", "git push", "git push sends the project to another computer")
	i18n.Set("zh")
	_, text := c.do(http.MethodGet, "/web", nil, nil)
	if strings.Contains(text, "sends the project") || !strings.Contains(text, "git push 会把项目发送到另一台电脑") {
		t.Errorf("the reason is not Chinese: %.3000s", text)
	}
	// The form still names the reason that the server has stored.
	if !strings.Contains(text, "name='read' value='"+sum(item.Reason)+"'") {
		t.Error("the form is for another reason")
	}
}
