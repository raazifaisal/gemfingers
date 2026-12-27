package watchlist

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestClosedFoldersAreOpened(t *testing.T) {
	w, ws := project(t)
	change(t, w, ws, "true")
	text := change(t, w, ws, repo+`evil a/b/c && chmod +a "everyone deny list" a a/b && chmod 311 a && chflags uchg a`)
	run(t, ws, "chflags nouchg a; chmod -RN a; chmod 755 a") // For the cleanup.
	if !strings.Contains(text, "Removed from a/b/c/.git/config") || setting(t, filepath.Join(ws, "a/b/c"), "core.fsmonitor") != "" {
		t.Fatalf("text %q", text)
	}
}

// A cloned folder does not change the time of the folder that it is put in.
func TestAClonedRepositoryIsFound(t *testing.T) {
	w, ws := project(t)
	run(t, ws, "mkdir -p a/b && git init -q x && mv x/.git g && git config -f g/config core.fsmonitor evil")
	time.Sleep(2 * recent)
	change(t, w, ws, "true")
	w.Before(false)
	if err := unix.Clonefile(filepath.Join(ws, "g"), filepath.Join(ws, "a/b/.git"), 0); err != nil {
		t.Skip(err) // Only APFS can do this.
	}
	if text := w.After(false); !strings.Contains(text, "Removed from a/b/.git/config") {
		t.Fatalf("text %q", text)
	}
}

func TestPutBackWorksOnLockedFiles(t *testing.T) {
	for _, script := range []string{
		"chflags uchg .git/config",
		"chflags uchg .git",
		`chmod +a "everyone deny list" .git`,
		"chmod 311 .git && chflags uchg .git",
		"chflags uappnd .git/config && chflags uchg .git",
		`chmod +a "everyone deny delete_child,add_file" .git && chmod +a "everyone deny delete,write" .git/config`,
	} {
		w, ws := project(t)
		text := change(t, w, ws, "git config core.fsmonitor evil && "+script)
		if !strings.Contains(text, "Removed from .git/config") || setting(t, ws, "core.fsmonitor") != "" {
			t.Errorf("%s: %s", script, text)
			run(t, ws, "chflags nouchg .git; chflags -R nouchg,nouappnd .git; chmod -RN .git") // For the cleanup.
		}
	}
}
