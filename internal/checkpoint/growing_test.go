package checkpoint

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/guard"
)

// lines is a text that no program can make small, as a real log nearly is.
func lines(size int) string {
	var b strings.Builder
	for i := 0; b.Len() < size; i++ {
		b.WriteString(blobID([]byte(fmt.Sprint(i))) + "\n")
	}
	return b.String()
}

func grow(t *testing.T, ws, name, text string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(ws, name), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

// ticking is newStore with a clock that only pass moves.
func ticking(t *testing.T) (s *Store, ws string, pass func(time.Duration)) {
	t.Helper()
	s, ws = newStore(t)
	now := time.Now()
	s.clock = func() time.Time { return now }
	return s, ws, func(d time.Duration) { now = now.Add(d) }
}

// The owner refused another program because it wrote its whole log for each new line.
func TestALogThatGrowsIsNotSavedInFullEachTime(t *testing.T) {
	for name, between := range map[string]func(t *testing.T, s *Store, ws string, i int){
		"in each checkpoint": func(*testing.T, *Store, string, int) {},
		"with edits in between": func(t *testing.T, s *Store, ws string, i int) {
			put(t, ws, "main.go", fmt.Sprint(i))
			save(t, s, "edit")
		},
		"with nothing in between": func(t *testing.T, s *Store, ws string, i int) { save(t, s, "look") },
	} {
		for _, file := range []string{"app.log", "tracked.txt"} {
			t.Run(name+" "+file, func(t *testing.T) {
				s, ws, pass := ticking(t)
				text := lines(300 << 10)
				put(t, ws, file, text)
				save(t, s, "first")
				one := size(filepath.Join(s.dir, "objects"))
				for i := range 50 {
					grow(t, ws, file, fmt.Sprintf("line %090d\n", i))
					save(t, s, "command")
					between(t, s, ws, i)
					pass(10 * time.Second)
				}
				if wrote := size(filepath.Join(s.dir, "objects")) - one; wrote > 8*one {
					t.Errorf("5,000 bytes of new lines wrote %d bytes, a copy has %d", wrote, one)
				}
			})
		}
	}
}

func TestAFileThatWaitsIsNamedAndComesBack(t *testing.T) {
	s, ws, pass := ticking(t)
	first := lines(100 << 10)
	put(t, ws, "logs/app.log", first)
	save(t, s, "first")
	add := func() bool {
		t.Helper()
		grow(t, ws, "logs/app.log", "a new line\n")
		save(t, s, "command")
		return s.Holds(filepath.Join(ws, "logs", "app.log")) != 0
	}
	for i := range growsFree {
		if !add() {
			t.Fatalf("version %d is not saved", i+1)
		}
	}
	if add() {
		t.Fatal("saved again at once")
	}
	// Also a command that deletes its folder asks, and the list names it.
	for _, file := range []string{"logs", "logs/app.log"} {
		if why := s.Uncovered(guard.Loss{Files: []string{filepath.Join(ws, file)}}); !strings.Contains(why, "logs/app.log ("+whyGrows+")") {
			t.Errorf("the question for %s says %q", file, why)
		}
	}
	if _, skipped, err := s.List(); err != nil || strings.Count(NotSaved(skipped), whyGrows+": logs/app.log\n") != 1 {
		t.Errorf("the list says: %v\n%s", err, NotSaved(skipped))
	}
	// The test results stay good: State is what the workspace has.
	if now, err := s.Now(); err != nil || len(now.Changed(s.State())) != 0 || len(now.Touched(s.State())) != 0 {
		t.Errorf("counts as changed: %v %v", now.Changed(s.State()), err)
	}
	// The checkpoint has the version before. The save before a restore has everything.
	whole := text(t, ws, "logs/app.log")
	id := save(t, s, "nothing new")
	result := restore(t, s, Options{ID: id})
	if got := text(t, ws, "logs/app.log"); got+"a new line\n" != whole {
		t.Errorf("the restore gave %d bytes, there were %d", len(got), len(whole))
	}
	restore(t, s, Options{ID: result.Undo})
	if got := text(t, ws, "logs/app.log"); got != whole {
		t.Errorf("the way back gave %d of %d bytes", len(got), len(whole))
	}
	// After ten minutes it is saved, and also when it has grown much.
	if add() {
		t.Error("saved, although only a restore came in between")
	}
	if pass(growsEvery); !add() || add() {
		t.Error("not saved once after ten minutes")
	}
	grow(t, ws, "logs/app.log", lines(20<<10))
	if !add() {
		t.Error("not saved after it grew by a fifth")
	}
}

func TestWhatNeverWaits(t *testing.T) {
	s, ws, _ := ticking(t)
	big := lines(100 << 10)
	files := map[string]string{
		"main.go":     big, // Gemini can write it in many steps.
		"small.log":   "x\n",
		"new.log":     big, // Not only new lines, see below.
		"key.pem":     big,
		"program.log": big, // Gets other rights.
	}
	for name, text := range files {
		put(t, ws, name, text)
	}
	save(t, s, "first")
	for i := range 3 * growsFree {
		for name := range files {
			grow(t, ws, name, "one more\n")
		}
		put(t, ws, "new.log", fmt.Sprint(i, big))
		if err := os.Chmod(filepath.Join(ws, "program.log"), os.FileMode(0o600+0o40*(i%2))); err != nil {
			t.Fatal(err)
		}
		save(t, s, "step")
		for name := range files {
			if s.Holds(filepath.Join(ws, name)) == 0 {
				t.Fatalf("%s is not saved in step %d", name, i+1)
			}
		}
	}
	// A file tool can change any place in the file, so the state before it is saved.
	put(t, ws, "app.log", big)
	save(t, s, "first")
	file := filepath.Join(ws, "app.log")
	for i := range 3 * growsFree {
		grow(t, ws, "app.log", "one more\n")
		if save(t, s, "command"); (s.Holds(file) != 0) != (i < growsFree) {
			t.Fatalf("step %d: saved %v", i+1, s.Holds(file) != 0)
		}
	}
	end := s.Whole(file)
	if save(t, s, "edit_file"); s.Holds(file) == 0 {
		t.Error("the state before a file tool is not saved")
	}
	end()
	grow(t, ws, "app.log", "one more\n")
	if save(t, s, "command"); s.Holds(file) != 0 || len(s.whole) != 0 {
		t.Error("the end of the file tool is not seen")
	}
	// Another command is saved as before, while this one goes on.
	put(t, ws, "logs/b.log", big)
	for range 1 + growsFree { // The next version is the first one that would wait.
		grow(t, ws, "logs/b.log", "one more\n")
		save(t, s, "command")
	}
	grow(t, ws, "logs/b.log", "one more\n")
	grow(t, ws, "app.log", "one more\n")
	end = s.WholeFor(func(name string) bool { return name == filepath.Join(s.workspace, "logs", "b.log") })
	if save(t, s, "command"); s.Holds(filepath.Join(ws, "logs/b.log")) == 0 || s.Holds(file) != 0 {
		t.Error("a command that can change one log must save this one in full, and no other")
	}
	end()
	if len(s.whole) != 0 {
		t.Error("the end of the command is not seen")
	}
	// A new start of the server saves it once.
	s = reopen(ws)
	if save(t, s, "start"); s.Holds(file) == 0 {
		t.Error("not saved after a new start")
	}
}
