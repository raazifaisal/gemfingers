package web

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gemfingers/internal/runtime"
	"gemfingers/internal/tools"
)

// The whole way of a command that needs the owner: refused, one click, one run.
func TestAClickOnTheConsoleIsForOneRunOfOneCommand(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	rt := runtime.New(20_000, t.TempDir())
	t.Cleanup(func() { rt.KillAll() })
	if !rt.SandboxActive() {
		t.Skip("no sandbox")
	}
	tools.Protect(rt)
	rt.SetWebApproval(true, "http://127.0.0.1:22512/web")
	if err := os.WriteFile(filepath.Join(rt.Root(), ".gitignore"), []byte("build/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	build := func() {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(rt.Root(), "build/x"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rt.Root(), "build/x/a.js"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runs := func(command string) bool {
		t.Helper()
		text, err := tools.Dispatch(rt, "s1", "run_command", map[string]any{"CommandLine": command, "WaitMsBeforeAsync": 10000})
		if err != nil && !strings.Contains(err.Error(), "on the audit page (http://127.0.0.1:22512/web)") {
			t.Fatal(err)
		}
		return err == nil && strings.Contains(text, "code 0")
	}
	c := newConsole(t, rt, nil)
	c.signIn(password, nil)
	build()
	if runs("rm -rf build") {
		t.Fatal("no question about an ignored folder")
	}
	item := rt.PendingApprovals()[0]
	if _, page := c.do(http.MethodGet, "/web", nil, nil); !strings.Contains(page, "<pre style='margin:6px 0'>rm -rf build</pre>") || !strings.Contains(page, item.ID) {
		t.Fatalf("the command is not on the page:\n%s", page)
	}
	if status, page := c.do(http.MethodPost, "/web/approve", url.Values{"approval_id": {item.ID}}, nil); status != http.StatusSeeOther {
		t.Fatalf("%d %s", status, page)
	}
	if runs("rm -rf build/x") {
		t.Fatal("another command ran with this click")
	}
	if !runs("rm -rf build") {
		t.Fatal("the click did not count")
	}
	build()
	if runs("rm -rf build") {
		t.Fatal("one click, two runs")
	}
}
