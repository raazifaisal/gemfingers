package watchlist

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A folder stood in place of the settings for a whole day in this test of a reviewer,
// and the server wrote two copies of the old file each second.
func TestAPutBackThatCannotWorkWritesNothing(t *testing.T) {
	w, ws := project(t)
	looks, _ := countLooks(t, w, 0)
	w.Before(false)
	func() {
		w.mu.Lock() // No look between the two steps: then the folder would be something new.
		defer w.mu.Unlock()
		run(t, ws, "mv .git/config .git/kept && mkdir -p .git/config/x")
	}()
	waitFor(t, "the warning", func() bool { return len(Warnings(ws)) > 0 })
	before, err := os.Stat(filepath.Join(ws, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	from := looks.Load()
	waitFor(t, "ten looks", func() bool { return looks.Load() > from+10 })
	if after, err := os.Stat(filepath.Join(ws, ".git")); err != nil || !after.ModTime().Equal(before.ModTime()) {
		t.Errorf("a file was made in .git again: %v", err)
	}
	// The end of the command tries again, and a file that is back counts at once.
	if text := w.After(false); !strings.Contains(text, "they could not be removed") {
		t.Errorf("the result says %q", text)
	}
	run(t, ws, "rm -r .git/config && mv .git/kept .git/config && git config core.fsmonitor evil")
	waitFor(t, "the put back", func() bool { return setting(t, ws, "core.fsmonitor") == "" })
}

// syncs counts how often the list of the settings is written.
func syncs(t *testing.T) *int {
	count, old := new(int), syncFile
	syncFile = func(f *os.File) error { *count++; return nil }
	t.Cleanup(func() { syncFile = old })
	return count
}

func TestManyClonesWriteTheListOnce(t *testing.T) {
	w, ws := project(t)
	startOnly(w, false)
	cache := filepath.Join(os.Getenv("GEMFINGERS_HOME"), "cache")
	run(t, ws, "mkdir -p '"+cache+"' && git init -q --bare '"+cache+"/src'")
	const clones = maxRemoved + 10 // More than the list keeps.
	count := syncs(t)
	text := change(t, w, ws, fmt.Sprintf(`for i in $(seq %d); do git clone -q '%s/src' c$i 2>/dev/null; done`, clones, cache))
	if *count != 1 {
		t.Errorf("the list was written %d times", *count)
	}
	if left := run(t, ws, "cat c*/.git/config | grep -c cache/src || true"); strings.TrimSpace(left) != "0" || !strings.Contains(text, "Removed from c1/.git/config") {
		t.Errorf("%s addresses are left, and the result says %.300q", left, text)
	}
	if g, err := ReadGrants(ws); err != nil || len(g.Removed) != maxRemoved {
		t.Errorf("the list: %v %+v", err, g)
	}
}

// gitCalls returns the calls of Git with this word since the test began.
func gitCalls(t *testing.T, word string) func() int {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	list := filepath.Join(dir, "calls")
	script := fmt.Sprintf("#!/bin/sh\necho \"$*\" >>'%s'\nexec '%s' \"$@\"\n", list, git)
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return func() int {
		raw, _ := os.ReadFile(list)
		return strings.Count(string(raw), word)
	}
}

func TestManySettingsDoNotWriteTheFileManyTimes(t *testing.T) {
	aliases := func(count int) string {
		return fmt.Sprintf(`for i in $(seq %d); do printf '[alias]\n\tx%%s = !evil\n' $i; done >>.git/config`, count)
	}
	w, ws := project(t)
	startOnly(w, false)
	calls := gitCalls(t, "--unset-all")
	began := time.Now()
	text := change(t, w, ws, aliases(200))
	if calls() > maxEdits || strings.Contains(run(t, ws, "cat .git/config"), "evil") || setting(t, ws, "user.name") != "me" {
		t.Errorf("the file was written %d times in %s:\n%s", calls(), time.Since(began), run(t, ws, "cat .git/config"))
	}
	if !strings.Contains(text, "Removed from .git/config: alias.x1, ") || !strings.Contains(text, "as it was before") {
		t.Errorf("the result says %q", text)
	}
	// Without its program, a filter must still stop "git add".
	text = change(t, w, ws, aliases(25)+" && git config filter.a.clean evil && git config filter.a.required false")
	if strings.Contains(run(t, ws, "cat .git/config"), "evil") || setting(t, ws, "filter.a.required") != "true" || calls() > maxEdits {
		t.Errorf("after 25 aliases and a filter, %d writes:\n%s", calls(), run(t, ws, "cat .git/config"))
	}
	if !strings.Contains(text, "git add stops") || !strings.Contains(text, "as it was before") {
		t.Errorf("the result says %q", text)
	}
	// Many filters are one write too, also when a name has quotes.
	added := gitCalls(t, "--add")
	filters := `for i in $(seq 25); do printf '[filter "a\\"\\\\ %s"]\n\tclean = evil\n\trequired = false\n' $i; done >>.git/config`
	change(t, w, ws, filters)
	once := len(run(t, ws, "cat .git/config"))
	if text = change(t, w, ws, filters); len(run(t, ws, "cat .git/config")) != once {
		t.Error("the same filters again make the file longer")
	}
	for _, name := range []string{"1", "25"} {
		if got := setting(t, ws, `'filter.a"\ `+name+".required'"); got != "true" {
			t.Errorf("filter %s: required is %q", name, got)
		}
	}
	if strings.Contains(run(t, ws, "cat .git/config"), "evil") || added() > 0 || !strings.Contains(text, "git add stops") {
		t.Errorf("after 25 filters, %d writes: %q\n%s", added(), text, run(t, ws, "cat .git/config"))
	}
	// With few, the other new settings stay.
	text = change(t, w, ws, aliases(3)+" && git config user.email a@b")
	if setting(t, ws, "user.email") != "a@b" || strings.Contains(run(t, ws, "cat .git/config"), "evil") || strings.Contains(text, "as it was before") {
		t.Errorf("after three aliases: %q\n%s", text, run(t, ws, "cat .git/config"))
	}
}
