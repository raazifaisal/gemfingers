package checkpoint

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// newStore makes a workspace and a server data folder, and forgets all open
// stores, as after a restart.
func newStore(t *testing.T) (*Store, string) {
	t.Helper()
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	ws := t.TempDir()
	return reopen(ws), ws
}

func reopen(ws string) *Store {
	openMu.Lock()
	clear(opened)
	openMu.Unlock()
	return Open(ws)
}

func put(t *testing.T, ws, name, text string) {
	t.Helper()
	target := filepath.Join(ws, name)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func text(t *testing.T, ws, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(ws, name))
	if err != nil {
		return "<" + errorKind(err) + ">"
	}
	return string(raw)
}

func errorKind(err error) string {
	if os.IsNotExist(err) {
		return "missing"
	}
	return err.Error()
}

func save(t *testing.T, s *Store, reason string) int {
	t.Helper()
	if err := s.Save(reason); err != nil {
		t.Fatal(err)
	}
	return s.state.id
}

func restore(t *testing.T, s *Store, opt Options) Result {
	t.Helper()
	result, err := s.Restore(opt)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// files describes every file in the store, to prove that nothing was written.
func files(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.Walk(dir, func(name string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		fmt.Fprintln(&b, name, info.Size(), info.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func shell(t *testing.T, dir, script string) string {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@localhost", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@localhost", "GIT_CONFIG_GLOBAL="+os.DevNull)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", script, err, out)
	}
	return string(out)
}

func TestARecursiveDeleteCanBeUndone(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "src/a.go", "package a\r\n") // Line ends must survive.
	put(t, ws, "src/deep/b.bin", "\x00\xff\x01")
	put(t, ws, "odd \"name\"\nline\\.txt", "odd")
	put(t, ws, ":(glob)x", "magic")
	put(t, ws, "git~1", "short")
	put(t, ws, "run.sh", "#!/bin/sh\n")
	put(t, ws, "key.pem", "private")
	put(t, ws, "empty", "")
	for name, mode := range map[string]os.FileMode{"run.sh": 0o755, "key.pem": 0o600} {
		if err := os.Chmod(filepath.Join(ws, name), mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("src/a.go", filepath.Join(ws, "link")); err != nil {
		t.Fatal(err)
	}
	id := save(t, s, "run_command: rm -rf src")
	shell(t, ws, `rm -rf ./* && mkdir -p src && echo other > src/a.go`)
	result := restore(t, s, Options{ID: id})
	if len(result.Restored) != 9 || len(result.Kept) > 0 {
		t.Fatalf("result %+v", result)
	}
	for name, want := range map[string]string{
		"src/a.go": "package a\r\n", "src/deep/b.bin": "\x00\xff\x01", "odd \"name\"\nline\\.txt": "odd",
		":(glob)x": "magic", "git~1": "short", "link": "package a\r\n", "empty": "",
	} {
		if got := text(t, ws, name); got != want {
			t.Errorf("%q holds %q, want %q", name, got, want)
		}
	}
	for name, want := range map[string]os.FileMode{"run.sh": 0o755, "key.pem": 0o600} {
		if info, err := os.Stat(filepath.Join(ws, name)); err != nil || info.Mode().Perm() != want {
			t.Errorf("%s has mode %v, want %v (%v)", name, info.Mode().Perm(), want, err)
		}
	}
	if link, err := os.Readlink(filepath.Join(ws, "link")); err != nil || link != "src/a.go" {
		t.Errorf("link %q %v", link, err)
	}
	// The restore itself can be undone.
	restore(t, s, Options{ID: result.Undo})
	if got := text(t, ws, "src/a.go"); got != "other\n" {
		t.Errorf("after undo: %q", got)
	}
}

func TestNoChangeWritesNothing(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "a.txt", "one")
	put(t, ws, ".gitignore", "*.log\n")
	put(t, ws, "x.log", "ignored")
	put(t, ws, "private/key.pem", "secret")
	shell(t, ws, "git init -q . && git add . && git commit -qm one && chmod 600 private/key.pem && chmod 700 private")
	if err := os.Mkdir(filepath.Join(ws, "empty-folder"), 0o755); err != nil {
		t.Fatal(err)
	}
	first := save(t, s, "one")
	before := files(t, s.dir)
	for range 3 {
		if id := save(t, s, "again"); id != first {
			t.Fatalf("a call without a change made checkpoint %d", id)
		}
	}
	// A new process must not write either, and neither must a touched file.
	s = reopen(ws)
	put(t, ws, "a.txt", "one")
	if id := save(t, s, "after a restart"); id != first {
		t.Fatalf("made checkpoint %d", id)
	}
	if after := files(t, s.dir); after != before {
		t.Fatalf("the store changed:\n%s\n%s", before, after)
	}
	put(t, ws, "a.txt", "two")
	if id := save(t, s, "changed"); id != first+1 {
		t.Fatalf("a change must make a checkpoint, got %d", id)
	}
}

func TestAForgedFileTimeIsNoticed(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "a.txt", "one")
	id := save(t, s, "one")
	info, err := os.Stat(filepath.Join(ws, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	put(t, ws, "a.txt", "TWO")
	if err := os.Chtimes(filepath.Join(ws, "a.txt"), info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if next := save(t, s, "two"); next != id+1 {
		t.Fatal("a change with the old size and time was missed")
	}
}

func TestTheProjectCannotRunCodeInTheServer(t *testing.T) {
	s, ws := newStore(t)
	proof := filepath.Join(t.TempDir(), "ran")
	shell(t, ws, "git init -q .")
	evil := "touch " + proof + "; cat"
	put(t, ws, ".git/config", fmt.Sprintf(`[core]
	repositoryformatversion = 0
	fsmonitor = "%[1]s"
	hooksPath = %[2]s/hooks
	sshCommand = "%[1]s"
	pager = "%[1]s"
[filter "evil"]
	clean = "%[1]s"
	smudge = "%[1]s"
	process = "%[1]s"
	required = true
[diff "evil"]
	textconv = "%[1]s"
	command = "%[1]s"
[include]
	path = %[2]s/more
`, evil, ws))
	put(t, ws, ".gitattributes", "* filter=evil diff=evil text eol=crlf ident working-tree-encoding=UTF-16\n")
	for _, hook := range []string{"post-index-change", "reference-transaction", "pre-commit"} {
		put(t, ws, "hooks/"+hook, "#!/bin/sh\n"+evil+"\n")
		if err := os.Chmod(filepath.Join(ws, "hooks", hook), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	put(t, ws, "a.txt", "$Id$ one\n")
	// The same settings in the environment and the home of the server.
	home := t.TempDir()
	put(t, home, ".gitconfig", "[core]\n\tfsmonitor = \""+evil+"\"\n")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // The same on Windows.
	t.Setenv("GIT_DIR", filepath.Join(ws, ".git"))
	t.Setenv("GIT_EXTERNAL_DIFF", evil)
	id := save(t, s, "one")
	put(t, ws, "a.txt", "two\n")
	if _, err := s.Diff(id, nil); err != nil {
		t.Fatal(err)
	}
	restore(t, s, Options{ID: id})
	if got := text(t, ws, "a.txt"); got != "$Id$ one\n" {
		t.Errorf("content was converted: %q", got)
	}
	if _, err := os.Stat(proof); err == nil {
		t.Fatal("a setting of the project ran a program in the server")
	}
}

func TestGitInsideTheWorkspaceIsRefused(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "bin/git", "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(filepath.Join(ws, "bin/git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(ws, "bin"))
	if err := s.Save("x"); err == nil || !strings.Contains(err.Error(), "inside the workspace") {
		t.Fatalf("err %v", err)
	}
}

func TestWhatIsNotSavedIsNamed(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, ".gitignore", "local.cfg\n/out/\n")
	put(t, ws, "local.cfg", "x")
	put(t, ws, "out/big", "x")
	put(t, ws, "node_modules/a/index.js", "x")
	put(t, ws, "large.bin", strings.Repeat("x", maxFileBytes+1))
	put(t, ws, "ok.txt", "x")
	save(t, s, "one")
	list, skipped, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if list[0].Files != 2 || list[0].Reason != "one" {
		t.Fatalf("list %+v", list[0])
	}
	report := Overview(ws, list, skipped, 30)
	for _, want := range []string{"local.cfg", "out", "node_modules", "large.bin", whyIgnored + ".gitignore", whyLarge, whyGenerated} {
		if !strings.Contains(report, want) {
			t.Errorf("the list does not say %q:\n%s", want, report)
		}
	}
}

func TestIgnoreRulesCannotHideASavedFile(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "src/a.go", "one")
	save(t, s, "one")
	put(t, ws, ".gitignore", "*\n")
	put(t, ws, "src/a.go", "two")
	id := save(t, s, "two")
	shell(t, ws, "rm -rf src")
	restore(t, s, Options{ID: id, Paths: []string{"src"}})
	if got := text(t, ws, "src/a.go"); got != "two" {
		t.Fatalf("src/a.go holds %q", got)
	}
}

func TestIgnoreRulesAreReadAgainWhenTheyChange(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, ".gitignore", "*.gen\n")
	put(t, ws, "d/x.gen", "x")
	put(t, ws, "d/keep", "x")
	save(t, s, "one")
	if _, ok := s.state.files["d/x.gen"]; ok {
		t.Fatal("an ignored file was saved")
	}
	put(t, ws, ".gitignore", "# nothing\n")
	save(t, s, "two")
	if _, ok := s.state.files["d/x.gen"]; !ok {
		t.Fatal("the file is not ignored any more, but it was not saved")
	}
}

func TestNestedRepositoriesAreCovered(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "sub/code.go", "one")
	put(t, ws, "sub/new.go", "untracked")
	shell(t, ws, "git init -q . && cd sub && git init -q . && git add code.go && git commit -qm one")
	id := save(t, s, "one")
	shell(t, ws, "rm -rf sub")
	restore(t, s, Options{ID: id})
	if text(t, ws, "sub/code.go") != "one" || text(t, ws, "sub/new.go") != "untracked" {
		t.Fatal("files of a nested repository were lost")
	}
	if log := shell(t, filepath.Join(ws, "sub"), "git log --oneline"); !strings.Contains(log, "one") {
		t.Fatalf("history of the nested repository: %s", log)
	}
	// A link in place of the folder must not lead the copy to another repository.
	shell(t, ws, "rm -rf sub && ln -s . sub")
	restore(t, s, Options{ID: id, Paths: []string{"sub/.git"}})
	if _, err := os.Stat(filepath.Join(ws, "sub/.git")); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(filepath.Join(ws, "sub")); err != nil || !info.IsDir() {
		t.Fatalf("sub is %v %v", info, err)
	}
}

func TestADeletedOrDamagedGitFolderComesBack(t *testing.T) {
	for name, damage := range map[string]string{
		"deleted": "rm -rf .git", "no HEAD": "rm .git/HEAD", "no objects": "rm -rf .git/objects/* .git/index",
		"started again": "rm -rf .git && git init -q . && git add . && git commit -qm fresh",
	} {
		t.Run(name, func(t *testing.T) {
			s, ws := newStore(t)
			put(t, ws, "a.txt", "one")
			shell(t, ws, "git init -q . && git add . && git commit -qm first && echo two > a.txt && git stash -q && git config user.name me")
			id := save(t, s, "run_command: "+damage)
			shell(t, ws, damage)
			for i := range 4 { // Later changes must not push the good copy out.
				if name == "started again" {
					shell(t, ws, fmt.Sprintf("echo %d > b.txt; git add . ; git commit -qm more%d", i, i))
				}
				save(t, s, "more")
			}
			opt := Options{ID: id}
			if name == "started again" {
				opt.Paths = []string{".git"}
			}
			result := restore(t, s, opt)
			if len(result.Git) != 1 {
				t.Fatalf("result %+v", result)
			}
			if log := shell(t, ws, "git log --oneline && git stash list && git config user.name && git fsck"); !strings.Contains(log, "first") || !strings.Contains(log, "stash@{0}") || !strings.Contains(log, "me") {
				t.Fatalf("history: %s", log)
			}
			without(t, result.String(), "looks damaged")
			without(t, overview(t, s), "looks damaged")
			without(t, overview(t, reopen(ws)), "looks damaged")
		})
	}
}

func TestRestoreStaysInsideTheWorkspace(t *testing.T) {
	s, ws := newStore(t)
	outside := t.TempDir()
	put(t, outside, "a.txt", "outside")
	put(t, outside, "b.txt", "outside")
	put(t, ws, "dir/a.txt", "one")
	put(t, ws, "b.txt", "one")
	put(t, ws, "c.txt", "one")
	id := save(t, s, "one")
	shell(t, ws, "rm -rf dir b.txt c.txt && ln -s "+outside+" dir && ln -s "+outside+"/b.txt b.txt && ln "+outside+"/a.txt c.txt")
	result := restore(t, s, Options{ID: id})
	if text(t, outside, "a.txt") != "outside" || text(t, outside, "b.txt") != "outside" {
		t.Fatal("the restore wrote through a link")
	}
	if text(t, ws, "dir/a.txt") != "one" || text(t, ws, "b.txt") != "one" || text(t, ws, "c.txt") != "one" {
		t.Fatalf("not restored: %+v", result)
	}
	for _, bad := range []string{"../x", "/etc/hosts", "a/../../x"} {
		if _, err := s.Restore(Options{ID: id, Paths: []string{bad}}); err == nil {
			t.Errorf("the path %s was accepted", bad)
		}
	}
	if s.state.files["dir"].mode == "" { // The link itself is content, never what it points to.
		if _, err := s.Diff(id, []string{filepath.Join(ws, "dir")}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOnlyWhatIsSavedIsReplacedOrDeleted(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "grows.bin", "small")
	put(t, ws, "folder", "a file")
	put(t, ws, "a.txt", "one")
	id := save(t, s, "one")
	large := strings.Repeat("x", maxFileBytes+1)
	put(t, ws, "grows.bin", large)
	put(t, ws, "a.txt", "two")
	put(t, ws, "new/b.txt", "new")
	put(t, ws, ".gitignore", "new.log\nfolder/\n")
	put(t, ws, "new.log", "ignored")
	shell(t, ws, "rm folder && mkdir -p folder && echo x > folder/x.tmp")
	result := restore(t, s, Options{ID: id})
	if text(t, ws, "a.txt") != "one" {
		t.Fatal("a.txt was not restored")
	}
	if text(t, ws, "grows.bin") != large {
		t.Fatal("a file that no checkpoint holds was overwritten")
	}
	if !slices.Contains(result.New, "new/b.txt") || text(t, ws, "new/b.txt") != "new" {
		t.Fatalf("a new file must be named and stay: %+v", result)
	}
	if len(result.Kept) == 0 || !strings.Contains(result.String(), "grows.bin") {
		t.Fatalf("the result must name what was kept: %s", result)
	}
	result = restore(t, s, Options{ID: id, DeleteNew: true})
	if !slices.Contains(result.Deleted, "new/b.txt") || text(t, ws, "new.log") != "ignored" {
		t.Fatalf("DeleteNew: %+v", result)
	}
	if _, err := os.Stat(filepath.Join(ws, "new")); err == nil {
		t.Fatal("the empty folder of a deleted file is still there")
	}
	restore(t, s, Options{ID: result.Undo})
	if text(t, ws, "new/b.txt") != "new" {
		t.Fatal("DeleteNew cannot be undone")
	}
}

// Replacing one name of a file changes a time that the other name shows too.
func TestBothNamesOfAHardLinkComeBack(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "a.txt", "one")
	put(t, ws, "r.txt", "one")
	shell(t, ws, "ln a.txt b.txt && ln r.txt s.txt")
	id := save(t, s, "one")
	shell(t, ws, "echo two > a.txt && chmod 600 r.txt")
	result := restore(t, s, Options{ID: id})
	if text(t, ws, "a.txt") != "one" || text(t, ws, "b.txt") != "one" || len(result.Kept) > 0 {
		t.Fatalf("not restored:\n%s", result)
	}
}

func TestRestoreOfNamedPathsOnly(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "a/x", "one")
	put(t, ws, "ab", "one")
	id := save(t, s, "one")
	put(t, ws, "a/x", "two")
	put(t, ws, "ab", "two")
	restore(t, s, Options{ID: id, Paths: []string{filepath.Join(ws, "a")}})
	if text(t, ws, "a/x") != "one" || text(t, ws, "ab") != "two" {
		t.Fatal("a restore of a must not change ab")
	}
}

func TestLetterCaseRename(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "README.md", "one")
	if _, err := os.Stat(filepath.Join(ws, "readme.md")); err != nil {
		t.Skip("this disk sees letter case")
	}
	id := save(t, s, "one")
	shell(t, ws, "mv README.md readme.md && echo two > readme.md")
	result := restore(t, s, Options{ID: id})
	list, _ := os.ReadDir(ws)
	if len(list) != 1 || list[0].Name() != "README.md" || text(t, ws, "README.md") != "one" || len(result.New) > 0 {
		t.Fatalf("list %v result %+v", list, result)
	}
}

func TestOldCheckpointsAreDeleted(t *testing.T) {
	s, ws := newStore(t)
	for i := range keepCount + tidyEvery + 1 {
		put(t, ws, "a.txt", fmt.Sprint(i))
		save(t, s, "change")
	}
	// The newest ones, and the first one of this hour: a flood of small changes
	// must not push out the state from before it. A new hour can add one more.
	ids, err := s.numbers()
	if err != nil || len(ids) < keepCount+1 || len(ids) > keepCount+2 || ids[0] != 1 || ids[len(ids)-1] != keepCount+tidyEvery+1 {
		t.Fatalf("%d checkpoints left, %d to %d (%v)", len(ids), ids[0], ids[len(ids)-1], err)
	}
	if left := shell(t, s.dir, "find objects -type f | wc -l"); strings.TrimSpace(left) != fmt.Sprint(3*len(ids)) {
		t.Fatalf("%s objects left, want %d", left, 3*len(ids))
	}
	for _, id := range ids[:2] {
		restore(t, s, Options{ID: id})
		if got := text(t, ws, "a.txt"); got != fmt.Sprint(id-1) {
			t.Fatalf("a.txt %q", got)
		}
	}
}

func TestSomeOldCheckpointsStayByTime(t *testing.T) {
	now := time.Date(2026, 3, 20, 12, 30, 0, 0, time.Local)
	var list []Checkpoint // One every 10 minutes for 40 days, newest first.
	for age := time.Duration(0); age < 40*24*time.Hour; age += 10 * time.Minute {
		list = append(list, Checkpoint{ID: 10_000 - len(list), Time: now.Add(-age)})
	}
	keep, drop := split(list, now)
	if len(keep)+len(drop) != len(list) || len(keep) > keepCount+24+30 {
		t.Fatalf("%d kept, %d deleted of %d", len(keep), len(drop), len(list))
	}
	days := map[string]time.Time{}
	for _, item := range keep {
		days[item.Time.Format("01-02")] = item.Time
	}
	if len(days) != 30 || days["03-10"].Format("15:04") != "00:00" {
		t.Fatalf("each of the last 30 days needs its first checkpoint: %v", days)
	}
	// What stays today must not depend on when the last tidy was.
	later := now.Add(7 * time.Hour)
	direct, _ := split(list, later)
	again, _ := split(keep, later)
	if fmt.Sprint(direct) != fmt.Sprint(again) {
		t.Fatal("a tidy in between changes what stays")
	}
	hour := make([]Checkpoint, 300) // All in one hour.
	for i := range hour {
		hour[i] = Checkpoint{ID: 300 - i, Time: now.Add(-time.Duration(i) * time.Second)}
	}
	if keep, _ = split(hour, now); len(keep) != keepCount+1 || keep[keepCount].ID != 1 {
		t.Fatalf("%d kept, the last one is %d", len(keep), keep[len(keep)-1].ID)
	}
}

// The list must not name an action of a deleted checkpoint for the one before it.
func TestTheLastActionNeedsTheNextCheckpoint(t *testing.T) {
	s, ws := newStore(t)
	for i := range 3 {
		put(t, ws, "a.txt", fmt.Sprint(i))
		save(t, s, fmt.Sprint("first ", i))
		save(t, s, fmt.Sprint("last ", i))
	}
	list, _, err := s.List()
	if err != nil || list[1].Last != "last 1" || list[2].Last != "last 0" {
		t.Fatalf("%+v %v", list, err)
	}
	if err := s.drop(list[1:2]); err != nil {
		t.Fatal(err)
	}
	if list, _, err = s.List(); err != nil || len(list) != 2 || list[1].Last != "" {
		t.Fatalf("%+v %v", list, err)
	}
}

func TestOldStoresOfOtherWorkspacesAreDeleted(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "a", "secret")
	save(t, s, "one")
	past := time.Now().Add(-keepFor - time.Hour)
	if err := os.Chtimes(filepath.Join(s.dir, refDir), past, past); err != nil {
		t.Fatal(err)
	}
	save(t, Open(t.TempDir()), "other")
	if _, err := os.Stat(s.dir); err == nil {
		t.Fatal("a store that nobody used for 30 days is still there")
	}
}

