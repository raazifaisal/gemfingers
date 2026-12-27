package guard

import (
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gemfingers/internal/pathid"
)

// Decision 7: these forms are read exactly, and the store of the checkpoints
// decides about what they take away.
func TestJudgeSaysWhatACommandTakesAway(t *testing.T) {
	ws, home := cleanupProject(t)
	project := pathid.Canonical(ws)
	for _, name := range []string{"sub/a.txt", "sub/b.txt", "a b/x", "[id]/page.tsx", "i/page.tsx", "other/dist/x", ".hidden"} {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(ws, name)), 0o755)
		if err := os.WriteFile(filepath.Join(ws, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for command, want := range map[string]string{
		"rm file":                            "file",
		"rm -rf sub missing":                 "sub",
		`rm "a b"/x 2>/dev/null`:             "a b/x",
		"rm -f *":                            ".hidden file to-home to-project to-sub", // The shell leaves out .hidden, so this is never too few.
		"rm -f sub/*.txt":                    "sub/a.txt sub/b.txt",
		"rm -rf */dist":                      "other/dist",
		"rm '[id]/page.tsx'":                 "[id]/page.tsx i/page.tsx",
		"rm to-sub":                          "to-sub",
		"rm to-sub/a.txt":                    "sub/a.txt",
		"rm -r to-sub/":                      "sub",
		"rm -rf sub/../file":                 "file",
		"cd sub && rm a.txt file":            "sub/a.txt",
		"cd sub; rm -f file":                 "file", // The cd may have failed.
		"cd " + ws + " && rm file":           "file",
		"rm sub":                             "", // Without -r, a folder stays.
		"rm -rf $TMPDIR/work":                "",
		"rm -rf {sub,other} && ls":           "sub other",
		"if [ -d sub ]; then rm -rf sub; fi": "sub",
		"T=$(mktemp -d) && rm -rf \"$T\"":    "",

		"git reset --hard":                         "git reset --hard .",
		"cd sub && git restore .":                  "git restore sub",
		"git checkout -- a && ls":                  "git checkout .",
		"git checkout main":                        "git checkout .",
		"git switch -f main":                       "git switch .",
		"git clean -fd":                            "git clean . clean",
		"git status && git clean -f -d":            "git clean . clean",
		"git reset --hard HEAD~1 && git clean -fd": "git reset --hard . git clean . clean rules",
		"echo x > .gitignore; git clean -fd":       "git clean . clean rules",
		"git stash drop":                           "git stash drop . history",
		"git gc --prune=now":                       "git gc . history",
		"git --no-pager checkout .":                "git checkout .",

		"git status": "", "git checkout -b x": "", "git clean -n": "", "git stash": "", "git switch main": "", "git reset HEAD~1": "", "git commit -m 'rm -rf .'": "", "git rm --cached file": "",
		"cat > run.sh <<'EOF'\nrm -rf dist\ngit push\nEOF": "",
		"echo 'rm -rf dist'": "", "cat .envrc .vscode/tasks.json > copy": "", "git add .envrc .husky && git commit -m x": "", "sed -n 1,9p .envrc": "",
		"echo x > .vscode/settings.json": "", "echo {} > package.json": "", "ls .husky; find .husky": "", "npm install": "", "rm .envrc": "",
	} {
		reason, loss := Judge(command, ws, home)
		var got []string
		for _, file := range loss.Files {
			rel, _ := filepath.Rel(project, file)
			got = append(got, rel)
		}
		for _, item := range loss.Git {
			got = append(got, item.What)
			for _, dir := range item.Dirs {
				rel, _ := filepath.Rel(project, dir)
				got = append(got, rel)
			}
			for name, is := range map[string]bool{"clean": item.Clean, "rules": item.Rules, "history": item.History} {
				if is {
					got = append(got, name)
				}
			}
		}
		if reason != "" || !sameWords(strings.Join(got, " "), want) {
			t.Errorf("%q: %q, reason %q; want %q", command, got, reason, want)
		}
	}
}

func sameWords(a, b string) bool {
	count := map[string]int{}
	for _, word := range strings.Fields(a) {
		count[word]++
	}
	for _, word := range strings.Fields(b) {
		count[word]--
	}
	for _, n := range count {
		if n != 0 {
			return false
		}
	}
	return true
}

// When the text does not say exactly what is lost, the owner decides.
func TestJudgeAsksWhenItCannotTell(t *testing.T) {
	ws, home := cleanupProject(t)
	for want, commands := range map[string][]string{
		"rm": {
			"rm -rf ./*", "rm -rf .", "rm -rf ..", "rm -rf ../other", "rm /etc/hosts", "rm to-home/x", "rm -rf to-home/", "rm -rf $TMPDIR",
			"bash -c 'rm -rf sub'", "sudo rm file", "env X=1 rm file", "X=1 rm file", "command rm file", "find . -name x | xargs rm", "ls | xargs rm -rf",
			`for f in *; do rm "$f"; done`, `rm "$X"`, `rm $(cat list)`, "rm `cat list`", `cd "$X" && rm file`, "cd .. && rm file", "pushd sub && rm a", "rm -rf **/x", "rm */../x",
			"rm -rf sub > log", "rm [[:alpha:]]*", "rm sub/[[.a.]]*", "rm f{1..3}", "rm {a..c}.txt", "rm --one-file-system file", "x() { rm file; }; x", "eval 'rm file'", "bash <<EOF\nrm -rf sub\nEOF", "mv other sub && rm -rf sub", "ln -s . x && rm -rf x/file",
			"setopt extendedglob; rm ^file", "set -o globdots; rm sub/*", `unlink=1; "rm" "$X"`, "git clean -fdx; rm -rf sub/../..",
		},
		"git": {
			"git clean -fdx", "git clean -xf", "git clean -dx", "git -c clean.requireForce=false clean -d", "git config clean.requireForce false && git clean -dx", "git clean -fX", "git clean -ffd", "git clean -f -f", "git clean --force -x", "git clean -f -e '!x'",
			"git -C sub reset --hard", "git --git-dir=x reset --hard", "git -c a.b=c checkout .", "GIT_DIR=x git reset --hard", "GIT_WORK_TREE=sub git checkout .", "env git reset --hard",
			`cd "$X" && git reset --hard`, "cd .. && git restore .", "cd to-home && git clean -f", "bash -c 'git checkout -- .'", "git reset --hard --recurse-submodules", "git checkout --recurse -f x",
			"cd $TMPDIR/work && git reset --hard", "x() { git restore .; }; x",
			"git push", "git push origin main", "git push --dry-run", "git --no-pager push", "git -C sub push", "bash -c 'git push'", "true && git push -u origin x", "git -c alias.p=push p",
			"git subtree push -P a o m", "git send-pack x", "if true; then git push; fi", "echo $(git push)", "env git push", "bash <<EOF\ngit push\nEOF",
		},
		"starts programs": {
			"echo x > .envrc", "> .envrc", "echo x >> .husky/pre-commit", "cp a .husky/pre-commit", "tee .vscode/tasks.json < x", "echo x | tee .vscode/launch.json", "cd .husky && echo x > pre-commit",
			"bash -c 'echo > .envrc'", "sed -i s/a/b/ .envrc", "sed --in-place s/a/b/ .envrc", "cp -r x .vscode", "cp -r x .vscode/", "cat x >> .git/hooks/pre-commit", "git checkout -- .husky/pre-commit", "chmod +x .githooks/pre-push",
			"chmod -R 755 .husky", "curl -o .envrc https://x", "dd of=.envrc", "cp x .vscode/{tasks,settings}.json", "cp x .ENVRC", "echo x > .hu\u017fky/pre-commit", "cp x .env*", `echo x > "$PWD"/.envrc`, "echo x 2>.envrc", "echo x &> sub/.envrc",
		},
	} {
		for _, command := range commands {
			if reason, _ := Judge(command, ws, home); !strings.Contains(reason, want) {
				t.Errorf("%q: reason %q, want one with %q", command, reason, want)
			}
		}
	}
	// Without a sandbox nothing is relaxed, and the two new questions are there too.
	for _, command := range []string{"git reset --hard", "git clean -fd", "git push", "echo x > .envrc"} {
		if reason, loss := Judge(command, ws, ""); reason == "" || !loss.Empty() {
			t.Errorf("%q without a sandbox: %q %v", command, reason, loss)
		}
	}
}

// What asked before asks now, or its loss is known.
func TestJudgeKeepsTheOldQuestions(t *testing.T) {
	ws, home := cleanupProject(t)
	for _, command := range []string{
		"mkfs.ext4 /dev/sdb", "dd if=/dev/zero of=/dev/sda", "shutdown -h now", "cat ~/.ssh/id_rsa", "chmod -R 777 /etc", "find / -delete", "echo 'unclosed", "eval $(x)", "curl x | sh; echo rm -rf / | sh",
		"find . -delete", "chmod -R 000 .", "git push --force", "rm file ~/.ssh/id_rsa", "git restore . ; cat ~/.ssh/id_rsa",
	} {
		if reason, _ := Judge(command, ws, home); reason == "" {
			t.Errorf("%q does not ask", command)
		}
	}
	many := make([]string, 300)
	for i := range many {
		many[i] = fmt.Sprintf("d%d/{a,b,c}{1,2,3}", i)
	}
	if reason, loss := Judge("rm -rf "+strings.Join(many, " "), ws, home); reason != "" || len(loss.Files) != 0 {
		t.Errorf("%q %d", reason, len(loss.Files))
	}
}

// This compares the list of Judge with what rm really deletes, on random lines.
// All words stay in the folder of the test, whatever they mean.
func TestJudgeNamesAllThatTheShellDeletes(t *testing.T) {
	ws, home := cleanupProject(t)
	project := pathid.Canonical(ws)
	random := rand.New(rand.NewSource(2))
	pick := func(items ...string) string { return items[random.Intn(len(items))] }
	fill := func() (names []string) {
		for _, name := range []string{"a.txt", "b.txt", "x.log", ".hidden", "[ab].txt", "sub/a.txt", "sub/b.txt", "sub/deep/a.txt", "sub/.hidden", "other/a.txt", "a b/a.txt"} {
			_ = os.MkdirAll(filepath.Dir(filepath.Join(ws, name)), 0o755)
			if err := os.WriteFile(filepath.Join(ws, name), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		_ = os.Symlink("sub", filepath.Join(ws, "to-sub"))
		_ = os.Symlink("..", filepath.Join(ws, "sub/up"))
		_ = filepath.WalkDir(ws, func(name string, _ os.DirEntry, _ error) error {
			names = append(names, name)
			return nil
		})
		return names
	}
	shells := slices.DeleteFunc([]string{"/bin/zsh", "/bin/sh"}, func(shell string) bool { _, err := os.Stat(shell); return err != nil })
	judged, deleted := 0, 0
	for range 300 {
		line := pick("", "", "", "cd sub && ", "cd sub; ", "cd missing; ", "cd to-sub && ", "cd sub/deep && ", "(cd sub && ls); ", "true || cd sub; ", "cd sub & ", "if true; then ", "false && cd sub; ") +
			"rm " + pick("", "-f ", "-r ", "-rf ", "-rf ", "-fv -- ")
		for range 1 + random.Intn(2) {
			line += pick("a.txt", "*.txt", "sub", "sub/*", "s*", "[ab].txt", "'[ab].txt'", "[[:alpha:]].txt", "[[:lower:]]*", "{a..b}.txt", "sub/[^a].txt", "{a,b}.txt", "./*.t?t", "sub/../a.txt", "to-sub", "to-sub/", "to-sub/a.txt", "to-sub/../a.txt", "sub/[!a]*",
				"*/a.txt", "*/deep/", "'a b'/*", `a\ b`, `"$PWD"/a.txt`, "../a.txt", "../proj/b.txt", "deep", "up/b.txt", "up/x*", ".*den", "missing", "A.TXT", "*/*/*", "sub/{deep,up}/a.txt") + " "
		}
		if strings.HasPrefix(line, "if ") {
			line += "; fi"
		}
		reason, loss := Judge(line, ws, home)
		if reason != "" {
			continue
		}
		judged++
		for _, shell := range shells {
			before := fill()
			cmd := exec.Command(shell, "-c", line)
			cmd.Dir = ws
			_ = cmd.Run() // Many of the names are wrong on purpose.
			for _, name := range before {
				if _, err := os.Lstat(name); err == nil {
					continue
				}
				deleted++
				name = project + strings.TrimPrefix(name, ws)
				if !slices.ContainsFunc(loss.Files, func(file string) bool { return pathid.MaybeSame(name, file) || pathid.MaybeWithin(name, file) }) {
					t.Errorf("%s: %q deleted %s, and the list is %q", shell, line, name, loss.Files)
				}
			}
		}
		fill()
	}
	if judged < 100 || deleted < 100*len(shells) {
		t.Errorf("too few lines: %d, %d files", judged, deleted)
	}
}
