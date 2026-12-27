//go:build unix

package search

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"gemfingers/internal/pathid"
)

func TestCodeOutlineRejectsFIFO(t *testing.T) {
	dir := pathid.Canonical(t.TempDir())
	fifo := filepath.Join(dir, "pipe.go")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo unsupported: %v", err)
	}
	if _, err := CodeOutline(dir, fifo, OutlineOptions{}, anyPath); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("expected non-regular file error for FIFO, got %v", err)
	}
}

func TestSearchNamesWhatItCannotRead(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read everything")
	}
	root := pathid.Canonical(t.TempDir())
	closed, secret := filepath.Join(root, "closed"), filepath.Join(root, "secret.txt")
	if err := os.Mkdir(closed, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(closed, "in.txt"), secret} {
		if err := os.WriteFile(path, []byte("needle\n"), 0o000); err != nil {
			t.Fatal(err)
		}
	}
	// These are not files with text, so they are no gap.
	if err := os.Symlink(filepath.Join(root, "nowhere"), filepath.Join(root, "dangling")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(root, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(closed, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(closed, 0o755) })
	grep := func(path string) (string, error) { return GrepSearch(root, path, "needle", false, false, anyPath) }
	if text, err := grep(root); err != nil || text != "No matches\nNot searched: 1 file that could not be read, 1 folder that could not be read." {
		t.Errorf("grep: %q %v", text, err)
	}
	if text, err := FindByName(root, "in.txt", anyPath); err != nil || !strings.Contains(text, "1 folder that could not be read") {
		t.Errorf("find: %q %v", text, err)
	}
	for _, path := range []string{closed, secret} {
		if text, err := grep(path); err == nil || !strings.Contains(err.Error(), "could not be read") {
			t.Errorf("%s: %q %v", path, text, err)
		}
	}
}
