//go:build unix

package checkpoint

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// Opening a named pipe waits for a writer. A command could stop the server
// for good with one.
func TestNamedPipesDoNotStopTheServer(t *testing.T) {
	for _, script := range []string{
		"mkfifo pipe && rm a.txt && mkfifo a.txt",
		"mkdir .git && mkfifo .git/HEAD",
		"mkdir -p .git/refs .git/objects && echo x > .git/HEAD && mkfifo .git/refs/heads .git/objects/pack .git/packed-refs",
	} {
		s, ws := newStore(t)
		put(t, ws, "a.txt", "one")
		id := save(t, s, "one")
		shell(t, ws, script)
		done := make(chan error, 1)
		go func() {
			err := s.Save("two")
			if err == nil {
				_, err = s.Restore(Options{ID: id})
			}
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("%s: %v", script, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: the server waits", script)
		}
	}
}

// Git opens each .gitignore, and it waits for a named pipe too.
func TestANamedPipeAsIgnoreFileStopsNothing(t *testing.T) {
	for _, pipe := range []string{".gitignore", "sub/.gitignore", "sub/.GITIGNORE", ".git/info/exclude"} {
		t.Run(pipe, func(t *testing.T) {
			s, ws := newStore(t)
			shell(t, ws, "git init -q .")
			put(t, ws, "a.txt", "one")
			put(t, ws, ".gitignore", ".cfg\n")
			put(t, ws, "sub/.gitignore", ".cfg\n")
			put(t, ws, ".cfg", "KEY=1")
			put(t, ws, "sub/.cfg", "KEY=1")
			if _, err := os.Stat(filepath.Join(ws, "sub/.GITIGNORE")); err != nil && pipe == "sub/.GITIGNORE" {
				t.Skip("this disk sees letter case")
			}
			id := save(t, s, "one")
			shell(t, ws, "rm a.txt '"+pipe+"' && mkfifo '"+pipe+"' && echo new > newfile && echo new > sub/newfile")
			done := make(chan error, 1)
			var list, restored string
			var newer []string
			go func() {
				err := s.Save("two")
				if err == nil {
					list = overview(t, s)
					var result Result
					result, err = s.Restore(Options{ID: id})
					restored, newer = result.String(), result.New
				}
				done <- err
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the server waits")
			}
			contains(t, list, "not a normal file, so its ignore rules do not count: "+pipe)
			contains(t, restored, "a checkpoint left these out:\n- ignored by .gitignore: .cfg")
			if !slices.Equal(newer, []string{"newfile", "sub/newfile"}) {
				t.Errorf("newer: %q", newer)
			}
			if text(t, ws, "a.txt") != "one" {
				t.Errorf("a.txt is not back: %s", restored)
			}
			name := strings.ToLower(pipe)
			if info, err := os.Lstat(filepath.Join(ws, name)); name != excludeFile && (err != nil || !info.Mode().IsRegular()) {
				t.Errorf("a pipe holds nothing, so the saved file must take its place: %s", restored)
			}
		})
	}
}

// One file that the disk refuses must not stop the others.
func TestARefusedFileStopsNothing(t *testing.T) {
	if _, err := exec.LookPath("chflags"); err != nil {
		t.Skip("needs a Mac")
	}
	s, ws := newStore(t)
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		put(t, ws, name, "one")
	}
	id := save(t, s, "one")
	shell(t, ws, "for f in *.txt; do echo two > $f; done; chflags uchg b.txt")
	defer shell(t, ws, "chflags nouchg b.txt")
	result := restore(t, s, Options{ID: id})
	if text(t, ws, "a.txt") != "one" || text(t, ws, "b.txt") != "two\n" || text(t, ws, "c.txt") != "one" {
		t.Fatalf("result %+v", result)
	}
	contains(t, result.String(), "Not restored:\n- it could not be written: operation not permitted: b.txt")
}

