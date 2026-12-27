package checkpoint

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// gitRepo makes a workspace with one commit in it.
func gitRepo(t *testing.T) (*Store, string) {
	t.Helper()
	s, ws := newStore(t)
	put(t, ws, "f.txt", "base")
	put(t, ws, "d/a.txt", "a")
	shell(t, ws, "git init -q . && git config maintenance.auto false && git add . && git commit -qm first")
	return s, ws
}

// otherGitRepo is gitRepo for tests that run at the same time.
func otherGitRepo(t *testing.T, setup string) (*Store, string) {
	t.Helper()
	ws := filepath.Join(t.TempDir(), "ws")
	put(t, ws, "f.txt", "base")
	shell(t, ws, "git init -q -b main . && git config maintenance.auto false && git add . && git commit -qm first")
	shell(t, ws, setup)
	return &Store{workspace: ws, dir: t.TempDir(), lists: map[string]listing{}}, ws
}

// newHistory acts like a command in the sandbox: it can empty .git and start
// again, but the folder itself stays.
const newHistory = "find .git -mindepth 1 -delete && git init -q . && git add . && git commit -qm new"

func deleteOldCheckpoints(t *testing.T, s *Store) {
	t.Helper()
	list, err := s.list(refDir)
	if err == nil {
		err = errors.Join(s.drop(list[1:]), s.tidyGit())
	}
	if err != nil {
		t.Fatal(err)
	}
}

// makeOld acts as if all versions of .git were made more than 30 days ago.
func makeOld(t *testing.T, s *Store) {
	t.Helper()
	past := time.Now().Add(-keepFor - time.Hour)
	for _, v := range s.gitVersions(gitDir(".")) {
		if err := os.Chtimes(filepath.Join(s.dir, v.name), past, past); err != nil {
			t.Fatal(err)
		}
	}
}

func TestANewHistoryDoesNotPushOutTheOldOne(t *testing.T) {
	s, ws := gitRepo(t)
	shell(t, ws, "echo work > f.txt && git commit -qam unpushed")
	id := save(t, s, "rm -rf .git; git init")
	shell(t, ws, newHistory)
	for i := range 6 {
		save(t, s, "git commit")
		shell(t, ws, fmt.Sprintf("echo %d > n; git add . ; git commit -qm new%d", i, i))
	}
	result := restore(t, s, Options{ID: id, Paths: []string{".git"}})
	if log := shell(t, ws, "git log --oneline && git fsck"); !strings.Contains(log, "unpushed") {
		t.Fatalf("the commit is lost: %s", log)
	}
	if got := result.String(); !strings.Contains(got, ".git is back as it was at checkpoint 1.") {
		t.Fatalf("text: %s", got)
	}

	// The same after so many checkpoints that the first one is deleted.
	shell(t, ws, newHistory)
	save(t, s, "more")
	deleteOldCheckpoints(t, s)
	if _, err := s.Restore(Options{ID: id}); err == nil {
		t.Fatal("checkpoint 1 is still there")
	}
	list, _, err := s.List()
	if err != nil || !strings.Contains(Overview(ws, list, nil, 1), "still saved, because it can have commits that later ones do not have: ") || !strings.Contains(Overview(ws, list, nil, 1), " 1 (20") {
		t.Fatalf("the list does not name the .git folder that is left: %v %+v", err, list)
	}
	restore(t, s, Options{ID: id, Paths: []string{".git"}})
	if log := shell(t, ws, "git log --oneline && git fsck"); !strings.Contains(log, "unpushed") {
		t.Fatalf("the commit is lost: %s", log)
	}
}

func TestALostBranchOutlivesItsCheckpoint(t *testing.T) {
	s, ws := gitRepo(t)
	shell(t, ws, "git worktree add -q -b wip wt && cd wt && echo x > x && git add x && git commit -qm wip && cd .. && git worktree remove wt")
	id := save(t, s, "git branch -D wip")
	for i := range 4 {
		shell(t, ws, fmt.Sprintf("git branch -D wip 2>/dev/null; echo %d > f.txt; git commit -qam more", i))
		save(t, s, "more")
	}
	deleteOldCheckpoints(t, s)
	if n := len(s.gitVersions(gitDir("."))); n != 2 {
		t.Fatalf("%d versions, want the newest one and the one with the lost branch", n)
	}
	restore(t, s, Options{ID: id, Paths: []string{".git"}})
	if log := shell(t, ws, "git log --oneline wip"); !strings.Contains(log, "wip") {
		t.Fatalf("log: %s", log)
	}
	// It does not stay for ever.
	put(t, ws, "f.txt", "later")
	save(t, s, "later")
	makeOld(t, s)
	deleteOldCheckpoints(t, s)
	if n := len(s.gitVersions(gitDir("."))); n != 1 {
		t.Fatalf("%d versions after 30 days, want 1", n)
	}
}

