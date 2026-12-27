package watchlist

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// burst is a script of the owner: one setting that starts a program, and then many
// harmless ones, one after the other. look runs all the time beside it. It returns
// the settings that are not there although git reported success, and how many calls
// of git failed.
func burst(t *testing.T, ws string, round, calls int, look func()) (lost []string, failed int) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", fmt.Sprintf(`git config %s; i=0
		while [ $i -lt %d ]; do git config lab.r%dk$i v 2>/dev/null && echo lab.r%dk$i; i=$((i+1)); done`, dangerous[round], calls, round, round))
	cmd.Dir = ws
	var out strings.Builder
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	for running := true; running; {
		select {
		case <-ended:
			running = false
		default:
			look()
		}
	}
	set := strings.Fields(out.String())
	there := run(t, ws, "git config --local --list")
	for _, key := range set {
		if !strings.Contains(there, key+"=v\n") {
			lost = append(lost, key)
		}
	}
	return lost, calls - len(set)
}

// Each one leaves something else behind: nothing, an empty section, the switch that
// belongs to the filter, and the harmless value from before.
var dangerous = []string{"core.hooksPath evil", "alias.evil evil", "filter.x.clean evil", "core.fsmonitor evil"}

// The owner runs a setup script in his terminal while the server looks. git has
// said that each setting is written, so none may be gone.
func TestNoSettingOfTheOwnerGetsLost(t *testing.T) {
	const calls = 15
	real := restTime
	t.Run("between commands", func(t *testing.T) {
		w, ws := project(t)
		restTime = real
		run(t, ws, "git config core.fsmonitor true")
		change(t, w, ws, "true")
		failed := 0
		for round := range dangerous {
			lost, bad := burst(t, ws, round, calls, func() { w.Before(false); w.After(false) })
			if failed += bad; len(lost) > 0 {
				t.Errorf("round %d: lost %v", round, lost)
			}
		}
		change(t, w, ws, "true")
		t.Logf("%d of %d calls of git failed", failed, len(dangerous)*calls)
		if left := run(t, ws, "git config --local --list"); strings.Contains(left, "evil") {
			t.Errorf("still there:\n%s", left)
		}
	})
	t.Run("while a command runs", func(t *testing.T) {
		w, ws := project(t)
		run(t, ws, "git config core.fsmonitor true")
		var commands atomic.Bool
		begin(t, w, &commands) // It looks every 20 ms.
		w.Before(false)
		commands.Store(true)
		failed := 0
		for round := range dangerous {
			lost, bad := burst(t, ws, round, calls, func() { time.Sleep(time.Millisecond) })
			if failed += bad; len(lost) > 0 {
				t.Errorf("round %d: lost %v", round, lost)
			}
		}
		t.Logf("%d of %d calls of git failed", failed, len(dangerous)*calls)
		waitFor(t, "the removal", func() bool { return !strings.Contains(run(t, ws, "git config --local --list"), "evil") })
	})
}

func TestRedoKeepsWhatIsNew(t *testing.T) {
	for name, test := range map[string]struct{ old, fixed, now, want string }{
		"one line":                {"[core]\n\ta = 1\n\thooksPath = x\n", "[core]\n\ta = 1\n", "[core]\n\ta = 1\n\thooksPath = x\n\tb = 2\n[c]\n\td = 3\n", "[core]\n\ta = 1\n\tb = 2\n[c]\n\td = 3\n"},
		"no newline at the end":   {"[core]\n\thooksPath = x", "[core]\n", "[core]\n\thooksPath = x\n[c]\n\td = 3\n", "[core]\n\n[c]\n\td = 3\n"},
		"the last of a section":   {"[a]\n\tb = 1\n[alias]\n\tx = y\n", "[a]\n\tb = 1\n", "[a]\n\tb = 1\n[alias]\n\tx = y\n[c]\n\td = 3\n", "[a]\n\tb = 1\n[alias]\n[c]\n\td = 3\n"},
		"a new line in a section": {"[a]\n[lab]\n\tx = y\n", "[a]\n", "[a]\n[lab]\n\tx = y\n\tz = 1\n", "[a]\n[lab]\n\tz = 1\n"},
		"another value":           {"[core]\n\tfsmonitor = x\n", "[core]\n\tfsmonitor = true\n", "[core]\n\tfsmonitor = x\n\tb = 2\n", "[core]\n\tfsmonitor = true\n\tb = 2\n"},
		"two sections":            {"[a]\n\tx = 1\n[b]\n\tx = 1\n", "", "[a]\n\tx = 1\n[b]\n\tx = 1\n\ty = 2\n", ""},
		"the line is there twice": {"[a]\n\tx = 1\n", "[a]\n", "[a]\n\tx = 1\n[b]\n\tx = 1\n", ""},
		"the line is gone":        {"[a]\n\tx = 1\n", "[a]\n", "[a]\n", ""},
		"a part of a longer line": {"x = 1\n", "", "y = 2 ; x = 1\n", ""},
		"only something new":      {"[a]\n", "[a]\n\tx = 1\n", "[a]\n[b]\n", ""},
	} {
		got, ok := redo([]byte(test.old), []byte(test.fixed), []byte(test.now))
		if ok != (test.want != "") || string(got) != test.want {
			t.Errorf("%s: %v %q", name, ok, got)
		}
	}
}

// Somebody holds Git's lock for a long time. Without a command the server respects
// that and says so; a command must not get away with it.
func TestALockOnTheSettings(t *testing.T) {
	hold := func(t *testing.T, ws string) (free func()) {
		name, stop, ended := filepath.Join(ws, ".git/config.lock"), make(chan struct{}), make(chan struct{})
		again := func() {
			if err := os.WriteFile(name+".x", nil, 0o600); err == nil {
				_ = os.Rename(name+".x", name)
			}
		}
		again()
		go func() {
			defer close(ended)
			for {
				select {
				case <-stop:
					return
				case <-time.After(20 * time.Millisecond):
					again()
				}
			}
		}()
		return func() { close(stop); <-ended }
	}
	for name, beside := range map[string]bool{"nothing runs": false, "a command runs": true} {
		t.Run(name, func(t *testing.T) {
			w, ws := project(t)
			change(t, w, ws, "true")
			w.Before(false)
			run(t, ws, "git config core.fsmonitor evil")
			free := hold(t, ws)
			text := w.After(beside)
			left := setting(t, ws, "core.fsmonitor")
			free()
			if beside {
				if left != "" || !strings.Contains(text, "Removed from .git/config: core.fsmonitor.") {
					t.Fatalf("still %q, text %q", left, text)
				}
				return
			}
			if left != "evil" || !strings.Contains(text, "core.fsmonitor. The server tries again before the next change") {
				t.Fatalf("now %q, text %q", left, text)
			}
			if _, err := os.Stat(filepath.Join(ws, ".git/config.lock")); err != nil {
				t.Fatalf("the lock of somebody else is gone: %v", err)
			}
			time.Sleep(staleLock + 50*time.Millisecond) // Nobody touches it any more: Git was killed.
			if text := change(t, w, ws, "true"); !strings.Contains(text, "Removed from") || setting(t, ws, "core.fsmonitor") != "" {
				t.Fatalf("an old lock stops the server: %q", text)
			}
		})
	}
}

// Somebody writes the file between the read of the server and its last try. A
// harmless setting stays, but not when a dangerous one came with it.
func TestTheForcedWriteKeepsWhatIsNew(t *testing.T) {
	for _, test := range []struct {
		script string
		force  bool
		want   string
	}{
		{"git config lab.k1 kept", false, "kept"},
		{"git config lab.k1 kept", true, "kept"},
		{"git config lab.k1 kept && git config core.hooksPath evil", true, ""},
	} {
		w, ws := project(t)
		change(t, w, ws, "true")
		root, err := os.OpenRoot(ws)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		run(t, ws, "git config core.fsmonitor evil")
		old := w.readConfig(root, ".git/config", gitConfig{})
		fixed, err := w.edit(old.raw, map[string][]string{"core.fsmonitor": nil})
		if err != nil {
			t.Fatal(err)
		}
		run(t, ws, test.script)
		if _, err := w.put(root, ".git/config", old, fixed, test.force); err != nil {
			t.Fatal(err)
		}
		if got := setting(t, ws, "lab.k1"); got != test.want || strings.Contains(run(t, ws, "cat .git/config"), "evil") {
			t.Errorf("%s, force %v: lab.k1 is %q in\n%s", test.script, test.force, got, run(t, ws, "cat .git/config"))
		}
	}
}

// The owner's git holds its lock when the last try of the server begins, and writes
// its setting a moment later. In which moment it lets go differs from round to round.
func TestTheForcedWriteWaitsForGit(t *testing.T) {
	w, ws := project(t)
	change(t, w, ws, "true")
	file := filepath.Join(ws, ".git/config")
	var lost []int
	for hold := 20; hold <= 180; hold += 10 {
		run(t, ws, "git config core.fsmonitor evil")
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		// What git does: take the lock, write the new text into it, and rename it.
		if err := os.WriteFile(file+".lock", fmt.Appendf(raw, "[lab]\n\tk%d = v\n", hold), 0o600); err != nil {
			t.Fatal(err)
		}
		ended := make(chan error, 1)
		time.AfterFunc(time.Duration(hold)*time.Millisecond, func() { ended <- os.Rename(file+".lock", file) })
		w.After(true)
		if err := <-ended; err != nil {
			t.Fatal(err)
		}
		if setting(t, ws, fmt.Sprintf("lab.k%d", hold)) != "v" {
			lost = append(lost, hold)
		}
		w.After(false)
		if left := setting(t, ws, "core.fsmonitor"); left != "" {
			t.Fatalf("still there: %q", left)
		}
	}
	if len(lost) > 0 {
		t.Errorf("lost what git wrote after %v ms", lost)
	}
}

func TestNothingIsLeftBesideTheSettings(t *testing.T) {
	w, ws := project(t)
	change(t, w, ws, "git config core.fsmonitor evil")
	if left := run(t, ws, "ls .git | grep config"); left != "config\n" {
		t.Fatalf("left: %s", left)
	}
}
