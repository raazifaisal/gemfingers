package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func mustParse(t *testing.T, text string) Config {
	t.Helper()
	cfg, err := Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestTheProjectsStayOnTheList(t *testing.T) {
	old := mustParse(t, `{"connect":"local","workspace":"/code/a"}`) // From before there was a list.
	if !slices.Equal(old.Projects, []string{"/code/a"}) {
		t.Fatalf("an old file: %q", old.Projects)
	}
	next, err := ApplyUpdates(old, map[string]any{"workspace": "/code/b"})
	if err != nil || next.Workspace != "/code/b" || !slices.Equal(next.Projects, []string{"/code/a", "/code/b"}) {
		t.Fatalf("after a change: %q %v", next.Projects, err)
	}
	if next, err = ApplyUpdates(next, map[string]any{"projects": ListEdit{Was: []string{"/code/a"}, Now: []string{}}}); err != nil || !slices.Equal(next.Projects, []string{"/code/b"}) {
		t.Errorf("after a removal: %q %v", next.Projects, err)
	}
	// The setup form and init know only one folder.
	fresh := mustParse(t, `{"connect":"local","workspace":"/code/c"}`)
	fresh.Keep(old)
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	if _, err := Write(fresh); err != nil {
		t.Fatal(err)
	}
	saved, err := Load()
	if err != nil || !slices.Equal(saved.Projects, []string{"/code/a", "/code/c"}) {
		t.Errorf("after the setup form: %q %v", saved.Projects, err)
	}
	// One bad entry must not stop the server.
	if odd := mustParse(t, `{"workspace":"/code/a","projects":["", "relative", "/code/a/", "/code/z"]}`); !slices.Equal(odd.Projects, []string{"/code/a", "/code/z"}) {
		t.Errorf("with bad entries: %q", odd.Projects)
	}
}

func TestProjectNames(t *testing.T) {
	folders := []string{"/code/shop", "/work/App", "/home/x/app", "/y/x/app", "/code/site"}
	want := []string{"shop", "work/App", "home/x/app", "y/x/app", "site"}
	if got := ProjectNames(folders); !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	for name, folder := range map[string]string{"shop": "/code/shop", "SHOP": "/code/shop", " work/App ": "/work/App"} {
		if got, ok := ProjectNamed(folders, name); !ok || got != folder {
			t.Errorf("%q is %q %v", name, got, ok)
		}
	}
	for _, name := range []string{"", "app", "/code/shop", "../shop"} {
		if got, ok := ProjectNamed(folders, name); ok {
			t.Errorf("%q is %q", name, got)
		}
	}
}

func TestAKnownProjectThroughALink(t *testing.T) {
	dir := t.TempDir()
	real, link := filepath.Join(dir, "real"), filepath.Join(dir, "link")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	if entry, ok := KnownProject([]string{"/code/a", real}, link); !ok || entry != real {
		t.Errorf("%q %v", entry, ok)
	}
	if entry, ok := KnownProject([]string{"/code/a"}, link); ok {
		t.Errorf("%q", entry)
	}
}