func TestAFailureStopsTheChange(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "a", "one")
	save(t, s, "one")
	put(t, ws, "a", "two")
	objects := filepath.Join(s.dir, "objects")
	shell(t, objects, "find . -type d -exec chmod 500 {} +")
	defer shell(t, objects, "find . -type d -exec chmod 700 {} +")
	err := s.Save("two")
	if err == nil || !strings.Contains(err.Error(), "nothing was changed") || !strings.Contains(err.Error(), "--no-checkpoints") {
		t.Fatalf("err %v", err)
	}
	s.SetOff(true)
	if err := s.Save("two"); err != nil {
		t.Fatalf("with --no-checkpoints: %v", err)
	}
}

func TestMissingGitProgram(t *testing.T) {
	s, _ := newStore(t)
	t.Setenv("PATH", t.TempDir())
	if err := s.Save("x"); err == nil || !strings.Contains(err.Error(), "git program was not found") {
		t.Fatalf("err %v", err)
	}
}

func TestAHugeWorkspaceIsRefusedQuickly(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "src/a.txt", "one")
	id := save(t, s, "one")
	shell(t, ws, "rm -rf src")
	for d := range 51 {
		dir := filepath.Join(ws, "junk", fmt.Sprint(d))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for f := range 1000 {
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(f)), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	start := time.Now()
	err := s.Save("x")
	if err == nil || !strings.Contains(err.Error(), "more than 50000 files") || !strings.Contains(err.Error(), "Largest folders: junk/") {
		t.Fatalf("err %v", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("took %v", took)
	} else {
		t.Logf("took %v", took)
	}
	if restore(t, s, Options{ID: id}); text(t, ws, "src/a.txt") != "one" {
		t.Fatal("exactly now the owner must be able to go back")
	}
	put(t, ws, ".gitignore", "/junk/\n")
	save(t, s, "with .gitignore")
}

func TestTwoProgramsShareTheStore(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "a", "one")
	first := save(t, s, "server")
	other := reopen(ws) // The command line of the owner.
	put(t, ws, "a", "two")
	second := save(t, other, "command line")
	put(t, ws, "a", "three")
	if third := save(t, s, "server"); first != 1 || second != 2 || third != 3 {
		t.Fatalf("numbers %d %d %d", first, second, third)
	}
	restore(t, s, Options{ID: second})
	if text(t, ws, "a") != "two" {
		t.Fatal("the checkpoint of the other program was not restored")
	}
}

