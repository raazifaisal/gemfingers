package files

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gemfingers/internal/pathid"
)

func TestNoChangeWritesNothingAndAsksForNoCheckpoint(t *testing.T) {
	dir := pathid.Canonical(t.TempDir())
	path := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(path, []byte("same\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(path)
	hook := func() error { t.Error("the hook ran for a call that changes nothing"); return nil }
	calls := map[string]func() (string, error){
		"overwrite with the same content": func() (string, error) { return WriteFile(dir, path, "same\n", true, false, hook) },
		"append nothing":                  func() (string, error) { return WriteFile(dir, path, "", false, true, hook) },
		"replace with itself":             func() (string, error) { return EditFile(dir, path, "same", "same", false, hook) },
	}
	for name, call := range calls {
		if text, err := call(); err != nil || !strings.HasPrefix(text, "No change") {
			t.Errorf("%s: %q %v", name, text, err)
		}
	}
	if _, err := EditFile(dir, path, "absent", "x", false, hook); err == nil {
		t.Error("a missing Target must fail")
	}
	if _, err := WriteFile(dir, path, "x", false, false, hook); err == nil {
		t.Error("an existing file must be refused")
	}
	after, _ := os.Stat(path)
	if !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
		t.Error("the file was written")
	}
}

func TestHookErrorStopsTheChange(t *testing.T) {
	dir := pathid.Canonical(t.TempDir())
	path := filepath.Join(dir, "new", "a.txt")
	_, err := WriteFile(dir, path, "x", false, false, func() error { return errors.New("no checkpoint") })
	if err == nil || err.Error() != "no checkpoint" {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Lstat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatal("a folder was created before the hook")
	}
}

func TestChangeDuringTheHookIsNotLost(t *testing.T) {
	dir := pathid.Canonical(t.TempDir())
	old, fresh := filepath.Join(dir, "old.txt"), filepath.Join(dir, "fresh.txt")
	if err := os.WriteFile(old, []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	owner := func(path string) func() error {
		return func() error { return os.WriteFile(path, []byte("saved by the owner\n"), 0o644) }
	}
	if _, err := EditFile(dir, old, "one", "two", false, owner(old)); err == nil {
		t.Error("the edit replaced a newer file")
	}
	if _, err := WriteFile(dir, fresh, "mine", false, false, owner(fresh)); err == nil {
		t.Error("a new file replaced one that appeared meanwhile")
	}
	for _, path := range []string{old, fresh} {
		if got, _ := os.ReadFile(path); string(got) != "saved by the owner\n" {
			t.Errorf("%s: %q", path, got)
		}
	}
	noLitter(t, dir, 2)
}

func noLitter(t *testing.T, dir string, want int) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != want {
		t.Errorf("folder has %v, want %d entries (%v)", entries, want, err)
	}
}
