package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gemfingers/internal/runtime"
)

const oldKey = "Zq8Lm3Vb7Tn2Rk9Wx4Hc6Yd1"

// withHistory is a repository with a few commits. The first .env had another key.
func withHistory(t *testing.T) (*runtime.Runtime, string) {
	t.Helper()
	need(t, "git")
	rt, ws := protected(t)
	shell(t, ws, `git init -q -b main . && git config user.name Ann && git config user.email a@example.com
mkdir -p src
c() { git add -A && GIT_COMMITTER_DATE="$1T10:00:00" git commit -q --date "$1T10:00:00" -m "$2"; }
printf 'one\ntwo\nthree\n' > src/a.txt; printf 'API_KEY=`+oldKey+`\nPORT=3977\n' > .env; c 2026-01-01 "First version"
printf 'one\ntwo changed\nthree\nneedle\n' > src/a.txt; printf 'API_KEY=Nw5Jp8Qs2Fg6Kt3Mv9Bz7Xc4\nPORT=3977\nneedle\n' > .env; echo needle > other.txt; c 2026-01-02 "Add the needle"
echo 4 >> .env; echo x > b.txt; c 2026-01-03 "Only the port"
printf 'one\ntwo changed\nthree\n' > src/a.txt; c 2026-01-04 "Remove the needle"
git tag v1`)
	return rt, ws
}

func look(t *testing.T, rt *runtime.Runtime, in HistoryIn) string {
	t.Helper()
	text, err := GitHistory(t.Context(), rt, in)
	if err != nil {
		t.Fatalf("%+v: %v", in, err)
	}
	return text
}

func TestGitHistoryAnswersFourQuestions(t *testing.T) {
	rt, ws := withHistory(t)
	file := filepath.Join(ws, "src/a.txt")
	list := look(t, rt, HistoryIn{Action: "find_text", Text: "needle"})
	has(t, list, "2026-01-04 Ann: Remove the needle\n    src/a.txt", "2026-01-02 Ann: Add the needle\n    other.txt, src/a.txt", "!First", "!port", "!.env", "!+needle")
	_, second, _ := strings.Cut(list, "\n    src/a.txt\n")
	commit := first(second)
	full := look(t, rt, HistoryIn{Action: "find_text", Text: "needle", Commit: commit, Full: true})
	has(t, full, "Add the needle", "+++ b/src/a.txt", "+needle", "+++ b/other.txt", "!.env", "!API_KEY", "!3977")
	has(t, look(t, rt, HistoryIn{Action: "find_text", Text: "needle", Commit: "v1~1", Full: true}), "did not add or remove this text")
	has(t, look(t, rt, HistoryIn{Action: "find_text", Text: "needle", Path: filepath.Join(ws, "src"), Commit: commit}), "Add the needle\n    src/a.txt", "!other.txt", "!Remove")
	has(t, look(t, rt, HistoryIn{Action: "find_text", Text: "nobody wrote this"}), "No commit up to ")

	list = look(t, rt, HistoryIn{Action: "lines", Path: file, StartLine: 2, EndLine: 2})
	has(t, list, "Add the needle", "First version", "!Remove", "!two")
	has(t, look(t, rt, HistoryIn{Action: "lines", Path: file, StartLine: 2, Full: true}), "-two\n+two changed", "First version")

	blame := look(t, rt, HistoryIn{Action: "blame", Path: file})
	has(t, blame, "2026-01-01 1) one", "2026-01-02 2) two changed", "2026-01-01 3) three")
	has(t, look(t, rt, HistoryIn{Action: "blame", Path: file, StartLine: 2, EndLine: 2}), "two changed", "!three")
	has(t, look(t, rt, HistoryIn{Action: "blame", Path: file, Commit: "HEAD~3", EndLine: 900}), "2) two\n", "!changed")

	has(t, look(t, rt, HistoryIn{Action: "search", Text: "needle", Commit: "HEAD~2"}), "src/a.txt:4:needle", "other.txt:1:needle", "!.env")
	has(t, look(t, rt, HistoryIn{Action: "search", Text: "needle"}), "other.txt:1:needle", "!src/a.txt")
	has(t, look(t, rt, HistoryIn{Action: "search", Text: "n.edle"}), "No line in the version ")

	// A script can ask too.
	if text, err := Dispatch(rt, "s1", "git_history", map[string]any{"Action": "search", "Text": "needle"}); err != nil || !strings.Contains(text, "other.txt:1") {
		t.Errorf("%q %v", text, err)
	}
	// A file that is not there any more, and a repository in a folder.
	shell(t, ws, "git rm -q other.txt && git commit -q -m Gone && mkdir -p in/side && cd in && git init -q . && echo needle > n.txt && git add . && git -c user.name=B -c user.email=b@example.com commit -q -m Inner")
	has(t, look(t, rt, HistoryIn{Action: "find_text", Text: "needle", Path: filepath.Join(ws, "other.txt")}), "Gone", "Add the needle")
	has(t, look(t, rt, HistoryIn{Action: "find_text", Text: "needle", Path: filepath.Join(ws, "in/side")}), "No commit")
	has(t, look(t, rt, HistoryIn{Action: "find_text", Text: "needle", Path: filepath.Join(ws, "in")}), "Inner\n    n.txt")
}