func TestARestoreOfGitCanBeUndone(t *testing.T) {
	s, ws := gitRepo(t)
	id := save(t, s, "one")
	put(t, ws, "f.txt", "STAGED")
	shell(t, ws, "git add f.txt")
	put(t, ws, "f.txt", "WORKTREE")
	put(t, ws, ".git/hooks/pre-commit", "owner hook")
	put(t, ws, ".git/info/exclude", "owner exclude")
	result := restore(t, s, Options{ID: id, Paths: []string{".git"}})
	if got := shell(t, ws, "git show :f.txt"); got != "base" {
		t.Fatalf("staged after the restore: %q", got)
	}
	want := fmt.Sprintf("To undo this, restore checkpoint %d with the path %q.", result.Undo, ".git")
	if got := result.String(); !strings.Contains(got, want) || strings.Contains(got, "To undo this restore") {
		t.Fatalf("text %q, want %q", got, want)
	}
	if _, err := s.Restore(Options{ID: id, Paths: []string{".git/index"}}); err == nil || !strings.Contains(err.Error(), "Restore the path .git.") {
		t.Errorf("a part of .git: %v", err)
	}
	restore(t, s, Options{ID: result.Undo, Paths: []string{".git"}})
	if got := shell(t, ws, "git show :f.txt"); got != "STAGED" {
		t.Errorf("staged after the undo: %q", got)
	}
	if text(t, ws, ".git/hooks/pre-commit") != "owner hook" || text(t, ws, ".git/info/exclude") != "owner exclude" {
		t.Error("the hook or the exclude file did not come back")
	}
	if text(t, ws, "f.txt") != "WORKTREE" {
		t.Error("a restore of .git changed a file of the project")
	}
	if left := shell(t, ws, "ls -A"); strings.Contains(left, ".restore") {
		t.Errorf("left in the project: %s", left)
	}
}

func TestEachKindOfGitWorkIsSaved(t *testing.T) {
	const submodule = "git init -q ../lib && git -C ../lib commit -q --allow-empty -m lib && git -c protocol.file.allow=always submodule --quiet add --name %[1]s ../lib lib && git commit -qm sub"
	const subCommit = "git -C lib checkout -q -b feat && echo work > lib/l.txt && git -C lib add . && git -C lib commit -qm work"
	const subShow = "git -C lib log --oneline feat && git -C lib show feat:l.txt && git -C lib fsck"
	for name, step := range map[string]struct{ before, work, show, want string }{
		"staged file":          {"", "echo A > f.txt; git add f.txt; echo B > f.txt", "git show :f.txt", "A\n"},
		"second stash":         {"", "echo A > f.txt; git stash -q; echo B > f.txt; git stash -q", "git show stash@{1}:f.txt", "A\n"},
		"info/exclude":         {"", "echo mine > .git/info/exclude", "cat .git/info/exclude", "mine\n"},
		"commit in submodule":  {fmt.Sprintf(submodule, "lib"), subCommit, subShow, "work\n"},
		"submodule 'objects'":  {fmt.Sprintf(submodule, "objects"), subCommit, subShow, "work\n"},
		"submodule in folders": {fmt.Sprintf(submodule, "a/b/lib"), subCommit, subShow, "work\n"},
		"detached worktree":    {"git worktree add -q --detach wt; echo wt > .git/info/exclude", "cd wt; echo A > f.txt; git commit -qam x", "git -C wt show HEAD:f.txt", "A\n"},
		"branch 'objects/aa'":  {"git branch objects/aa", "echo A > f.txt; git commit -qam x; git branch -f objects/aa", "git show objects/aa:f.txt", "A\n"},
		"git maintenance":      {"", "echo A > f.txt; git commit -qam x; git maintenance run --task=loose-objects; git maintenance run --task=loose-objects; ls .git/objects/pack | grep -q loose-", "git show HEAD:f.txt; git fsck", "A\n"},
		"packed refs":          {"git gc -q", "echo A > f.txt; git commit -qam x; git gc -q --prune=now", "git show HEAD:f.txt; git fsck", "A\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ws := filepath.Join(t.TempDir(), "ws")
			put(t, ws, "f.txt", "base")
			shell(t, ws, "git init -q . && git config maintenance.auto false && git add . && git commit -qm first")
			shell(t, ws, step.before)
			s := &Store{workspace: ws, dir: t.TempDir(), lists: map[string]listing{}}
			save(t, s, "one")
			shell(t, ws, step.work)
			before := shell(t, ws, step.show)
			id := save(t, s, "rm -rf .git")
			shell(t, ws, "rm -rf .git lib")
			result := restore(t, s, Options{ID: id})
			if got := shell(t, ws, step.show); got != before || !strings.Contains(got, step.want) {
				t.Fatalf("got %q, before %q\n%s", got, before, result)
			}
		})
	}
}

