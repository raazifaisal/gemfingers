package runtime

import (
	"os"
	"path/filepath"
	"testing"
)

// The filter must give the same answers as EnsureAllowed, only faster.
func TestWalkFilterAgreesWithAllowed(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // The same on Windows.
	t.Setenv("USERPROFILE", home)
	t.Setenv("GEMFINGERS_HOME", filepath.Join(home, ".gemfingers"))
	ws := filepath.Join(home, "code", "project")
	write := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	inside, key, other := filepath.Join(ws, "src", "a.txt"), filepath.Join(home, ".ssh", "id_rsa"), filepath.Join(home, "code", "other", "b.txt")
	write(inside)
	write(key)
	write(other)
	for name, target := range map[string]string{"key": key, "keys": filepath.Dir(key), "other": other, "self": inside} {
		if err := os.Symlink(target, filepath.Join(ws, name)); err != nil {
			t.Skip("symlinks are not available")
		}
	}
	rt := New(1000, ws)
	want := map[string]bool{
		inside:                                true,
		filepath.Join(ws, "self"):             true,
		filepath.Join(ws, "new.txt"):          true,
		filepath.Join(ws, "key"):              false,
		filepath.Join(ws, "keys", "id_rsa"):   false,
		filepath.Join(ws, "other"):            false,
		filepath.Join(ws, "..", "other"):      false,
		key:                                   false,
		filepath.Join(home, ".SSH", "ID_RSA"): false,
	}
	filter := rt.WalkFilter()
	for path, ok := range want {
		full, wantErr := rt.EnsureAllowed(path)
		got, err := filter(path)
		if (err == nil) != ok || (wantErr == nil) != ok || got != full {
			t.Errorf("%s: EnsureAllowed %q %v, filter %q %v, want allowed %v", path, full, wantErr, got, err, ok)
		}
	}
}

func TestWalkFilterRefusesBadWorkspace(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // The same on Windows.
	t.Setenv("USERPROFILE", home)
	rt := New(1000, home)
	if _, err := rt.WalkFilter()(filepath.Join(home, "a.txt")); err == nil {
		t.Fatal("the home folder is not a workspace, so nothing in it may be listed")
	}
}