// No argument becomes an option of git, and no name of a version is more than that.
func TestGitHistoryTakesNoOptions(t *testing.T) {
	rt, ws := withHistory(t)
	file, stolen := filepath.Join(ws, "src/a.txt"), filepath.Join(ws, "stolen")
	for _, commit := range []string{"--output=" + stolen, "-O" + stolen, "--output", "-p", "HEAD --output=" + stolen, "HEAD\n--all", "HEAD..v1", "HEAD:src/a.txt", ":/needle", "^HEAD", "no-such-branch", "$(touch stolen)", "HEAD^{tree}"} {
		for _, action := range []string{"find_text", "lines", "blame", "search"} {
			if text, err := GitHistory(t.Context(), rt, HistoryIn{Action: action, Path: file, Text: "needle", StartLine: 1, Commit: commit}); err == nil {
				t.Errorf("%s with the version %q: %s", action, commit, text)
			}
		}
	}
	for _, text := range []string{"--output=" + stolen, "-O" + stolen, "--open-files-in-pager=touch", "-e", "--", "--all"} {
		look(t, rt, HistoryIn{Action: "find_text", Text: text})
		look(t, rt, HistoryIn{Action: "find_text", Text: text, Full: true})
		look(t, rt, HistoryIn{Action: "search", Text: text})
	}
	for name, in := range map[string]HistoryIn{
		"no text":           {Action: "find_text"},
		"no path":           {Action: "blame"},
		"a range backwards": {Action: "lines", Path: file, StartLine: 5, EndLine: 2},
		"below zero":        {Action: "lines", Path: file, StartLine: -5},
		"no line":           {Action: "lines", Path: file}, // The history of line 1 would look like that of the file.
		"outside":           {Action: "blame", Path: "/etc/hosts"},
		"a folder":          {Action: "blame", Path: ws},
		"two lines":         {Action: "search", Text: "a\nb"},
		"another action":    {Action: "push"},
	} {
		if text, err := GitHistory(t.Context(), rt, in); err == nil {
			t.Errorf("%s: %s", name, text)
		}
	}
	// A path is a name and no pattern.
	has(t, look(t, rt, HistoryIn{Action: "search", Text: "needle", Path: filepath.Join(ws, "*")}), "No line")
	has(t, look(t, rt, HistoryIn{Action: "search", Text: "needle", Path: filepath.Join(ws, ":(glob)**")}), "No line")
	if _, err := os.Lstat(stolen); err == nil {
		t.Error("git wrote a file")
	}
}