func TestADamagedGitFolderIsNoticed(t *testing.T) {
	for name, damage := range map[string]string{
		"no refs":           "rm -rf .git/refs",
		"HEAD with garbage": "echo garbage > .git/HEAD",
		"empty HEAD":        ": > .git/HEAD",
		"no index":          "rm .git/index",
		"no packed-refs":    "rm .git/packed-refs",
		"no config":         "rm .git/config",
		"no branch file":    "rm .git/refs/heads/topic",
		"no packs":          "rm -rf .git/objects/pack",
		"one object gone":   "o=$(git rev-parse HEAD:f.txt); rm -f .git/objects/$(echo $o | cut -c1-2)/$(echo $o | cut -c3-)",
		"empty objects":     "find .git/objects -type f -exec chmod u+w {} + ; find .git/objects -type f | while read f; do : > $f; done",
		"no objects":        "rm -rf .git/objects",
		"a file":            "rm -rf .git; echo garbage > .git",
		"no refs, packed":   "git pack-refs --all; true SAVE; rm -rf .git/refs",
		"other objects":     "mv .git/objects other; mkdir -p .git/objects/info; echo $PWD/other > .git/objects/info/alternates; rm -rf other",
		"objects as a link": "mv .git/objects other; ln -s ../other .git/objects; rm -rf other",
		"pipe as an object": "find .git/objects -type f -delete; mkfifo .git/objects/aa",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ws := t.TempDir()
			put(t, ws, "f.txt", "base")
			put(t, ws, "gone.txt", "x")
			shell(t, ws, "git init -q -b main . && git config maintenance.auto false && git add . && git commit -qm c1 && git tag v1 && git gc -q && git checkout -q -b topic && echo 2 > f.txt && git commit -qam c2")
			s := &Store{workspace: ws, dir: t.TempDir(), lists: map[string]listing{}}
			id := save(t, s, "damage")
			show := "git log --oneline --all && git status --short && git fsck 2>&1 && git config maintenance.auto"
			before := shell(t, ws, show)
			for _, step := range strings.Split(damage+"; rm gone.txt", "SAVE;") {
				shell(t, ws, step)
				save(t, s, "a later command")
			}
			result := restore(t, s, Options{ID: id})
			if got := shell(t, ws, show); got != before {
				t.Fatalf("got %q, before %q\n%s", got, before, result)
			}
			if got := result.String(); !strings.Contains(got, ".git is back as it was at checkpoint 1.") || text(t, ws, "gone.txt") != "x" {
				t.Fatalf("result: %s", got)
			}
		})
	}
}

// The .git file of a submodule or a linked worktree comes back with the files.
// The folder in .git that it leads to must then be there too.
func TestDamageInAPartOfGitIsNoticed(t *testing.T) {
	const submodule = "git init -q ../lib && git -C ../lib commit -q --allow-empty -m lib && git -c protocol.file.allow=always submodule --quiet add ../lib lib && git commit -qm sub"
	const worktree = "git worktree add -q wt"
	const reftable = "git refs migrate --ref-format=reftable"
	for name, step := range map[string]struct{ before, damage, show string }{
		"submodule":         {submodule, "rm -rf .git/modules lib", "git -C lib log --oneline"},
		"submodule HEAD":    {submodule, "rm .git/modules/lib/HEAD", "git -C lib log --oneline"},
		"submodule objects": {submodule, "rm -rf .git/modules/lib/objects", "git -C lib log --oneline"},
		"worktree":          {worktree, "rm -rf .git/worktrees", "git -C wt log --oneline"},
		"worktree HEAD":     {worktree, "rm .git/worktrees/wt/HEAD", "git -C wt log --oneline"},
		"reftable":          {reftable, "rm -rf .git/reftable", "git log --oneline --all"},
		"a reftable file":   {reftable, "rm .git/reftable/*.ref", "git log --oneline --all"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, ws := otherGitRepo(t, step.before)
			id := save(t, s, "damage")
			show := step.show + " 2>&1; true"
			before := shell(t, ws, show)
			shell(t, ws, step.damage)
			save(t, s, "a later command")
			result := restore(t, s, Options{ID: id})
			if got := shell(t, ws, show); got != before {
				t.Fatalf("got %q, before %q\n%s", got, before, result)
			}
		})
	}
}

func TestAnUnusedPartOfGitIsNotDamage(t *testing.T) {
	const submodule = "git init -q ../lib && git -C ../lib commit -q --allow-empty -m lib && git -c protocol.file.allow=always submodule --quiet add ../lib lib && git commit -qm sub"
	for name, step := range map[string]struct{ before, work string }{
		"worktree outside, removed": {"git worktree add -q ../out", "git worktree remove ../out"},
		"half a submodule":          {submodule + "; mkdir -p .git/modules/old/objects; echo garbage > .git/modules/old/HEAD", "true"},
		"submodule with work":       {submodule, "git -C lib commit -q --allow-empty -m more; git -C lib gc -q --prune=now"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, ws := otherGitRepo(t, step.before)
			id := save(t, s, "one")
			shell(t, ws, step.work+"; echo 2 > f.txt; git commit -qam two")
			if result := restore(t, s, Options{ID: id}); len(result.Git)+len(result.Kept) > 0 || len(result.GitLeft) != 1 {
				t.Fatalf("a good folder was replaced:\n%s", result)
			}
		})
	}
}

