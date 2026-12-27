package settings

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"gemfingers/internal/config"
	"gemfingers/internal/pathid"
)

func TestOpenAndRemoveAProject(t *testing.T) {
	dir := pathid.Canonical(t.TempDir())
	t.Setenv("GEMFINGERS_HOME", filepath.Join(dir, "gh"))
	t.Setenv("HOME", filepath.Join(dir, "home"))
	t.Setenv("USERPROFILE", filepath.Join(dir, "home")) // The same on Windows.
	a, b, link := filepath.Join(dir, "home", "a"), filepath.Join(dir, "home", "b"), filepath.Join(dir, "home", "link")
	for _, folder := range []string{a, b} {
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(b, link); err != nil {
		t.Skip(err)
	}
	cfg, _ := config.Defaults()
	cfg.Workspace = a
	if _, err := config.Write(cfg); err != nil {
		t.Fatal(err)
	}
	now := func(workspace string, projects ...string) {
		t.Helper()
		if cfg, err := config.Load(); err != nil || cfg.Workspace != workspace || !slices.Equal(cfg.Projects, projects) {
			t.Fatalf("%q %q %v", cfg.Workspace, cfg.Projects, err)
		}
	}
	for _, folder := range []string{"", filepath.Join(dir, "home"), dir, filepath.Join(dir, "gh"), filepath.Join(a, "gone"), "a"} {
		if _, err := OpenProject(folder); err == nil {
			t.Errorf("%q became the project", folder)
		}
	}
	now(a, a)
	if _, err := OpenProject(b); err != nil {
		t.Fatal(err)
	}
	now(b, a, b)
	if real, err := OpenProject(link); err != nil || real != b { // The same folder, so no second entry.
		t.Fatal(real, err)
	}
	now(b, a, b)
	// An older config.json can have the link. The server starts with it, but only the
	// owner can choose it again.
	cfg.Workspace, cfg.Projects = link, []string{a, link}
	if _, err := config.Write(cfg); err != nil {
		t.Fatal(err)
	}
	if err := ReopenProject(a); err != nil {
		t.Fatal(err)
	}
	now(a, a, link)
	if err := ReopenProject(link); err == nil {
		t.Error("a link was opened without the owner")
	}
	now(a, a, link)
	if _, err := OpenProject(link); err != nil {
		t.Fatal(err)
	}
	now(b, a, b)
	for _, folder := range []string{b, link, filepath.Join(dir, "home", "c")} {
		if err := RemoveProject(folder); err == nil {
			t.Errorf("%q was taken off the list", folder)
		}
	}
	if err := os.Remove(a); err != nil { // One that is gone can still leave the list.
		t.Fatal(err)
	}
	if err := RemoveProject(a); err != nil {
		t.Fatal(err)
	}
	now(b, b)
}
