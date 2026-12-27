package checkpoint

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sparse makes files of 5 MB that need no room on the disk.
func sparse(t *testing.T, ws, dir string, count int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(ws, dir), 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range count {
		f, err := os.Create(filepath.Join(ws, dir, fmt.Sprint(i)))
		if err == nil {
			err = f.Truncate(maxFileBytes)
			_ = f.Close()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func overview(t *testing.T, s *Store) string {
	t.Helper()
	list, skipped, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	return Overview(s.workspace, list, skipped, 30)
}

func contains(t *testing.T, got string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Errorf("the text does not say %q:\n%s", want, got)
		}
	}
}

func without(t *testing.T, got string, bad ...string) {
	t.Helper()
	for _, word := range bad {
		if strings.Contains(got, word) {
			t.Errorf("the text must not say %q:\n%s", word, got)
		}
	}
}

// A command deletes files and adds so much that nothing can be saved. The owner
// needs a restore exactly then.
func TestARestoreWorksWhenTheWorkspaceIsTooLarge(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "src/a.txt", "one")
	put(t, ws, "b.txt", "one")
	put(t, ws, "c.txt", "one")
	id := save(t, s, "one")
	shell(t, ws, "rm -rf src && echo two > b.txt")
	sparse(t, ws, "junk", 215)
	err := s.Save("two")
	if err == nil {
		t.Fatal("too much data was accepted")
	}
	contains(t, err.Error(), "more than 1024 MB that .gitignore does not name", "Largest folders: junk/ (1075 MB)")
	contains(t, overview(t, s), "NOT saved", "more than 1024 MB")

	result, err := s.Restore(Options{ID: id, Paths: []string{"src"}})
	if err != nil || text(t, ws, "src/a.txt") != "one" || text(t, ws, "b.txt") != "two\n" {
		t.Fatalf("restore of src: %v %+v", err, result)
	}
	contains(t, result.String(), "Restored 1 file(s): src/a.txt", "Newer files were left alone and are not saved.", "Largest folders: junk/")
	put(t, ws, "c.txt", "three")
	result = restore(t, s, Options{ID: id, DeleteNew: true})
	if text(t, ws, "b.txt") != "one" || text(t, ws, "c.txt") != "one" {
		t.Fatalf("restore of everything: %+v", result)
	}
	if _, err := os.Stat(filepath.Join(ws, "junk/214")); err != nil {
		t.Fatal("a file that is saved nowhere was deleted")
	}
	diff, err := s.Diff(id, nil)
	if err != nil {
		t.Fatal(err)
	}
	contains(t, diff, "No difference", "Newer files were left alone")

	// The undo works too, and leaves alone what its checkpoint does not know.
	shell(t, ws, "rm -rf junk && echo mine > new.txt")
	result = restore(t, s, Options{ID: result.Undo, DeleteNew: true})
	if text(t, ws, "b.txt") != "two\n" || text(t, ws, "c.txt") != "three" || text(t, ws, "new.txt") != "mine\n" {
		t.Fatalf("undo: %+v", result)
	}
	contains(t, result.String(), "holds only a part of the files")
	contains(t, overview(t, s), "only a part of the files")
}

// The saved files themselves have grown too large. A few of them still fit.
func TestARestoreOfFewFilesWorksWhenAllHaveGrown(t *testing.T) {
	s, ws := newStore(t)
	for i := range 215 {
		put(t, ws, fmt.Sprintf("data/%d", i), "small")
	}
	put(t, ws, "a.txt", "one")
	id := save(t, s, "one")
	sparse(t, ws, "data", 215)
	put(t, ws, "a.txt", "two")
	if _, err := s.Restore(Options{ID: id}); err == nil || !strings.Contains(err.Error(), "Name fewer files") {
		t.Fatalf("err %v", err)
	}
	restore(t, s, Options{ID: id, Paths: []string{"a.txt", "data/7"}})
	if text(t, ws, "a.txt") != "one" || text(t, ws, "data/7") != "small" || len(text(t, ws, "data/8")) != maxFileBytes {
		t.Fatal("the named files did not come back alone")
	}
}