// A whole restore must not replace a good .git folder that only looks unusual.
func TestAGoodGitFolderIsLeftAlone(t *testing.T) {
	const commit = "git add . && git commit -qm c1 && "
	for name, script := range map[string]string{
		"no commit yet":   "git init -q .",
		"detached":        "git init -q . && " + commit + "git checkout -q --detach",
		"new branch":      "git init -q . && " + commit + "git checkout -q --orphan other",
		"packed":          "git init -q . && " + commit + "git gc -q && git pack-refs --all",
		"after git gc":    "git init -q . && " + commit + "git gc -q --prune=now",
		"sha256":          "git init -q --object-format=sha256 . && " + commit + "true",
		"reftable":        "git init -q --ref-format=reftable . && " + commit + "true",
		"shared objects":  "git init -q ../o && cd ../o && git commit -q --allow-empty -m o && git clone -q -s . ../ws/c && rm -rf ../ws/.git && mv ../ws/c/.git ../ws/",
		"shallow":         "git init -q ../o && cd ../o && git commit -q --allow-empty -m o && git commit -q --allow-empty -m p && git clone -q --depth 1 file://$PWD ../ws/c && mv ../ws/c/.git ../ws/",
		"partial":         "git init -q ../o && cd ../o && cp ../ws/f.txt . && " + commit + "git config uploadpack.allowFilter true && git clone -q -n --filter=blob:none file://$PWD ../ws/c && mv ../ws/c/.git ../ws/",
		"bare, worktrees": "git init -q --bare .git && T=$(git --git-dir=.git write-tree) && git --git-dir=.git update-ref HEAD $(git --git-dir=.git commit-tree -m x $T) && git --git-dir=.git worktree add -q wt",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ws := filepath.Join(t.TempDir(), "ws")
			put(t, ws, "f.txt", "base")
			shell(t, ws, script)
			s := &Store{workspace: ws, dir: t.TempDir(), lists: map[string]listing{}}
			save(t, s, "one")
			put(t, ws, "f.txt", "new")
			if name == "packed" { // Objects that go into a pack are not lost.
				shell(t, ws, "git commit -qam c2 && git repack -q -a -d")
			}
			id := save(t, s, "two")
			put(t, ws, "f.txt", "newer")
			before, _ := os.Stat(filepath.Join(ws, ".git"))
			result := restore(t, s, Options{ID: id})
			after, _ := os.Stat(filepath.Join(ws, ".git"))
			if len(result.Git)+len(result.Kept) > 0 || !os.SameFile(before, after) {
				t.Fatalf("a good folder was replaced:\n%s", result)
			}
			if !strings.Contains(result.String(), "Left as it is: .git") {
				t.Fatalf("text: %s", result)
			}
			// By name it comes back and works.
			show := "git log --oneline --all; git status --short 2>&1; git cat-file -e HEAD 2>&1; true"
			want := shell(t, ws, show)
			shell(t, ws, "find .git -mindepth 1 -delete")
			restore(t, s, Options{ID: id, Paths: []string{".git"}})
			if got := shell(t, ws, show); got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}

func TestTheTextSaysWhenItIsAnotherVersion(t *testing.T) {
	s, ws := gitRepo(t)
	shell(t, ws, "mv .git ../kept.git")
	before := save(t, s, "without .git")
	shell(t, ws, "mv ../kept.git .git")
	put(t, ws, "f.txt", "2")
	good := save(t, s, "with .git")
	put(t, ws, "f.txt", "3")
	same := save(t, s, "no change in .git")
	shell(t, ws, "echo garbage > .git/HEAD")
	damaged := save(t, s, "damaged")
	shell(t, ws, "rm -rf .git")
	put(t, ws, "f.txt", "4")
	none := save(t, s, "without .git")
	for _, step := range []struct {
		id    int
		paths []string
		want  string
	}{
		{good, []string{".git"}, fmt.Sprintf(".git is back as it was at checkpoint %d.", good)},
		{same, []string{".git"}, fmt.Sprintf(".git is back as it was at checkpoint %d.", same)},
		{before, []string{".git"}, fmt.Sprintf(".git is back as it was at checkpoint %d, not at checkpoint %d: the store has no copy from there.", good, before)},
		{none, []string{".git"}, fmt.Sprintf(".git is back as it was at checkpoint %d, not at checkpoint %d: the store has no copy from there.", damaged, none)},
		{damaged, nil, fmt.Sprintf(".git is back as it was at checkpoint %d. At checkpoint %d it was already damaged.", good, damaged)},
	} {
		if got := restore(t, s, Options{ID: step.id, Paths: step.paths}).String(); !strings.Contains(got, step.want) {
			t.Errorf("checkpoint %d %v: got %q, want %q", step.id, step.paths, got, step.want)
		}
	}
}

func TestAGitFolderThatCannotBeSavedIsNotReplaced(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "sub/f.txt", "base")
	shell(t, filepath.Join(ws, "sub"), "git init -q . && git add . && git commit -qm one")
	id := save(t, s, "one")
	shell(t, ws, "git rm -q --cached x 2>/dev/null; echo sub > .gitignore; rm sub/f.txt; echo owner > sub/.git/info/exclude")
	save(t, s, "two")
	save(t, s, "three")
	shell(t, ws, "echo newer > sub/.git/info/exclude")
	result := restore(t, s, Options{ID: id, Paths: []string{"sub/.git"}})
	if text(t, ws, "sub/.git/info/exclude") != "newer\n" || !strings.Contains(result.String(), "in no checkpoint") {
		t.Fatalf("an unsaved Git folder was replaced:\n%s", result)
	}
}