// Git needs hours for this pattern and this folder. Neither the next action nor
// a restore may wait for that.
func TestSlowIgnoreRulesStopNothing(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, ".gitignore", ".cfg\n")
	put(t, ws, "a.txt", "one")
	deep := strings.Repeat("a/", 60)
	put(t, ws, deep+".cfg", "KEY=1")
	id := save(t, s, "one")
	shell(t, ws, "rm a.txt && echo x > "+deep+"f")
	put(t, ws, ".gitignore", strings.Repeat("**/a/", 30)+"**/zzz\n*.log\n")
	limit := askTimeout
	defer func() { askTimeout = limit }()
	askTimeout = 500 * time.Millisecond
	result := restore(t, s, Options{ID: id, Paths: []string{"a.txt"}})
	if text(t, ws, "a.txt") != "one" {
		t.Fatalf("a.txt is not back: %+v", result)
	}
	save(t, s, "two")
	if _, saved := s.state.files[deep+"f"]; !saved {
		t.Error("a file is left out, and nothing says so")
	}
	if _, saved := s.state.files[deep+".cfg"]; saved {
		t.Error("what Git said before must still count")
	}
	put(t, ws, "x.log", "x")
	put(t, ws, ".gitignore", ".cfg\n*.log\n")
	askTimeout = limit
	save(t, s, "three")
	if _, saved := s.state.files["x.log"]; saved {
		t.Error("good rules must count again")
	}
}

// The owner saves a file while the restore writes its older version.
func TestAnEditDuringARestoreStays(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "a.txt", strings.Repeat("x", maxFileBytes))
	id := save(t, s, "one")
	kept, lost := 0, 0
	const rounds = 6
	for range rounds {
		put(t, ws, "a.txt", "two")
		stop, edited := make(chan struct{}), make(chan bool, 1)
		go func() {
			wrote := false
			defer func() { edited <- wrote }()
			for {
				if half, _ := filepath.Glob(filepath.Join(ws, tempPrefix+"*")); len(half) > 0 {
					wrote = os.WriteFile(filepath.Join(ws, "a.txt"), []byte("edit"), 0o644) == nil
					return
				}
				select {
				case <-stop:
					return
				default:
				}
			}
		}()
		result := restore(t, s, Options{ID: id})
		close(stop)
		wrote := <-edited
		switch there := text(t, ws, "a.txt") == "edit"; {
		case wrote && !there:
			lost++
		case there && strings.Contains(result.String(), "it changed during the restore: a.txt"):
			kept++
		}
	}
	// On a busy computer, the edit can come after the restore. Between the last look at
	// the file and its replacement is a very short moment in which an edit can get lost.
	if kept == 0 || lost > 1 {
		t.Errorf("of %d edits, %d stopped the restore of the file and %d are lost", rounds, kept, lost)
	}
}

// Without rights to the workspace folder itself nothing works, and only a
// restore can help.
func TestTheWorkspaceFolderGetsItsRightsBack(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may read everything")
	}
	for _, perm := range []string{"000", "300", "555"} {
		s, ws := newStore(t)
		put(t, ws, "src/a.txt", "one")
		id := save(t, s, "one")
		shell(t, ws, "rm -r src && chmod "+perm+" .")
		if perm != "555" {
			err := s.Save("two")
			if err == nil {
				t.Fatal("a save must fail")
			}
			contains(t, err.Error(), "A restore of any checkpoint tries to put this right back.")
			contains(t, overview(t, s), "\n1  2", "you have no right to it", "any new change")
		}
		result := restore(t, s, Options{ID: id, Paths: []string{filepath.Join(ws, "src")}})
		if text(t, ws, "src/a.txt") != "one" {
			t.Fatalf("%s: not back: %+v", perm, result)
		}
		contains(t, result.String(), "Your own rights were missing here, so they were added first: the workspace folder")
	}
}