func TestTheListNeverSaysThatAllIsSaved(t *testing.T) {
	s, ws := newStore(t)
	contains(t, overview(t, s), "nothing is saved")
	s.SetOff(true)
	without(t, overview(t, s), "makes the first one")
	s.SetOff(false)
	put(t, ws, ".gitignore", ".cfg\n/data/\n*.tmp\n")
	put(t, ws, ".cfg", "KEY=1")
	put(t, ws, "data/d.csv", "1")
	put(t, ws, "big.bin", strings.Repeat("x", maxFileBytes+1))
	put(t, ws, "src/a.txt", "one")
	id := save(t, s, "one")
	put(t, ws, "late.tmp", "x") // Ignored, and no checkpoint is made for it.
	save(t, s, "run_command: rm")
	shell(t, ws, "rm -rf src .cfg data big.bin late.tmp")

	contains(t, overview(t, s), whyGone+": ", ".cfg", "data", "big.bin", "late.tmp")
	result := restore(t, s, Options{ID: id, Paths: []string{"src"}})
	without(t, result.String(), ".cfg", "big.bin")
	result = restore(t, s, Options{ID: id})
	contains(t, result.String(), "Nothing was restored", "gone now and were left out", ".cfg", "data", "big.bin", "late.tmp")

	s = reopen(ws) // The command line of the owner knows only the store.
	contains(t, overview(t, s), whyGone+": ", ".cfg", "data", "big.bin")
	contains(t, restore(t, s, Options{ID: id}).String(), "gone now and were left out", ".cfg", "data", "big.bin")

	s.SetOff(true)
	contains(t, overview(t, s), "any new change", "--no-checkpoints")
	without(t, overview(t, s), "goes into the checkpoint of the next action")
	s.SetOff(false)
	put(t, ws, "a.txt", "two")
	objects := filepath.Join(s.dir, "objects")
	shell(t, objects, "find . -type d -exec chmod 500 {} +")
	err := s.Save("two")
	shell(t, objects, "find . -type d -exec chmod 700 {} +")
	if err == nil {
		t.Fatal("the save must fail")
	}
	contains(t, overview(t, s), "any new change", "The last save failed")
}

// The text must not say either that a saved file cannot come back.
func TestTheListKnowsWhatWasSavedLater(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "big.bin", strings.Repeat("x", maxFileBytes+1))
	put(t, ws, "locked/a.txt", "one")
	shell(t, ws, "chmod 000 locked")
	save(t, s, "one")
	put(t, ws, "big.bin", "small")
	shell(t, ws, "chmod 755 locked")
	id := save(t, s, "run_command: rm")
	shell(t, ws, "rm -r big.bin locked")
	without(t, overview(t, s), "big.bin", "locked")
	if restore(t, s, Options{ID: id}); text(t, ws, "big.bin") != "small" || text(t, ws, "locked/a.txt") != "one" {
		t.Fatal("not restored")
	}
}

// The restore of one folder over the limit must not take the other files out of
// the next checkpoints.
func TestANamedRestoreOverTheLimitKeepsTheOtherFilesSafe(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "src/a.txt", "one")
	put(t, ws, "c.txt", "one")
	id := save(t, s, "one")
	shell(t, ws, "rm -r src")
	sparse(t, ws, "junk", 215)
	s = reopen(ws) // The command line of the owner.
	restore(t, s, Options{ID: id, Paths: []string{"src"}})
	shell(t, ws, "rm -r junk && echo '*' > .gitignore")
	put(t, ws, "c.txt", "edited")
	s = reopen(ws)
	last := save(t, s, "run_command: rm c.txt")
	shell(t, ws, "rm c.txt")
	restore(t, s, Options{ID: last})
	if text(t, ws, "c.txt") != "edited" || text(t, ws, "src/a.txt") != "one" {
		t.Fatalf("c.txt %q", text(t, ws, "c.txt"))
	}
}