func TestOnlyNewObjectsAreCopied(t *testing.T) {
	for _, canClone := range []bool{true, false} {
		t.Run(fmt.Sprint("clone ", canClone), func(t *testing.T) {
			if !canClone { // A workspace on another disk.
				cloneAt = func(int, string, int, string) error { return errors.ErrUnsupported }
				defer func() { cloneAt = clone }()
			}
			s, ws := gitRepo(t)
			id := save(t, s, "one")
			kept := filepath.Join(s.dir, gitDir("."), "objects")
			first := files(t, kept)
			if !strings.Contains(first, "/objects/objects/") {
				t.Fatalf("no objects in %s", first)
			}
			shell(t, ws, "echo A > f.txt && git add f.txt")
			save(t, s, "two")
			second := files(t, kept)
			if n := strings.Count(second, "\n") - strings.Count(first, "\n"); n < 1 || n > 2 {
				t.Fatalf("%d new entries for one staged file", n)
			}
			for line := range strings.Lines(first) {
				if !strings.Contains(line, "/objects/objects ") && !strings.HasSuffix(filepath.Dir(strings.Fields(line)[0]), "/objects/objects") && !strings.Contains(second, line) {
					t.Fatalf("written again: %s", line)
				}
			}
			// "git gc" moves the loose objects out. The old version still needs them.
			shell(t, ws, "git commit -qm two && git reflog expire --expire=now --all && git gc -q --prune=now")
			save(t, s, "three")
			if gone := s.goneObjects(gitDir(".")); len(gone) != 1 {
				t.Fatalf("gone %v", gone)
			}
			restore(t, s, Options{ID: id, Paths: []string{".git"}})
			if got := shell(t, ws, "git fsck && git show HEAD:f.txt && ls .git/refs/heads"); !strings.Contains(got, "base") {
				t.Fatalf("got %q", got)
			}
			shell(t, ws, "git gc -q --prune=now")
			save(t, s, "four")
			deleteOldCheckpoints(t, s)
			shell(t, ws, "echo x > x; git add x")
			save(t, s, "five")
			makeOld(t, s)
			deleteOldCheckpoints(t, s)
			if gone := s.goneObjects(gitDir(".")); len(gone) != 0 {
				t.Fatalf("objects that no version needs are still there: %v", gone)
			}
		})
	}
}

// Rights and flags must not stop a later save, and a lock must not come back.
func TestOddFilesInTheGitFolderDoNotStopASave(t *testing.T) {
	s, ws := gitRepo(t)
	object := strings.TrimSpace(shell(t, ws, "find .git/objects -type f | head -1"))
	shell(t, ws, "touch .git/index.lock .git/refs/heads/$(git branch --show-current).lock .git/immutable; mkdir -p .git/modules/closed; chmod 000 .git/modules/closed; mkfifo .git/pipe .git/refs/pipe; mkdir .git/closed; chmod 000 .git/closed; chmod 555 .git/hooks "+filepath.Dir(object))
	shell(t, ws, "chflags uchg .git/immutable "+object+" 2>/dev/null || true")
	defer shell(t, ws, "chflags -R nouchg .git 2>/dev/null; chmod -R u+rwx .git")
	id := save(t, s, "one")
	if list, _ := s.list(refDir); len(list[0].Repos) != 1 || !strings.Contains(fmt.Sprint(list[0].Skipped), "a part cannot be read") {
		t.Fatalf("facts: %+v", list[0])
	}
	shell(t, ws, "chflags nouchg "+object+" 2>/dev/null; chmod 755 "+filepath.Dir(object)+"; mv "+object+" kept; rm .git/index.lock .git/refs/heads/*.lock; echo x > .git/new")
	save(t, s, "an object is gone")
	shell(t, ws, "mv kept "+object+"; chflags nouchg .git/immutable 2>/dev/null; echo y > .git/new")
	save(t, s, "it is back")
	deleteOldCheckpoints(t, s)
	put(t, ws, "f.txt", "x")
	id = save(t, s, "last")
	shell(t, ws, "chmod -R u+rwx .git; rm -rf .git")
	restore(t, s, Options{ID: id})
	if got := shell(t, ws, "git fsck && git commit -qam more && git log --oneline"); !strings.Contains(got, "more") {
		t.Fatalf("got %q", got)
	}
}

// One large file must not push out the versions with staged files.
func TestTheNewestVersionsStayWhateverTheirSize(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("without the clones of a Mac, a Git folder of this size is left out")
	}
	s, ws := gitRepo(t)
	shell(t, ws, "echo A > f.txt; git add f.txt; echo B > f.txt")
	id := save(t, s, "one")
	shell(t, ws, "git reset -q; git reflog expire --expire=now --all; mkdir .git/x; dd if=/dev/zero of=.git/x/large bs=1 count=0 seek=1073741824 2>/dev/null")
	for i := range minVersions {
		put(t, ws, ".git/x/n", fmt.Sprint(i))
		save(t, s, "more")
	}
	list := func() int { return len(s.gitVersions(gitDir("."))) }
	before := list()
	if err := s.tidyGit(); err != nil {
		t.Fatal(err)
	}
	if before != minVersions+1 || list() != minVersions {
		t.Fatalf("%d versions, then %d", before, list())
	}
	// The first version is gone now, and the text says so.
	if got := restore(t, s, Options{ID: id, Paths: []string{".git"}}).String(); !strings.Contains(got, "not at checkpoint 1") {
		t.Fatalf("text: %s", got)
	}
}

func TestARestoreThatWasKilledLeavesNothing(t *testing.T) {
	s, ws := gitRepo(t)
	id := save(t, s, "one")
	left := ".restore-ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	shell(t, ws, "cp -R .git "+left+" && rm -rf .git") // Killed between the two renames.
	s = reopen(ws)
	save(t, s, "after the restart")
	for name := range s.state.files {
		if strings.HasPrefix(name, ".restore") {
			t.Fatalf("saved as a normal file: %s", name)
		}
	}
	restore(t, s, Options{ID: id})
	save(t, s, "the next change")
	if got := shell(t, ws, "git status --short; ls -A"); strings.Contains(got, ".restore") {
		t.Fatalf("left in the project: %s", got)
	}
}

