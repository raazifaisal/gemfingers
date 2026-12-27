//go:build darwin || linux

package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/instance"
	"gemfingers/internal/pathid"
)

// anApp is the app without its window, for a data folder of its own.
func anApp(t *testing.T) (*owner, folder) {
	t.Helper()
	f := newFolder(t, aFreePort(t))
	t.Setenv(asProgram, "1") // The app starts itself.
	t.Setenv("GEMFINGERS_NO_LOGIN_PATH", "1")
	o := &owner{args: serveArgs("")}
	t.Cleanup(func() { o.close(&strings.Builder{}) })
	return o, f
}

func TestTheServerEndsWithTheApp(t *testing.T) {
	o, f := anApp(t)
	dir := pathid.Canonical(t.TempDir())
	one, two := filepath.Join(dir, "one"), filepath.Join(dir, "two")
	for _, folder := range []string{one, two} {
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if r := o.Look(); r.Own || instance.Find(nil) != nil {
		t.Fatal("the app has a server before the owner starts one")
	}
	if text, err := o.Start(one); err != nil || !strings.Contains(text, one) {
		t.Fatalf("the start: %q %v", text, err)
	}
	if r := o.Look(); !r.Own || r.State.Workspace != one || !slices.Equal(r.State.Served, []string{one}) {
		t.Fatalf("own %v, project %q, served %q", r.Own, r.State.Workspace, r.State.Served)
	}
	if _, err := o.Start(""); err == nil {
		t.Error("a second server")
	}
	if _, err := o.Serve(two); err != nil {
		t.Fatal(err)
	}
	if s, err := instance.AskState(answerTime); err != nil || s.Workspace != one || !slices.Equal(s.Served, []string{one, two}) {
		t.Fatalf("with a second folder: %q %q %v", s.Workspace, s.Served, err)
	}
	// A switch starts the program again in the same process. The folders stay, and so
	// does the pipe to the app.
	server := o.server
	if code, out := f.run("open", two); code != 0 {
		t.Fatalf("the switch: %s", out)
	}
	if s, err := instance.AskState(answerTime); err != nil || s.Workspace != two || !slices.Equal(s.Served, []string{one, two}) {
		t.Fatalf("after the switch: %q %q %v", s.Workspace, s.Served, err)
	}
	if server.ended() {
		t.Fatal("the switch made another process")
	}
	_ = server.leash.Close() // As the system does when the app is killed.
	if !ended(server.gone, 15*time.Second) {
		t.Fatal("the server runs on without its app")
	}
	if instance.Find(nil) != nil || server.err != nil {
		t.Errorf("it did not end cleanly: %v", server.err)
	}
	if r := o.Look(); r.Own || r.Ended != "" {
		t.Errorf("own %v, %q", r.Own, r.Ended)
	}
}

func TestAStartThatFailsSaysWhy(t *testing.T) {
	o, _ := anApp(t)
	o.args = append(o.args, "--listen-host", "no address")
	if text, err := o.Start(""); err == nil || strings.Contains(err.Error(), "Usage") || len(err.Error()) < 20 {
		t.Errorf("%q %v", text, err)
	}
	if r := o.Look(); r.Own || r.Ended != "" {
		t.Errorf("own %v, %q", r.Own, r.Ended)
	}
	if home, err := os.UserHomeDir(); err == nil {
		before, _ := config.Load()
		if _, err := o.Start(home); err == nil {
			t.Error("the home folder")
		}
		if after, _ := config.Load(); after.Workspace != before.Workspace {
			t.Errorf("the project is %q", after.Workspace)
		}
	}
}

func TestTheTailOfAText(t *testing.T) {
	var said tail
	for range 3 * mostSaid / 3 {
		_, _ = said.Write([]byte("ä1"))
	}
	if text := said.String(); len(text) > mostSaid || !strings.HasSuffix(text, "ä1") || strings.ContainsRune(text, '\uFFFD') {
		t.Errorf("%d bytes", len(text))
	}
}

func TestTheAppKeepsTheOtherFlags(t *testing.T) {
	for given, want := range map[string]string{
		"--workspace /a --port 7700": "--port 7700",
		"--port 7700 -workspace=/a":  "--port 7700",
		"--port 7700 --yolo":         "--port 7700 --yolo",
	} {
		if got := strings.Join(withoutFlag(strings.Fields(given), "workspace"), " "); got != want {
			t.Errorf("%s: %q", given, got)
		}
	}
}