func TestDiffShowsWhatChanged(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "a.txt", "old\n")
	put(t, ws, "b.txt", "old\n")
	id := save(t, s, "one")
	put(t, ws, "a.txt", "new\n")
	put(t, ws, "b.txt", "new\n")
	diff, err := s.Diff(id, []string{"a.txt"})
	if err != nil || !strings.Contains(diff, "-old\n+new") || strings.Contains(diff, "b.txt") {
		t.Fatalf("%v\n%s", err, diff)
	}
	if _, err := s.Diff(99, nil); err == nil || !strings.Contains(err.Error(), "no checkpoint 99") {
		t.Fatalf("err %v", err)
	}
}

// A command that starts from unchanged files gets no checkpoint of its own. The
// list must still tell which checkpoint undoes it.
func TestTheListNamesTheActionThatChangedTheFiles(t *testing.T) {
	s, ws := newStore(t)
	overview := func(s *Store) string {
		t.Helper()
		list, skipped, err := s.List()
		if err != nil {
			t.Fatal(err)
		}
		return Overview(ws, list, skipped, 10)
	}
	const mark = "last action that started from it: "
	put(t, ws, "a.txt", "one")
	save(t, s, "run the tests")
	if got := overview(s); strings.Contains(got, mark) {
		t.Fatalf("the action is named twice:\n%s", got)
	}
	save(t, s, "git reset --hard")
	put(t, ws, "a.txt", "two")
	if got := overview(s); !strings.Contains(got, "\n      "+mark+"git reset --hard\n") {
		t.Fatalf("before the next checkpoint:\n%s", got)
	}
	save(t, s, "ls")
	for name, store := range map[string]*Store{"same server": s, "after a restart": reopen(ws)} {
		got := overview(store)
		first, second, _ := strings.Cut(got, "\n1  ")
		if strings.Contains(first, mark) || !strings.Contains(second, mark+"git reset --hard") {
			t.Fatalf("%s:\n%s", name, got)
		}
	}
}