func TestGitGCDoesNotKeepOldPacks(t *testing.T) {
	s, ws := gitRepo(t)
	shell(t, ws, "dd if=/dev/urandom of=random bs=1048576 count=1 2>/dev/null; git add random; git commit -qm random")
	for i := range 6 {
		shell(t, ws, fmt.Sprintf("echo %d > f.txt; git commit -qam c%d; git repack -adq", i, i))
		save(t, s, "git gc")
	}
	deleteOldCheckpoints(t, s)
	dir := filepath.Join(s.dir, gitDir("."))
	if n, gone := len(s.gitVersions(gitDir("."))), s.goneObjects(gitDir(".")); n != 1 || len(gone) != 0 || size(dir) > 2<<20 {
		t.Fatalf("%d versions, lost objects %v, %d bytes, although the newest version has every commit", n, gone, size(dir))
	}
	if list, _, _ := s.List(); len(list) != 1 {
		t.Fatalf("list %+v", list)
	}
}

// Files that hold nothing of value go when they are too large. An object that
// the project lost stays, whatever way it was lost.
func TestLargeJunkDoesNotPushOutLostHistory(t *testing.T) {
	const pack = "git reflog expire --expire=now --all; git repack -adq"
	for name, step := range map[string]struct{ before, damage string }{
		"new history":           {"true", newHistory},
		"new history, packed":   {pack, newHistory},
		"half an object":        {"true", "f=.git/objects/$(git rev-parse HEAD | sed 's|^..|&/|'); chmod u+w $f; echo x > $f"},
		"pack without index":    {pack, "rm -f .git/objects/pack/pack-*.idx"},
		"index without pack":    {pack, "find .git/objects/pack -name 'pack-*.pack' ! -name pack-junk.pack -delete"},
		"index first, then all": {pack, "rm -f .git/objects/pack/pack-*.idx; true SAVE; rm -f .git/objects/pack/*"},
	} {
		t.Run(name, func(t *testing.T) {
			s, ws := gitRepo(t)
			shell(t, ws, "echo work > f.txt && git commit -qam unpushed; "+step.before)
			save(t, s, "one")
			shell(t, ws, "dd if=/dev/zero of=.git/objects/pack/pack-junk.pack bs=1 count=0 seek=3221225472 2>/dev/null; touch .git/x")
			save(t, s, "two")
			for _, part := range strings.Split(step.damage, "SAVE;") {
				shell(t, ws, part)
				put(t, ws, ".git/z", part)
				save(t, s, "damage")
			}
			shell(t, ws, "rm -f .git/objects/pack/pack-junk.pack; touch .git/x")
			clear(s.state.gits)
			save(t, s, "no junk")
			deleteOldCheckpoints(t, s)
			if n := size(filepath.Join(s.dir, "git")); n > 2<<30 {
				t.Fatalf("%d bytes of lost objects", n)
			}
			left := s.onlyGit()
			if len(left) == 0 {
				t.Fatal("no version with the commit is left")
			}
			got := restore(t, s, Options{ID: left[len(left)-1].ID, Paths: []string{".git"}}).String()
			if strings.Contains(got, "rights of files") || strings.Contains(got, "Nothing is known") {
				t.Fatalf("text about files that nobody asked for: %s", got)
			}
			if log := shell(t, ws, "git log --oneline && git fsck"); !strings.Contains(log, "unpushed") {
				t.Fatalf("the commit is lost: %s", log)
			}
		})
	}
}

// A part that nobody can read is in no version, so the folder must stay.
func TestAGitFolderThatIsOnlyPartlySavedIsNotReplaced(t *testing.T) {
	s, ws := gitRepo(t)
	if err := exec.Command("chmod", "+a", "everyone deny read", filepath.Join(ws, ".git/description")).Run(); err != nil {
		t.Skip("only on a Mac")
	}
	id := save(t, s, "one")
	if again := save(t, s, "nothing changed"); again != id {
		t.Fatalf("a second checkpoint %d without a change", again)
	}
	s = reopen(ws)
	if got := restore(t, s, Options{ID: id, Paths: []string{".git"}}).String(); !strings.Contains(got, "only a part of it") {
		t.Fatalf("text: %s", got)
	}
	if log := shell(t, ws, "ls -le .git/description; git log --oneline"); !strings.Contains(log, "deny read") || !strings.Contains(log, "first") {
		t.Fatalf("replaced: %s", log)
	}
}

func TestTheNumberOfGitFilesIsLimited(t *testing.T) {
	s, ws := gitRepo(t)
	shell(t, ws, fmt.Sprintf("mkdir real; for i in $(seq -w 1 %d); do mkdir m$i; echo 'gitdir: ../real' > m$i/.git; done", maxGitFiles+1))
	save(t, s, "one")
	list, err := s.list(refDir)
	if err != nil || len(list[0].Repos) != maxGitFiles+1 || !strings.Contains(fmt.Sprint(list[0].Skipped), "only the first") {
		t.Fatalf("%v, %d saved, skipped %v", err, len(list[0].Repos), list[0].Skipped)
	}
}

