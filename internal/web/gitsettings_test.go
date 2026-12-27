package web

import (
	"net/http"
	"os/exec"
	"strings"
	"testing"

	"gemfingers/internal/runtime"
	"gemfingers/internal/watchlist"
)

// This page can be open to the internet, and a value can be an address with a token.
func TestRemovedGitSettingsAreShownWithoutTheirValue(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	ws := t.TempDir()
	git := func(args ...string) {
		if out, err := exec.Command("git", append([]string{"-C", ws}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	git("init", "-q")
	w := watchlist.For(ws)
	w.Start(func() bool { return false }, func() {}, true)
	c := newConsole(t, runtime.New(1000, ws), nil)
	c.signIn(password, nil)
	if _, page := c.do(http.MethodGet, "/web", nil, nil); strings.Contains(page, "git-settings") {
		t.Fatalf("nothing was removed yet:\n%s", page)
	}
	git("config", "url.https://TOKEN@example.com/.insteadOf", "https://SECRET.example/")
	git("config", "core.hooksPath", "SECRET")
	w.Before(false)
	_, page := c.do(http.MethodGet, "/web", nil, nil)
	for _, want := range []string{"<code>.git/config core.hookspath</code>", "<code>.git/config url.*.insteadof</code>", "<code>gemfingers git-settings &#39;" + ws + "&#39;</code>"} {
		if !strings.Contains(page, want) {
			t.Errorf("%q is not in\n%s", want, page)
		}
	}
	if strings.Contains(page, "TOKEN") || strings.Contains(page, "SECRET") {
		t.Errorf("a value is on the page:\n%s", page)
	}
}