// Old values are in no list of the server, so the lines of these files stay out.
// Nothing says whether a guess at an old value was right.
func TestGitHistoryShowsNoOldSecret(t *testing.T) {
	rt, ws := withHistory(t)
	env := filepath.Join(ws, ".env")
	none := look(t, rt, HistoryIn{Action: "find_text", Text: "nobody wrote this"})
	for _, in := range []HistoryIn{{Action: "find_text", Text: oldKey}, {Action: "find_text", Text: "API_KEY=" + oldKey[:5]}} {
		if got := look(t, rt, in); got != none {
			t.Errorf("a guess at an old value got the answer %q and not %q", got, none)
		}
	}
	one, two := look(t, rt, HistoryIn{Action: "search", Text: oldKey, Commit: "HEAD~3"}), look(t, rt, HistoryIn{Action: "search", Text: "nobody", Commit: "HEAD~3"})
	if one != two {
		t.Errorf("a guess at an old value got the answer %q and not %q", one, two)
	}
	for _, action := range []string{"find_text", "lines", "blame", "search"} {
		if text, err := GitHistory(t.Context(), rt, HistoryIn{Action: action, Path: env, Text: "PORT", StartLine: 1, EndLine: 5}); err == nil {
			t.Errorf("%s: %s", action, text)
		}
	}
	// A harmless name now, and the history of its lines leads to the secret file.
	settings := filepath.Join(ws, "settings.txt")
	shell(t, ws, "git mv .env settings.txt && git commit -q -m 'Move the settings'")
	for _, in := range []HistoryIn{
		{Action: "lines", Path: settings, StartLine: 1, EndLine: 3, Full: true},
		{Action: "find_text", Text: "PORT", Full: true},
		{Action: "blame", Path: settings},
	} {
		has(t, look(t, rt, in), "PORT=3977", "[HIDDEN:API_KEY]", "!"+oldKey[:6], "!Nw5Jp8")
	}
	// A value that is known now is hidden in the lines of other files.
	write(t, env, "TOKEN=Hd7Sk2Lq9Wm4Xz6Pb1Vn8Rt3\n")
	write(t, filepath.Join(ws, "code.js"), "send('Hd7Sk2Lq9Wm4Xz6Pb1Vn8Rt3') // mark\n")
	shell(t, ws, "git add code.js && git commit -q -m Leak")
	has(t, look(t, rt, HistoryIn{Action: "search", Text: "mark"}), "[HIDDEN:TOKEN]", "!Hd7Sk2")
	has(t, look(t, rt, HistoryIn{Action: "find_text", Text: "mark", Full: true}), "[HIDDEN:TOKEN]", "!Hd7Sk2")
}