// Rights and flags in .git must not stop the restore of the other files.
func TestARestoreGoesOnWhenGitCannotBeReplaced(t *testing.T) {
	for name, step := range map[string]struct {
		damage, want string
		repaired     bool
	}{
		"unreadable folder": {"chmod 000 .git/refs", "restore it by its path", false},
		"closed .git":       {"chmod 000 .git", "restore it by its path", false},
		"closed folder":     {"rm .git/HEAD; mkdir -p .git/x/y; chmod 555 .git/x", ".git is back", true},
		"immutable file":    {"rm .git/HEAD; chflags uchg .git/index", ".git is back", true},
		"immutable folder":  {"rm .git/HEAD; chflags uchg .git", "Not restored", false},
	} {
		t.Run(name, func(t *testing.T) {
			s, ws := gitRepo(t)
			if strings.Contains(step.damage, "chflags") {
				if _, err := os.Stat("/usr/bin/chflags"); err != nil {
					t.Skip("only on a Mac")
				}
			}
			t.Cleanup(func() { shell(t, ws, "chflags -R nouchg . 2>/dev/null; chmod -R u+rwx .") })
			id := save(t, s, "one")
			shell(t, ws, step.damage+"; rm d/a.txt")
			result := restore(t, s, Options{ID: id})
			if text(t, ws, "d/a.txt") != "a" {
				t.Fatalf("the files did not come back:\n%s", result)
			}
			if got := result.String(); !strings.Contains(got, step.want) {
				t.Fatalf("got %q, want %q", got, step.want)
			}
			if step.want == "Not restored" { // Only the owner can take the flag away from the folder itself.
				shell(t, ws, "chflags nouchg .git")
			}
			if !step.repaired {
				restore(t, s, Options{ID: id, Paths: []string{".git"}})
			}
			if got := shell(t, ws, "git log --oneline; ls -A"); !strings.Contains(got, "first") || strings.Contains(got, ".restore") {
				t.Fatalf("got %q", got)
			}
		})
	}
}

// A restore of a workspace that is too large looks only at known files. The Git
// folder is one of them.
func TestTheGitFolderComesBackWhenTheWorkspaceIsTooLarge(t *testing.T) {
	s, ws := gitRepo(t)
	id := save(t, s, "one")
	setLimits(t, 5, maxAllBytes)
	shell(t, ws, "git branch work; mkdir many; for i in 1 2 3 4 5 6 7 8; do echo $i > many/$i; done")
	refused(t, s)
	put(t, ws, ".gitignore", "/many/\n")
	two := save(t, s, "two")
	put(t, ws, ".gitignore", "")
	shell(t, ws, "rm -rf .git f.txt")
	got := restore(t, s, Options{ID: two}).String()
	if out := shell(t, ws, "git branch; cat f.txt; ls many"); !strings.Contains(out, "work") || !strings.Contains(out, "8") {
		t.Fatalf("after the restore: %s\n%s", out, got)
	}
	shell(t, ws, "rm -rf .git")
	put(t, ws, ".gitignore", "")
	restore(t, s, Options{ID: id, Paths: []string{".git"}})
	if out := shell(t, ws, "git log --oneline; git branch"); strings.Contains(out, "work") || !strings.Contains(out, "master") && !strings.Contains(out, "main") {
		t.Fatalf("after the restore of the older .git: %s", out)
	}
}

