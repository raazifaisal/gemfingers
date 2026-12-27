//go:build unix

package files

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"gemfingers/internal/pathid"
)

// A command swaps a folder for a link after the path was checked. The hook
// runs at exactly that moment, so the test needs no luck with timing.
func TestSwappedFolderCannotRedirectAWrite(t *testing.T) {
	for name, act := range map[string]func(root, path string, swap func() error) error{
		"new file": func(root, path string, swap func() error) error {
			_, err := WriteFile(root, filepath.Join(filepath.Dir(path), "new.txt"), "x", false, false, swap)
			return err
		},
		"new folder": func(root, path string, swap func() error) error {
			_, err := WriteFile(root, filepath.Join(filepath.Dir(path), "sub", "new.txt"), "x", false, false, swap)
			return err
		},
		"overwrite": func(root, path string, swap func() error) error {
			_, err := WriteFile(root, path, "x", true, false, swap)
			return err
		},
		"append": func(root, path string, swap func() error) error {
			_, err := WriteFile(root, path, "x", false, true, swap)
			return err
		},
		"edit": func(root, path string, swap func() error) error {
			_, err := EditFile(root, path, "inside", "x", false, swap)
			return err
		},
	} {
		for _, link := range []string{"outside", "sibling"} {
			t.Run(name+" to "+link, func(t *testing.T) {
				base := pathid.Canonical(t.TempDir())
				root := filepath.Join(base, "ws")
				victim := map[string]string{"outside": filepath.Join(base, "outside"), "sibling": filepath.Join(root, ".ssh")}[link]
				path := filepath.Join(root, "d", "a.txt")
				for _, dir := range []string{filepath.Dir(path), victim} {
					if err := os.MkdirAll(dir, 0o755); err != nil {
						t.Fatal(err)
					}
				}
				must(t, os.WriteFile(path, []byte("inside\n"), 0o644))
				must(t, os.WriteFile(filepath.Join(victim, "a.txt"), []byte("inside, but a victim\n"), 0o644))
				_ = act(root, path, func() error {
					must(t, os.Rename(filepath.Join(root, "d"), filepath.Join(root, "moved")))
					return os.Symlink(victim, filepath.Join(root, "d"))
				})
				noLitter(t, victim, 1)
				if got, _ := os.ReadFile(filepath.Join(victim, "a.txt")); string(got) != "inside, but a victim\n" {
					t.Fatalf("the victim file is now %q", got)
				}
			})
		}
	}
}

func TestLinkInACheckedPathIsRefused(t *testing.T) {
	base := pathid.Canonical(t.TempDir())
	root := filepath.Join(base, "ws")
	must(t, os.MkdirAll(root, 0o755))
	must(t, os.WriteFile(filepath.Join(base, "secret.txt"), []byte("SECRET"), 0o644))
	must(t, os.Symlink(base, filepath.Join(root, "d")))
	must(t, os.Symlink(filepath.Join(base, "secret.txt"), filepath.Join(root, "f")))
	for _, path := range []string{filepath.Join(root, "d", "secret.txt"), filepath.Join(root, "f")} {
		if text, err := ReadFile(root, path, nil, nil, nil); err == nil || strings.Contains(text, "SECRET") {
			t.Errorf("read %s: %q %v", path, text, err)
		}
		if _, err := WriteFile(root, path, "x", true, false, noHook); err == nil {
			t.Errorf("wrote %s", path)
		}
	}
	if _, err := ReadDir(root, filepath.Join(root, "d")); err == nil {
		t.Error("listed a folder behind a link")
	}
}

func TestNamedPipeDoesNotBlock(t *testing.T) {
	dir := pathid.Canonical(t.TempDir())
	path := filepath.Join(dir, "pipe")
	must(t, syscall.Mkfifo(path, 0o600))
	done := make(chan error, 1)
	go func() { _, err := ReadFile(dir, path, nil, nil, nil); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a pipe was read")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reading a named pipe blocks")
	}
}

func TestHardLinksInsideTheWorkspaceStayLinked(t *testing.T) {
	root := pathid.Canonical(t.TempDir())
	one, two := filepath.Join(root, "one.txt"), filepath.Join(root, "sub", "two.txt")
	must(t, os.MkdirAll(filepath.Dir(two), 0o755))
	must(t, os.WriteFile(one, []byte("a much longer first version\n"), 0o644))
	must(t, os.Link(one, two))
	text, err := EditFile(root, one, "a much longer first version", "short", false, noHook)
	must(t, err)
	if strings.Contains(text, "hard links") {
		t.Errorf("needless note: %s", text)
	}
	_, err = WriteFile(root, two, "more", false, true, noHook)
	must(t, err)
	for _, path := range []string{one, two} {
		if got, _ := os.ReadFile(path); string(got) != "short\nmore" {
			t.Errorf("%s: %q", path, got)
		}
	}
	noLitter(t, root, 2)
}

// A package store often hard-links its files into a project. Such a file must
// not change through the project, because other projects use it too.
func TestHardLinkFromOutsideIsBrokenWithANote(t *testing.T) {
	for _, mode := range []string{"edit", "append"} {
		base := pathid.Canonical(t.TempDir())
		root, store := filepath.Join(base, "ws"), filepath.Join(base, "store.js")
		path := filepath.Join(root, "dep.js")
		must(t, os.MkdirAll(root, 0o755))
		must(t, os.WriteFile(store, []byte("shared\n"), 0o644))
		must(t, os.Link(store, path))
		var text string
		var err error
		if mode == "edit" {
			text, err = EditFile(root, path, "shared", "mine", false, noHook)
		} else {
			text, err = WriteFile(root, path, "mine", false, true, noHook)
		}
		must(t, err)
		if !strings.Contains(text, "hard links") {
			t.Errorf("%s: no note about the link: %s", mode, text)
		}
		if got, _ := os.ReadFile(store); string(got) != "shared\n" {
			t.Errorf("%s changed the file outside the workspace: %q", mode, got)
		}
		if got, _ := os.ReadFile(path); !strings.Contains(string(got), "mine") {
			t.Errorf("%s: %q", mode, got)
		}
	}
}

func TestReadOnlyFileKeepsItsMode(t *testing.T) {
	dir := pathid.Canonical(t.TempDir())
	path := filepath.Join(dir, "ro.sh")
	must(t, os.WriteFile(path, []byte("one"), 0o555))
	_, err := EditFile(dir, path, "one", "two", false, noHook)
	must(t, err)
	info, _ := os.Stat(path)
	if got, _ := os.ReadFile(path); string(got) != "two" || info.Mode().Perm() != 0o555 {
		t.Fatalf("%q %v", got, info.Mode())
	}
	noLitter(t, dir, 1)
}

// A limit on the size of files stands for a full disk. macOS applies it to the
// size of one write, so the new text is larger than the limit.
func TestFailedAppendLeavesNothing(t *testing.T) {
	dir := pathid.Canonical(t.TempDir())
	path := filepath.Join(dir, "log.txt")
	old := strings.Repeat("0123456\n", 100_000)
	must(t, os.WriteFile(path, []byte(old), 0o644))
	var limit syscall.Rlimit
	must(t, syscall.Getrlimit(syscall.RLIMIT_FSIZE, &limit))
	low := limit
	low.Cur = 1 << 20
	must(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &low))
	_, err := WriteFile(dir, path, strings.Repeat("new\n", 300_000), false, true, noHook)
	must(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit))
	if err == nil {
		t.Fatal("the limit had no effect")
	}
	if got, _ := os.ReadFile(path); string(got) != old {
		t.Fatalf("the file has %d bytes after a failed append, it had %d", len(got), len(old))
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
