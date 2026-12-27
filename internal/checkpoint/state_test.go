package checkpoint

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func look(t *testing.T, s *Store) Files {
	t.Helper()
	now, err := s.Now()
	if err != nil {
		t.Fatal(err)
	}
	return now
}

// What the checkpoint holds and what a look finds must be the same thing, or a
// file that nobody touched would count as changed for ever.
func TestNothingChangedRightAfterASave(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "a.go", "package a")
	put(t, ws, "run.sh", "#!/bin/sh")
	put(t, ws, "ignored.log", "x")
	put(t, ws, "closed.txt", "x")
	put(t, ws, "listed.txt", "x")
	put(t, ws, ".gitignore", "*.log\n")
	put(t, ws, "node_modules/x/index.js", "x")
	for _, err := range []error{
		os.Chmod(filepath.Join(ws, "run.sh"), 0o755),
		os.Chmod(filepath.Join(ws, "closed.txt"), 0),
		os.Symlink("a.go", filepath.Join(ws, "link")),
		os.Symlink("nowhere", filepath.Join(ws, "broken")),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if runtime.GOOS == "darwin" { // The mode says that it can be read, and the access list says no.
		if out, err := exec.Command("/bin/chmod", "+a", "everyone deny read", filepath.Join(ws, "listed.txt")).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	save(t, s, "one")
	state, now := s.State(), look(t, s)
	if diff := now.Changed(state); len(diff) != 0 {
		t.Errorf("changed: %q", diff)
	}
	if diff := now.Touched(state); len(diff) != 0 {
		t.Errorf("touched: %q", diff)
	}
	if !state.Known() || !now.Has("a.go") || now.Has("ignored.log") || now.Has("node_modules/x/index.js") || now.Has("closed.txt") {
		t.Error("the look sees other files than the checkpoint")
	}
	if state.Stamp("a.go") == "" || state.Stamp("a.go") != now.Stamp("a.go") || state.Stamp("missing") != "" {
		t.Errorf("stamps %q and %q", state.Stamp("a.go"), now.Stamp("a.go"))
	}
}

func TestChangedComparesContent(t *testing.T) {
	s, ws := newStore(t)
	for _, name := range []string{"same.go", "again.go", "edited.go", "gone.go", "mode.sh", "back.go"} {
		put(t, ws, name, "old")
	}
	save(t, s, "one")
	before := s.State()
	put(t, ws, "again.go", "old") // New times, same content.
	put(t, ws, "edited.go", "new")
	put(t, ws, "new.go", "new")
	put(t, ws, "back.go", "other")
	if err := os.Remove(filepath.Join(ws, "gone.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(ws, "mode.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	want := []string{"back.go", "edited.go", "gone.go", "mode.sh", "new.go"}
	first := look(t, s)
	if got := first.Touched(before); !slices.Equal(got, []string{"again.go", "back.go", "edited.go", "gone.go", "mode.sh"}) {
		t.Errorf("touched: %q", got)
	}
	if got := first.Changed(before); !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
	put(t, ws, "back.go", "old")
	want = []string{"edited.go", "gone.go", "mode.sh", "new.go"}
	if got := look(t, s).Changed(before); !slices.Equal(got, want) {
		t.Errorf("content that was put back counts: %q, want %q", got, want)
	}
	if got := first.Changed(before); len(got) != 5 {
		t.Errorf("an older look changed: %q", got)
	}
	save(t, s, "two")
	if got := s.State().Changed(before); !slices.Equal(got, want) {
		t.Errorf("after the next checkpoint: %q, want %q", got, want)
	}
	if before.Has("new.go") {
		t.Error("an older state changed")
	}
}

// An ignored secret file is in the checkpoint only so that it can come back. For
// the tests of the project it is not there, until the project stops to ignore it.
func TestIgnoredSecretFilesAreNoChange(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, ".gitignore", ".env*\n")
	put(t, ws, ".env", "A=1")
	put(t, ws, "a.go", "package a")
	put(t, ws, "secrets.yaml", "a: 1")
	save(t, s, "one")
	before := s.State()
	if s.Holds(filepath.Join(ws, ".env")) != 1 {
		t.Fatal("the checkpoint does not hold .env, so this shows nothing")
	}
	put(t, ws, ".env", "A=2")
	put(t, ws, ".env.local", "B=1")
	for name, now := range map[string]Files{"a look": look(t, s), "the next checkpoint": func() Files { save(t, s, "two"); return s.State() }()} {
		if diff := now.Changed(before); len(diff) != 0 {
			t.Errorf("%s: %q", name, diff)
		}
		if now.Has(".env") || now.Stamp(".env") != "" || slices.Contains(slices.Collect(now.Names()), ".env") {
			t.Errorf("%s: the project has .env", name)
		}
	}
	if err := os.Remove(filepath.Join(ws, ".env")); err != nil {
		t.Fatal(err)
	}
	if diff := look(t, s).Changed(before); len(diff) != 0 {
		t.Errorf("a deleted .env: %q", diff)
	}
	put(t, ws, "secrets.yaml", "a: 2")
	put(t, ws, ".gitignore", "")
	if diff := look(t, s).Changed(before); !slices.Equal(diff, []string{".env.local", ".gitignore", "secrets.yaml"}) {
		t.Errorf("not ignored any more: %q", diff)
	}
}

func TestALookWritesNothing(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "a.go", "one")
	save(t, s, "one")
	put(t, ws, "a.go", "two")
	put(t, ws, "b.go", "two")
	stored, project := files(t, s.dir), files(t, ws)
	for range 3 {
		look(t, s)
	}
	if files(t, s.dir) != stored || files(t, ws) != project {
		t.Error("a look wrote something")
	}
}

func TestWithoutCheckpointsNothingIsKnown(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "a.go", "one")
	s.SetOff(true)
	if _, err := s.Now(); err != ErrOff || s.State().Known() {
		t.Error("it knows something")
	}
	if entries, _ := os.ReadDir(filepath.Dir(s.dir)); len(entries) != 0 {
		t.Error("a look made a store")
	}
}

func BenchmarkNow(b *testing.B) {
	b.Setenv("GEMFINGERS_HOME", b.TempDir())
	ws := b.TempDir()
	for i := range 4000 {
		dir := filepath.Join(ws, fmt.Sprint("pkg", i%40))
		_ = os.MkdirAll(dir, 0o755)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprint("f", i, ".go")), []byte("package p"), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	s := Open(ws)
	if err := s.Save("one"); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for range b.N {
		if _, err := s.Now(); err != nil {
			b.Fatal(err)
		}
	}
}