// U-13: the reason must name the file that has the rule.
func TestTheListNamesTheIgnoreFile(t *testing.T) {
	s, ws := newStore(t)
	shell(t, ws, "git init -q .")
	put(t, ws, ".gitignore", "*.log\n!keep.log\n")
	put(t, ws, "sub/.gitignore", "x\n")
	put(t, ws, "sub/x", "x")
	put(t, ws, "a.log", "x")
	put(t, ws, "keep.log", "x")
	save(t, s, "one")
	if _, saved := s.state.files["keep.log"]; !saved {
		t.Error("a rule with ! must keep the file")
	}
	contains(t, overview(t, s), "ignored by .gitignore: a.log\n", "ignored by sub/.gitignore: sub/x\n")
	shell(t, ws, `echo "*" >> .git/info/exclude`)
	put(t, ws, "owner.txt", "important")
	contains(t, overview(t, s), "ignored by .git/info/exclude (last changed 2", "): owner.txt, sub/x\n")
	save(t, s, "run_command: rm owner.txt")
	shell(t, ws, "rm owner.txt")
	contains(t, restore(t, s, Options{ID: 1}).String(), "gone now and were left out", "owner.txt")
}

func TestAFolderAsExcludeFileStopsNothing(t *testing.T) {
	s, ws := newStore(t)
	shell(t, ws, "git init -q .")
	put(t, ws, "a.txt", "one")
	id := save(t, s, "one")
	shell(t, ws, "rm -f a.txt .git/info/exclude && mkdir .git/info/exclude && echo x > new")
	save(t, s, "two")
	contains(t, overview(t, s), "its ignore rules do not count: .git/info/exclude")
	if restore(t, s, Options{ID: id}); text(t, ws, "a.txt") != "one" {
		t.Fatal("not restored")
	}
}

func TestLeftoversOfAKilledRestoreAreRemoved(t *testing.T) {
	s, ws := newStore(t)
	const left, mine = ".restore-LCXSPS3PJVORKURGRWJCT5N5RM", ".restore-my-own-notes-of-the-day-1"
	put(t, ws, "sub/a.txt", "one")
	put(t, ws, "sub/"+left, "half")
	put(t, ws, mine, "mine")
	save(t, s, "one")
	if text(t, ws, "sub/"+left) != "<missing>" || text(t, ws, mine) != "mine" {
		t.Fatal("only the leftover must go")
	}
	if _, saved := s.state.files["sub/"+left]; saved {
		t.Fatal("the leftover is in the checkpoint")
	}
}

// "Already as they were" is only true for what the checkpoint holds.
func TestARestoreNamesWhatItDoesNotKnow(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, ".gitignore", ".cfg\n/data/\n")
	put(t, ws, ".cfg", "KEY=1")
	put(t, ws, "data/mine.csv", "1")
	put(t, ws, "Dir/a.txt", "one")
	id := save(t, s, "one")
	shell(t, ws, "echo destroyed > .cfg && rm data/mine.csv && echo x > data/other")
	for _, c := range []struct {
		path, says string
	}{
		{".cfg", "a checkpoint left these out:\n- ignored by .gitignore: .cfg\n"},
		{"data/mine.csv", "a checkpoint left these out:\n- ignored by .gitignore: data\n"},
		{"dir/A.txt", "The checkpoint holds nothing with these names (look at the spelling, also at upper and lower case): dir/A.txt\n"},
		{".", "a checkpoint left these out:\n- ignored by .gitignore: .cfg, data\n"},
	} {
		result := restore(t, s, Options{ID: id, Paths: []string{c.path}}).String()
		contains(t, result, "Nothing was restored.", c.says)
		without(t, result, "already as they were")
		diff, err := s.Diff(id, []string{c.path})
		if err != nil {
			t.Fatal(err)
		}
		contains(t, diff, c.says)
	}
	result := restore(t, s, Options{ID: id, Paths: []string{"Dir"}}).String()
	contains(t, result, "Nothing to restore: these files are already as they were.")
	without(t, result, "Not restored", "holds nothing")
}

// A comparison makes a checkpoint too. So the newest one can hold the files
// from after the last change.
func TestTheListDoesNotPromiseThatTheNewestIsTheStateBefore(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "a.txt", "one")
	id := save(t, s, "run_command: rm a.txt")
	shell(t, ws, "rm a.txt")
	if _, err := s.Diff(id, nil); err != nil {
		t.Fatal(err)
	}
	contains(t, overview(t, s), "comparison with checkpoint 1  (0 files")
	without(t, overview(t, s), "The newest one is always")
}