// Every setting that starts a program is set, and none starts.
func TestGitHistoryStartsNoProgram(t *testing.T) {
	rt, ws := withHistory(t)
	evil, outside := filepath.Join(ws, "evil.sh"), t.TempDir()
	write(t, evil, "#!/bin/sh\ntouch '"+ws+"/ran' '"+outside+"/ran'\ncat \"$1\" 2>/dev/null\n")
	shell(t, ws, "chmod +x evil.sh")
	write(t, filepath.Join(ws, ".gitattributes"), "* diff=evil filter=evil\n")
	shell(t, ws, `git add -A && git commit -q -m Attributes
for k in core.pager pager.log pager.blame pager.grep pager.show core.fsmonitor diff.external diff.evil.command diff.evil.textconv filter.evil.clean filter.evil.smudge filter.evil.process gpg.program gpg.ssh.program core.sshCommand core.editor sequence.editor core.askPass credential.helper; do git config $k "$PWD/evil.sh"; done
git config log.showSignature true; git config core.hooksPath "$PWD"; git config alias.log '!./evil.sh'; git config alias.blame '!./evil.sh'
git config diff.orderFile missing; git config color.ui always; git config log.diffMerges on; git config core.worktree /; git config diff.renames copies; git config log.decorate full; git config grep.column true; git config grep.patternType perl; git config grep.fallbackToNoIndex true`)
	file := filepath.Join(ws, "src/a.txt")
	has(t, look(t, rt, HistoryIn{Action: "find_text", Text: "needle"}), "Remove the needle\n    src/a.txt", "Add the needle\n    other.txt, src/a.txt")
	has(t, look(t, rt, HistoryIn{Action: "find_text", Text: "needle", Commit: "v1", Full: true}), "\n-needle", "!\x1b")
	has(t, look(t, rt, HistoryIn{Action: "lines", Path: file, StartLine: 2, Full: true}), "-two\n+two changed", "!\x1b")
	has(t, look(t, rt, HistoryIn{Action: "blame", Path: file}), "2) two changed", "!\x1b")
	has(t, look(t, rt, HistoryIn{Action: "search", Text: "needle", Commit: "v1~2"}), "other.txt:1:needle", "src/a.txt:4:needle", "!\x1b")
	for _, dir := range []string{ws, outside} {
		if _, err := os.Lstat(filepath.Join(dir, "ran")); err == nil {
			t.Errorf("a program of the settings ran and wrote into %s", dir)
		}
	}
	shell(t, ws, "GIT_DIR=.git GIT_WORK_TREE=. git -c diff.orderFile=/dev/null log -p -1 > /dev/null 2>&1 || true") // Git as the owner starts it.
	if _, err := os.Lstat(filepath.Join(outside, "ran")); err != nil {
		t.Error("this repository starts no program at all, so the test proves nothing")
	}
	// A repository that takes its objects or its settings from outside gets nothing.
	other := t.TempDir()
	shell(t, other, "git init -q . && echo private-text > p.txt && git add . && git -c user.name=O -c user.email=o@example.com commit -q -m Private")
	shell(t, ws, "mkdir sub && ln -s '"+other+"/.git' sub/.git && mkdir sub2 && printf 'gitdir: "+other+"/.git\n' > sub2/.git && mkdir -p sub3 && cp -R '"+other+"/.git' sub3/ && rm -rf sub3/.git/objects && ln -s '"+other+"/.git/objects' sub3/.git/objects")
	for _, dir := range []string{"sub", "sub2", "sub3"} {
		if text, err := GitHistory(t.Context(), rt, HistoryIn{Action: "search", Text: "private", Path: filepath.Join(ws, dir)}); err == nil {
			t.Errorf("%s: %s", dir, text)
		}
	}
}

func TestGitHistoryIsShort(t *testing.T) {
	rt, ws := withHistory(t)
	write(t, filepath.Join(ws, "long.txt"), strings.Repeat("a line with the word haystack\n", 5000)+strings.Repeat("haystack", 500)+"\n")
	shell(t, ws, "git add -A && git commit -q -m Long && for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20 21 22 23 24 25 26 27 28 29 30 31 32 33; do echo $i word > n.txt; git add n.txt; git commit -q -m \"Number $i\"; done")
	text := look(t, rt, HistoryIn{Action: "find_text", Text: "haystack", Full: true, Commit: "HEAD~33"})
	if has(t, text, "Cut at 10 KB"); len(text) > maxHistoryBytes+200 {
		t.Errorf("%d bytes", len(text))
	}
	text = look(t, rt, HistoryIn{Action: "search", Text: "haystack"})
	if has(t, text, "Only the first 100 lines"); strings.Count(text, "\n") > maxHits+1 {
		t.Errorf("%d lines", strings.Count(text, "\n"))
	}
	text = look(t, rt, HistoryIn{Action: "lines", Path: filepath.Join(ws, "n.txt"), StartLine: 1})
	has(t, text, "Number 33", "Number 4", "!Number 3\n", "There can be older commits")
}
