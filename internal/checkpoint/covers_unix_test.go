//go:build unix

package checkpoint

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"gemfingers/internal/guard"
	"gemfingers/internal/pathid"
)

// Decision 7: only what the newest checkpoint can bring back needs no question.
func TestUncoveredNamesWhatIsNotInTheCheckpoint(t *testing.T) {
	s, ws := newStore(t)
	ws = pathid.Canonical(ws)
	big := strings.Repeat("0123456789abcdef", (maxFileBytes>>4)+1)
	put(t, ws, ".gitignore", "ignored/\n.env\n*.log\n")
	put(t, ws, "a.txt", "a")
	put(t, ws, "src/deep/b.txt", "b")
	put(t, ws, "ignored/x", "x")
	put(t, ws, "node_modules/x/y.js", "x") // Not ignored.
	put(t, ws, "secrets/.env", "KEY=a-long-value")
	put(t, ws, "large/tracked.bin", big)
	put(t, ws, "nested/n.txt", "n")
	put(t, ws, "notes/a.log", "log")
	shell(t, ws, `git init -q . && git add a.txt src large .gitignore && git -c user.name=a -c user.email=a@b.example commit -qm one`)
	shell(t, filepath.Join(ws, "nested"), `git init -q . && git add . && git -c user.name=a -c user.email=a@b.example commit -qm one`)

	rm := func(names ...string) (loss guard.Loss) {
		for _, name := range names {
			loss.Files = append(loss.Files, filepath.Join(ws, name))
		}
		return loss
	}
	git := func(dir string, g guard.GitLoss) guard.Loss {
		g.What, g.Dirs = "git", []string{filepath.Join(ws, dir)}
		return guard.Loss{Git: []guard.GitLoss{g}}
	}
	reset, clean, rules, history := guard.GitLoss{}, guard.GitLoss{Clean: true}, guard.GitLoss{Clean: true, Rules: true}, guard.GitLoss{History: true}
	expect := func(when string, loss guard.Loss, want string) {
		t.Helper()
		got := s.Uncovered(loss)
		if want == "" && got != "" || want != "" && !strings.Contains(got, want) {
			t.Errorf("%s: %q, want %q", when, got, want)
		}
	}

	expect("before the first save", rm("a.txt"), "no checkpoint")
	save(t, s, "test")
	for name, want := range map[string]string{
		"a.txt": "", "src": "", "src/deep/b.txt": "", "missing": "", "nested": "", "nested/n.txt": "", ".gitignore": "", ".git": "", "nested/.git/index": "",
		"ignored": "ignored", "ignored/x": "ignored", "node_modules": "node_modules", "node_modules/x/y.js": "node_modules",
		"secrets/.env": ".env", "secrets": ".env", "large": "over 5 MB", "large/tracked.bin": "over 5 MB", "notes": "a.log", "SRC": "SRC", ".": "outside", "../x": "outside",
	} {
		if _, err := os.Lstat(filepath.Join(ws, name)); err != nil && name == "SRC" {
			want = "" // On a disk where these are two names, nothing is there.
		}
		expect("rm "+name, rm(name), want)
	}
	expect("two targets", rm("a.txt", "ignored"), "ignored")
	for _, name := range []string{"b/.env", "a/.env", "c/.env"} { // The owner approves this reason, and another one asks again.
		put(t, ws, "secrets/"+name, "KEY=a-long-value")
	}
	for range 20 {
		save(t, s, "test")
		expect("the first one of several secret files", rm("secrets"), "secrets/.env,")
	}

	expect("reset", git(".", reset), "") // Git knows the large file, but it is not changed.
	expect("reset in a folder", git("src/deep", reset), "")
	expect("reset in another repository", git("nested", reset), "")
	expect("clean", git(".", clean), "node_modules")
	expect("history", git(".", history), "")
	expect("clean in another repository", git("nested", rules), "")
	put(t, ws, ".gitignore", "ignored/\n.env\n*.log\nnode_modules\n")
	save(t, s, "test")
	expect("clean, all ignored", git(".", clean), "")
	expect("clean after new rules", git(".", rules), "changes what the project ignores")
	put(t, ws, "large/new.bin", big)
	save(t, s, "test")
	expect("clean with a large new file", git(".", clean), "large/new.bin")
	expect("reset with a large new file", git(".", reset), "")
	put(t, ws, "large/tracked.bin", big+"changed")
	save(t, s, "test")
	expect("reset with a changed large file", git(".", reset), "large/tracked.bin")
	expect("reset in another repository", git("nested", reset), "")

	// Changed since the checkpoint.
	put(t, ws, "a.txt", "changed by somebody else")
	expect("a newer file", rm("a.txt"), "a.txt")
	put(t, ws, "later/x", "new")
	expect("a newer folder", rm("later"), "later")

	s.SetOff(true)
	expect("off", rm("src"), "switched off")
	expect("off", git(".", reset), "switched off")
	expect("off, nothing to lose", guard.Loss{}, "")
}

// A repository whose .git is elsewhere, and one that cannot be read.
func TestUncoveredAsksWhenItCannotLook(t *testing.T) {
	s, ws := newStore(t)
	ws = pathid.Canonical(ws)
	outside := t.TempDir()
	put(t, ws, "a.txt", "a")
	put(t, ws, "node_modules/x", "x")
	loss := guard.Loss{Git: []guard.GitLoss{{What: "git", Dirs: []string{ws}}}}
	expect := func(when, want string) {
		t.Helper()
		save(t, s, "test")
		if got := s.Uncovered(loss); want == "" && got != "" || !strings.Contains(got, want) {
			t.Errorf("%s: %q, want %q", when, got, want)
		}
	}
	expect("no repository", "not in the project")
	shell(t, ws, "git init -q --separate-git-dir "+outside+"/elsewhere .")
	expect("the history is elsewhere", "elsewhere")
	if err := os.Remove(filepath.Join(ws, ".git")); err != nil {
		t.Fatal(err)
	}
	shell(t, ws, "git init -q . && git add a.txt")
	expect("a normal one", "")
	index := filepath.Join(ws, ".git/index")
	if err := os.WriteFile(index, []byte("broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	expect("a broken index", "node_modules")
	if err := os.Remove(index); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(index, 0o600); err != nil {
		t.Skip(err)
	}
	if got := s.Uncovered(loss); got == "" { // Nobody writes to it, so git would wait.
		t.Error("an index that cannot be read was accepted")
	}
}