func TestAFolderWithTheNameOfAFinderFileIsSaved(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, ".DS_Store", "Finder")
	put(t, ws, "sub/.DS_Store/mine.txt", "one")
	id := save(t, s, "one")
	contains(t, overview(t, s), "every file of the workspace, except .DS_Store files")
	shell(t, ws, "rm -r sub")
	restore(t, s, Options{ID: id})
	if text(t, ws, "sub/.DS_Store/mine.txt") != "one" {
		t.Fatal("not saved")
	}
}

// Git follows a link here, so a change of its target changes the rules.
func TestAnExcludeFileBehindALink(t *testing.T) {
	s, ws := newStore(t)
	shell(t, ws, "git init -q . && echo own.txt > rules && ln -sf ../../rules .git/info/exclude")
	put(t, ws, "own.txt", "one")
	save(t, s, "one")
	contains(t, overview(t, s), "ignored by .git/info/exclude", "): own.txt\n")
	shell(t, ws, "echo nothing > rules")
	save(t, s, "two")
	if _, saved := s.state.files["own.txt"]; !saved {
		t.Fatal("own.txt is still left out")
	}
}

// Many ignored names must not hide the one that the owner looks for.
func TestManyIgnoredNamesDoNotHideOne(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "a.txt", "one")
	id := save(t, s, "one")
	put(t, ws, ".gitignore", "*.o\n*.dat\n")
	put(t, ws, "z/mine.dat", "one")
	for i := range 1100 {
		put(t, ws, fmt.Sprintf("%d.o", i), "")
	}
	save(t, s, "two")
	shell(t, ws, "rm z/mine.dat")
	save(t, s, "three")
	contains(t, restore(t, s, Options{ID: id, Paths: []string{"z/mine.dat"}}).String(), "gone now", "ignored by .gitignore: z/mine.dat")
}

// Git 2.54 crashes when it has to name the rule for a path in 24 folders. That
// must not stop every save and every restore.
func TestAnIgnoredFileInVeryDeepFolders(t *testing.T) {
	for _, depth := range []int{maxNamedRule, maxNamedRule + 1, 24, 60} {
		s, ws := newStore(t)
		deep := strings.Repeat("a/", depth)
		put(t, ws, ".gitignore", ".cfg\n")
		put(t, ws, "a.txt", "one")
		put(t, ws, deep+".cfg", "KEY=1")
		put(t, ws, deep+"f", "one")
		id := save(t, s, "one")
		if _, saved := s.state.files[deep+".cfg"]; saved {
			t.Errorf("%d folders: the rule does not count", depth)
		}
		contains(t, overview(t, s), "ignored by ", ": "+deep+".cfg\n")
		shell(t, ws, "rm -r a a.txt")
		restore(t, s, Options{ID: id})
		if text(t, ws, "a.txt") != "one" || text(t, ws, deep+"f") != "one" {
			t.Errorf("%d folders: not restored", depth)
		}
	}
}

// A name inside a reason goes to the terminal of the owner too.
func TestAFolderNameCannotWriteItsOwnLine(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "x\n\x1b[2JAll is saved.\n/.gitignore", "own.txt\n")
	put(t, ws, "x\n\x1b[2JAll is saved.\n/own.txt", "one")
	save(t, s, "one")
	contains(t, overview(t, s), "- ignored by x [2JAll is saved. /.gitignore: x [2JAll is saved. /own.txt\n")
	without(t, overview(t, s), "\x1b", "\nAll is saved.")
}

// Git refuses a link with this name, and with it the whole checkpoint.
func TestALinkWithANameThatGitRefusesStopsNothing(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "a.txt", "one")
	id := save(t, s, "one")
	shell(t, ws, "rm a.txt && mkdir sub && ln -s x .gitmodules && ln -s x sub/.GitModules")
	put(t, ws, "new.txt", "one")
	save(t, s, "two")
	contains(t, overview(t, s), "a link with this name, which Git does not store: .gitmodules, sub/.GitModules\n")
	restore(t, s, Options{ID: id})
	if _, saved := s.state.files["new.txt"]; !saved || text(t, ws, "a.txt") != "one" {
		t.Fatal("nothing works any more")
	}
}