// A restore cannot remove locks and access lists. The command in the notes for
// the owner must do it, and must not follow a link out of the project.
func TestTheAdviceForLocksAndAccessListsWorks(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("needs the locks and access lists of a Mac")
	}
	notes, err := os.ReadFile("../../docs/security.md")
	if err != nil {
		t.Fatal(err)
	}
	_, advice, _ := strings.Cut(string(notes), "`P=/path/to/project;")
	advice, _, found := strings.Cut(advice, "`")
	if !found {
		t.Fatal("the notes have no command")
	}
	s, ws := newStore(t)
	advice = "P='" + ws + "';" + advice
	defer shell(t, "/", advice) // The test folder must be deletable.
	put(t, ws, "locked.txt", "one")
	put(t, ws, "sub/deep/a.txt", "one")
	id := save(t, s, "one")
	outside := t.TempDir()
	shell(t, outside, `chmod +a "everyone deny delete" .`)
	defer shell(t, outside, "chmod -N .")
	shell(t, ws, "ln -s "+outside+` link && mkfifo pipe
		for name in locked.txt sub/deep/a.txt; do echo two > $name; chmod +a "everyone deny read" $name; chflags uchg $name; done
		for name in sub/deep sub "$PWD"; do chmod +a "everyone deny list,search" $name; chflags uchg $name; done`)

	err = s.Save("two")
	if err == nil {
		t.Fatal("a save must fail")
	}
	if _, again := s.Restore(Options{ID: id}); again == nil || strings.Contains(err.Error(), "A restore") {
		t.Errorf("the message sends the owner to a restore, which cannot work: %v; %v", err, again)
	}
	contains(t, err.Error(), "run chflags nouchg and then chmod -N on the folder")
	shell(t, "/", advice)
	shell(t, "/", "chmod 000 '"+ws+"' && chflags uchg '"+ws+"'") // A restore cannot change the rights of a locked folder.
	_, err = s.Restore(Options{ID: id})
	if err == nil {
		t.Fatal("a restore into a locked folder must fail")
	}
	contains(t, err.Error(), "tries to put this right back", "run chflags nouchg and then chmod -N on the folder")
	shell(t, "/", "chflags nouchg '"+ws+"'; chmod -N '"+ws+"'")
	restore(t, s, Options{ID: id})
	if text(t, ws, "locked.txt") != "one" || text(t, ws, "sub/deep/a.txt") != "one" {
		t.Error("not everything is back")
	}
	if list, err := exec.Command("ls", "-led", outside).Output(); err != nil || !strings.Contains(string(list), "deny delete") {
		t.Errorf("a folder outside lost its access list: %s %v", list, err)
	}
}

// One file with an access list must not take its whole folder out of the
// checkpoints.
func TestOneHiddenNameDoesNotHideTheOthers(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("needs the access lists of a Mac")
	}
	s, ws := newStore(t)
	put(t, ws, "a.txt", "one")
	put(t, ws, "b.txt", "one")
	put(t, ws, "c.txt", "one")
	first := save(t, s, "one")
	put(t, ws, "b.txt", "changed")
	shell(t, ws, `chmod +a "everyone deny readattr" b.txt && chmod +a "everyone deny read" c.txt`)
	defer shell(t, ws, "chmod -N b.txt c.txt")
	put(t, ws, "a.txt", "edited")
	put(t, ws, "new.txt", "new")
	contains(t, overview(t, s), "cannot be read: b.txt, c.txt\n")
	id := save(t, s, "run_command: rm")
	contains(t, overview(t, s), "cannot be read: b.txt, c.txt\n")
	shell(t, ws, "rm a.txt new.txt")
	restore(t, s, Options{ID: id})
	if text(t, ws, "a.txt") != "edited" || text(t, ws, "new.txt") != "new" {
		t.Fatal("the other files were not saved")
	}
	result := restore(t, s, Options{ID: first})
	contains(t, result.String(), "the present file cannot be read, so it was not replaced: b.txt")
	shell(t, ws, "chmod -N b.txt")
	if text(t, ws, "b.txt") != "changed" {
		t.Error("a file that is saved nowhere was replaced")
	}
}