// The program can be killed when a version is saved and its checkpoint is not.
// The next save must then make that checkpoint: a later version with the same
// number would delete the only copy of the staged file.
func TestAVersionWithoutItsCheckpointIsNotOverwritten(t *testing.T) {
	s, ws := otherGitRepo(t, "true")
	save(t, s, "one")
	shell(t, ws, "git update-index --add --cacheinfo 100644,$(echo STAGED | git hash-object -w --stdin),g.txt")
	if err := s.locked(func() error {
		root, err := os.OpenRoot(ws)
		if err != nil {
			return err
		}
		defer root.Close()
		now, err := s.look(root, view{})
		if err == nil {
			_, err = s.saveGitFolders(root, now, s.state.id+1)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s = &Store{workspace: ws, dir: s.dir, lists: map[string]listing{}}
	id := save(t, s, "git reset")
	shell(t, ws, "git reset -q")
	save(t, s, "the next change")
	restore(t, s, Options{ID: id, Paths: []string{".git"}})
	if got := shell(t, ws, "git show :g.txt 2>&1; true"); got != "STAGED\n" {
		t.Fatalf("the staged file is lost: %q", got)
	}
}

func TestNewRepositoriesDoNotPushOutASavedOne(t *testing.T) {
	s, ws := otherGitRepo(t, "git init -q deep/lib; git -C deep/lib commit -q --allow-empty -m one")
	save(t, s, "one")
	shell(t, ws, fmt.Sprintf("for i in $(seq 1 %d); do git init -q a$i; done; git -C deep/lib commit -q --allow-empty -m OWNER", maxGitFolders))
	s = &Store{workspace: ws, dir: s.dir, lists: map[string]listing{}} // The same after a restart.
	id := save(t, s, "rm")
	shell(t, ws, "rm -rf deep/lib/.git")
	save(t, s, "later")
	restore(t, s, Options{ID: id, Paths: []string{"deep/lib/.git"}})
	if got := shell(t, ws, "git -C deep/lib log --oneline"); !strings.Contains(got, "OWNER") {
		t.Fatalf("the commit is lost: %q", got)
	}
}

// Git can take objects from another folder. A commit that was made after a
// command moved them needs both the new objects and the moved ones.
func TestObjectsThatWereMovedElsewhereComeBack(t *testing.T) {
	s, ws := otherGitRepo(t, "true")
	save(t, s, "one")
	shell(t, ws, "mkdir node_modules; mv .git/objects node_modules/o; mkdir -p .git/objects/info; echo $PWD/node_modules/o > .git/objects/info/alternates")
	save(t, s, "two")
	if _, skipped, _ := s.List(); !strings.Contains(fmt.Sprint(skipped), "{.git/objects "+whyGitLink+"}") {
		t.Errorf("the list does not name the place: %v", skipped)
	}
	put(t, ws, "f.txt", "2")
	shell(t, ws, "git commit -qam OWNER")
	id := save(t, s, "rm")
	shell(t, ws, "rm -rf node_modules")
	restore(t, s, Options{ID: id, Paths: []string{".git"}})
	if got := shell(t, ws, "git log --oneline 2>/dev/null; true"); !strings.Contains(got, "OWNER") || !strings.Contains(got, "first") {
		t.Fatalf("log: %q", got)
	}
}

// A command can delete the names of a commit one after the other, with many
// changes in between: the branch, then the log, then the objects.
func TestACommitIsKeptWhenItsLastNameGoes(t *testing.T) {
	s, ws := otherGitRepo(t, "git checkout -q -b wip; echo wip > f.txt; git commit -qam wip; git checkout -q main")
	commit := strings.TrimSpace(shell(t, ws, "git rev-parse wip"))
	save(t, s, "one")
	for i, step := range []string{"git branch -D wip; git commit -q --allow-empty -m " + commit, "git reflog expire --expire=now --all", "git gc -q --prune=now"} {
		shell(t, ws, step)
		save(t, s, step)
		put(t, ws, "n", fmt.Sprint(i))
		save(t, s, "more")
		deleteOldCheckpoints(t, s)
	}
	for _, left := range s.onlyGit() {
		restore(t, s, Options{ID: left.ID, Paths: []string{".git"}})
		if names := shell(t, ws, "git log --all --reflog --format=%H 2>&1; true"); strings.Contains(names, commit) {
			return
		}
	}
	t.Fatalf("no version names the commit: %v", s.onlyGit())
}

// The 30 days must not depend on a file time that a command can set.
func TestAGitFileDoesNotShortenTheTimeOfAFolder(t *testing.T) {
	for _, fake := range []string{
		"echo 'gitdir: x' > lib/.git; touch -t 200101010101 lib/.git",
		"ln -s nowhere lib/.git; touch -h -t 200101010101 lib/.git",
	} {
		s, ws := otherGitRepo(t, "git init -q lib; git -C lib commit -q --allow-empty -m LIB")
		id := save(t, s, "one")
		shell(t, ws, "rm -rf lib/.git; "+fake)
		save(t, s, "two")
		put(t, ws, "f.txt", "2")
		save(t, s, "three")
		deleteOldCheckpoints(t, s)
		if _, err := s.Restore(Options{ID: id, Paths: []string{"lib/.git"}}); err != nil {
			t.Fatalf("%s: %v", fake, err)
		}
		if got := shell(t, ws, "git -C lib log --oneline"); !strings.Contains(got, "LIB") {
			t.Fatalf("%s: the commit is lost: %q", fake, got)
		}
	}
}

// The next "git init" by a command can use the other kind of IDs.
func TestAHistoryWithOtherIDsIsNotMixedIn(t *testing.T) {
	for _, formats := range [][2]string{{"sha1", "sha256"}, {"sha256", "sha1"}} {
		s, ws := otherGitRepo(t, "rm -rf .git; git init -q --object-format="+formats[0]+" .; git add .; git commit -qm old; git repack -adq; git commit -q --allow-empty -m loose")
		id := save(t, s, "rm -rf .git; git init")
		shell(t, ws, "find .git -mindepth 1 -delete; git init -q --object-format="+formats[1]+" .; git add .; git commit -qm new; git repack -adq; git commit -q --allow-empty -m loose2")
		save(t, s, "more")
		restore(t, s, Options{ID: id, Paths: []string{".git"}})
		if got := shell(t, ws, "git fsck 2>&1; git gc -q 2>&1; git log --format=%s"); got != "loose\nold\n" {
			t.Errorf("%v: %q", formats, got)
		}
	}
}

// A command can close a folder of objects before a save, and delete it later.
func TestObjectsThatCouldNotBeReadStayWithTheirVersion(t *testing.T) {
	s, ws := otherGitRepo(t, "true")
	save(t, s, "one")
	shell(t, ws, "chmod 000 .git/objects/??; echo owner > .git/info/exclude")
	id := save(t, s, "closed")
	shell(t, ws, "chmod 700 .git/objects/??; rm -rf .git/objects/??")
	save(t, s, "deleted")
	deleteOldCheckpoints(t, s)
	restore(t, s, Options{ID: id, Paths: []string{".git"}})
	if got := shell(t, ws, "git fsck 2>&1; git log --oneline 2>&1; cat .git/info/exclude"); !strings.Contains(got, "first") || !strings.HasSuffix(got, "owner\n") {
		t.Fatalf("got %q", got)
	}
}