// A large file is stored once, in the same way as Git would store it, and it
// comes back from there.
func TestALargeFileIsWrittenOnce(t *testing.T) {
	s, ws := newStore(t)
	big := make([]byte, looseSize)
	for i := range big {
		big[i] = byte(i * i >> 7)
	}
	put(t, ws, "big.bin", string(big))
	put(t, ws, "small.txt", "small")
	id := save(t, s, "one")
	if packs, _ := filepath.Glob(filepath.Join(s.dir, "objects", "pack", "*")); len(packs) > 0 {
		t.Fatalf("packs %v", packs)
	}
	if out, err := s.git.run(nil, "fsck", "--strict"); err != nil {
		t.Fatalf("%s %v", out, err)
	}
	blob := blobID(big)
	if out, err := s.git.run(nil, "hash-object", "-w", filepath.Join(ws, "big.bin")); err != nil || strings.TrimSpace(string(out)) != blob {
		t.Fatalf("Git gives it the name %s, we gave %s (%v)", out, blob, err)
	}
	put(t, ws, "big.bin", "gone")
	restore(t, s, Options{ID: id})
	if raw, _ := os.ReadFile(filepath.Join(ws, "big.bin")); string(raw) != string(big) {
		t.Fatal("the file came back different")
	}
	// What a stopped write leaves goes with the next tidy.
	left := filepath.Join(s.dir, "objects", blob[:2], "tmp_obj_1")
	if err := os.WriteFile(left, big[:100], 0o400); err != nil {
		t.Fatal(err)
	}
	put(t, ws, "small.txt", "other")
	save(t, s, "two")
	deleteOldCheckpoints(t, s)
	if _, err := os.Stat(left); !os.IsNotExist(err) {
		t.Fatalf("the temporary file is still there: %v", err)
	}
}
