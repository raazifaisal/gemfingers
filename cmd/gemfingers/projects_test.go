//go:build darwin || linux

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/instance"
	"gemfingers/internal/pathid"
	"gemfingers/internal/runtime"
)

func TestASwitchNeverGivesMore(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	soon, past := time.Now().Add(time.Hour), time.Now().Add(-time.Minute)
	for _, c := range []struct {
		was   *carried
		saved string
		want  runtime.Level
		timed bool
	}{
		{nil, "build", runtime.Build, false},
		{nil, "look", runtime.Look, false},
		{&carried{Level: "look"}, "build", runtime.Look, false},
		{&carried{Level: "build"}, "look", runtime.Look, false},
		{&carried{Level: "build"}, "build", runtime.Build, false},
		{&carried{Level: "build", Until: soon}, "build", runtime.Build, true},
		{&carried{Level: "build", Until: soon}, "look", runtime.Look, false},
		{&carried{Level: "build", Until: past}, "build", runtime.Look, false},
		{&carried{Level: "wide", Until: soon}, "build", runtime.Look, false},
		{&carried{}, "build", runtime.Look, false},
	} {
		cfg := config.Config{Workspace: pathid.Canonical(t.TempDir()), Level: c.saved}
		if c.was != nil {
			c.was.To = cfg.Workspace
		}
		text, _ := json.Marshal(c.was)
		if c.was == nil {
			text = nil
		}
		t.Setenv(carriedEnv, string(text))
		was := takeCarried()
		if os.Getenv(carriedEnv) != "" {
			t.Fatal("other programs see it")
		}
		cfg, err := was.into(cfg)
		if err != nil {
			t.Fatal(err)
		}
		rt := runtime.New(1000, cfg.Workspace)
		startLevel(rt, cfg.Level, was.until(cfg.Level))
		if level, until := rt.Level(); level != c.want || until.IsZero() == c.timed || c.timed && until.After(soon.Add(time.Second)) {
			t.Errorf("%s with %q saved: %s until %s", text, c.saved, level, until)
		}
	}
}

// Between the approval and the new start, a command of the old project can still put a
// link in the place of the new one.
func TestASwitchEndsInTheApprovedFolder(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	dir := pathid.Canonical(t.TempDir())
	old, app, private := filepath.Join(dir, "old"), filepath.Join(dir, "old", "app"), filepath.Join(dir, "private")
	for _, folder := range []string{old, app, private} {
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cfg, _ := config.Defaults()
	cfg.Workspace, cfg.Projects = app, []string{old, app}
	if _, err := config.Write(cfg); err != nil {
		t.Fatal(err)
	}
	was := &carried{To: app, From: old, Level: "build"}
	if got, err := was.into(cfg); err != nil || got.Workspace != app {
		t.Fatalf("a good switch: %q %v", got.Workspace, err)
	}
	if err := os.Remove(app); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(private, app); err != nil {
		t.Skip(err)
	}
	if got, err := was.into(cfg); err != nil || got.Workspace != old {
		t.Errorf("a link: %q %v", got.Workspace, err)
	}
	if saved, err := config.Load(); err != nil || saved.Workspace != old || slices.Contains(saved.Projects, private) {
		t.Errorf("config.json: %q %q %v", saved.Workspace, saved.Projects, err)
	}
	was.From = filepath.Join(app, "x") // The old one is behind the link too.
	if _, err := was.into(cfg); err == nil {
		t.Error("a start without an approved folder")
	}
	var none *carried // A usual start of an older config.json that has a link.
	if got, err := none.into(config.Config{Workspace: app}); err != nil || got.Workspace != app {
		t.Errorf("a usual start: %q %v", got.Workspace, err)
	}
}

func TestProjectsBeforeTheSetup(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	var open, list strings.Builder
	if code := runOpen(nil, &open, &open); code != 1 {
		t.Error(code)
	}
	if code := runProjects(nil, &list, &list); code != 1 || list.String() != open.String() {
		t.Errorf("%d %q, but open says %q", code, list.String(), open.String())
	}
}

// The server starts again in the same process, and a folder that is not good for it
// changes nothing.
func TestOpenSwitchesARunningServer(t *testing.T) {
	f := newFolder(t, aFreePort(t))
	old, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	next := filepath.Join(t.TempDir(), "next")
	if err := os.Mkdir(next, 0o700); err != nil {
		t.Fatal(err)
	}
	if code, out := f.run("open", next); code != 0 || !strings.Contains(out, "does not run") {
		t.Fatalf("without a server: %d\n%s", code, out)
	}
	if code, out := f.run("open", filepath.Base(old.Workspace)); code != 0 { // A name of the list.
		t.Fatalf("by name: %d\n%s", code, out)
	}
	server, gone := f.serve()
	now := func(want string) {
		t.Helper()
		if s, err := instance.AskState(answerTime); err != nil || s.Workspace != pathid.Canonical(want) || s.Level != "look" {
			t.Errorf("the server has %q, level %s, %v", s.Workspace, s.Level, err)
		}
	}
	if code, out := f.run("level", "look"); code != 0 {
		t.Fatal(out)
	}
	if code, out := f.run("open", filepath.Join(next, "gone")); code != 1 || !strings.Contains(out, "no folder") {
		t.Errorf("a folder that is not there: %d\n%s", code, out)
	}
	now(old.Workspace)
	if code, out := f.run("open", next); code != 0 || !strings.Contains(out, "Gemini stays connected") {
		t.Fatalf("%d\n%s", code, out)
	}
	now(next)
	if live := instance.Find(nil); live == nil || live.PID != server.Pid {
		t.Errorf("another process: %+v", live)
	}
	if code, out := f.run("projects"); code != 0 || !strings.Contains(out, "* next  ") || strings.Count(out, "\n") != 2 {
		t.Errorf("the list: %d\n%s", code, out)
	}
	if code, out := f.run("projects", "remove", "next"); code != 1 {
		t.Errorf("the present project was removed: %s", out)
	}
	if code, out := f.run("projects", "remove", old.Workspace); code != 0 {
		t.Errorf("%d %s", code, out)
	}
	if s, err := instance.AskState(answerTime); err != nil || len(s.Served) != 1 { // Gemini cannot choose it any more.
		t.Errorf("after the removal: %q, %v", s.Served, err)
	}
	if code, out := f.run("stop"); code != 0 || !ended(gone, 5*time.Second) {
		t.Errorf("stop: %d %s", code, out)
	}
}
