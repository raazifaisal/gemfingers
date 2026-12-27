package guard

import (
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gemfingers/internal/pathid"
)

// cleanupProject makes a project and the private folders of a sandbox.
func cleanupProject(t *testing.T) (ws, sandboxHome string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("there is no sandbox on Windows")
	}
	base := t.TempDir()
	home := filepath.Join(base, "home")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // The same on Windows.
	t.Setenv("GEMFINGERS_HOME", filepath.Join(home, ".gemfingers"))
	ws = filepath.Join(home, "code", "proj")
	run := filepath.Join(home, ".gemfingers", "run", "1")
	for _, dir := range []string{"sub/deep", "a b", "other"} {
		if err := os.MkdirAll(filepath.Join(ws, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{"home", "tmp/work"} {
		if err := os.MkdirAll(filepath.Join(run, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"to-home": home, "to-project": ws, "to-sub": "sub", "sub/up": "..", "../../.gemfingers/run/1/tmp/leak": ws,
	} {
		if err := os.Symlink(target, filepath.Join(ws, link)); err != nil {
			t.Skip(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ws, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return ws, filepath.Join(run, "home")
}

// Finding 5: these stay in the project or in $TMPDIR, so the sandbox and the
// checkpoints are enough. No test here runs a command; the guard only reads it.
func TestCleanUpInsideTheProjectNeedsNoQuestion(t *testing.T) {
	ws, sandboxHome := cleanupProject(t)
	for _, command := range []string{
		`rm -rf $TMPDIR/nn`,
		`rm -rf "${TMPDIR}/nn"/`,
		`rm -rf "$TMPDIR"/*`,
		`rm -rf ${TMPDIR:-/tmp}/build-1 2>/dev/null`,
		`/bin/rm -rf $TMPDIR/{a,b} dist`,
		`cd "$TMPDIR/work" && rm -rf ./*`,
		`T=$(mktemp -d) && rm -rf "$T"`,
		"work=\"$(mktemp -d)\"\necho hi > \"$work/x\"\nrm -rf \"${work}\"",
		`cd sub && rm -rf ./*`,
		`cd sub && rm -rf * && ls`,
		`cd sub/deep && rm -rf ../deep/*`,
		`npm run build && cd ./sub/ && rm -rf ./* >/dev/null 2>&1`,
		"cd sub &&\n  # everything here is generated\n  rm -rf ./*",
		`(cd sub && rm -rf ./*) && ls`,
		"# don't keep old output\ncd sub && rm -rf ./*",
		"cat > README.md <<'EOF'\n# It's a note\nEOF\nrm -rf dist", "cat <<EOF\nIt's done\nEOF",
		"git commit -m \"$(cat <<'EOF'\nDon't stop (really)\nEOF\n)\" && cd sub && rm -rf ./*",
		`cd "a b" && find . -delete`,
		`cd to-sub && rm -rf ./*`,
		`cd ` + ws + `/sub && rm -rf ./*`,
		`cd ` + ws + `; find . -name '*.pyc' -delete`,
		`find . -name '*.pyc' -delete`,
		`find . -name .DS_Store -delete`,
		`find ./ -type f -iname "*.o" -print -delete | wc -l`,
		`find "$PWD" -name node_modules -prune -o -name '*.pyc' -delete`,
		`find . \( -name '*.pyc' -o -name '*.pyo' \) -delete`,
		`find . -not -path './sub/*' -name '*.tmp' -exec rm -f {} \;`,
		`find . -type d -name __pycache__ -exec rm -rf {} +`,
		`find . -type d -name __pycache__ -exec rm -rf {} \; ; echo done`,
		`find . -type f -exec chmod 644 {} +`,
		`find . -type d -exec chmod 755 {} +`,
		`chmod -R u+w .`,
		`chmod -R go-w,u+rwX "$PWD"`,
		`chmod -R 755 ./*`,
		`cd sub && chmod -R 644 .`,
	} {
		if got := DestructiveReason(command, ws, sandboxHome); got != "" {
			t.Errorf("%q was refused: %s", command, got)
		}
	}
}

func TestTheWholeProjectNeedsAnApproval(t *testing.T) {
	ws, sandboxHome := cleanupProject(t)
	for _, command := range []string{
		`rm -rf .`, `rm -rf ./`, `rm -rf ./*`, `rm -rf *`, `rm -rf */`, `rm -rf ./**/*`, `rm -rf -- *`, `rm -rf {*,.git}`,
		`rm -rf dist ./* $TMPDIR/x`,
		`rm -rf "$PWD"`, `rm -rf "$PWD"/*`, `rm -rf "$(pwd)"/*`, "rm -rf `pwd`/*", `rm -rf ` + ws, `rm -rf ` + ws + `/*`,
		`rm -rf ` + strings.ToUpper(ws), `rm -rf ../proj`, `rm -rf sub/../*`, `rm -rf to-project/*`, `rm -rf sub/up/`,
		`rm -rf $TMPDIR/leak/*`, `rm -rf ../../..`, `rm -rf /*`,
		`cd . && rm -rf ./*`, `cd ` + ws + ` && rm -rf ./*`, `cd to-project && rm -rf ./*`, `cd sub && rm -rf ../*`,
		// The cd may have failed, or it was in another shell.
		`cd sub; rm -rf ./*`, "cd sub\nrm -rf ./*", `cd sub || rm -rf ./*`, `cd sub & rm -rf ./*`, `cd sub | rm -rf ./*`,
		`true || cd sub && rm -rf ./*`, `(cd sub) && rm -rf ./*`, `(cd sub && ls); rm -rf ./*`, `cd sub && ls || rm -rf ./*`,
		`echo x | cd sub && rm -rf ./*`, `cd sub && ls & rm -rf ./*`,
		`if true; then rm -rf ./*; fi`, `for i in 1 2; do rm -rf ./*; done`,
		`find . -delete`, `find -delete`, `find . -type f -delete`, `find . -mindepth 1 -delete`, `find "$PWD" -delete`, `find ` + ws + ` -delete`,
		`find . -name '*' -delete`, `find . -name '*.*' -delete`, `find . -name '[a-z]*' -delete`, `find . -name '?*' -exec rm -rf {} +`,
		`find . -name "$X" -delete`, `find . -name 'a*' -delete`,
		`find . -delete -name '*.pyc'`, `find . ! -name '*.pyc' -delete`, `find . -not -name keep -delete`,
		`find . -name '*.pyc' -o -delete`, `find . -name '*.pyc' -o -type f -delete`,
		`find . -name '*.pyc' -exec rm {} \; -o -delete`, `find . \( -type f \) -delete`, `find . \( -name '*.pyc' -o -type d \) -delete`,
		`find . -name '*.pyc' -unknown -delete`, `find . -name x -execdir rm -rf . \;`,
		`find "$PWD" -name 'pro*' -exec rm -rf {} +`, `find -L . -name '*.pyc' -delete`,
		`chmod -R 000 .`, `chmod -R 644 .`, `chmod -R a-x .`, `chmod -R u-w ./*`,
	} {
		got := DestructiveReason(command, ws, sandboxHome)
		if !strings.Contains(got, "the whole project folder") {
			t.Errorf("%q: reason %q", command, got)
		}
	}
}

// The other rules look at the command too, when the clean-up forms do not fit or
// the line cannot be followed. They must know the project as well.
func TestTheWholeProjectNeedsAnApprovalInEveryForm(t *testing.T) {
	ws, sandboxHome := cleanupProject(t)
	parent := filepath.Dir(ws)
	for _, command := range []string{
		// From a folder that is not followed.
		`cd .. && rm -rf proj`, `cd ../.. && rm -rf code`, `cd ../.. && rm -rf code/proj/*`, `cd "$X"; rm -rf ./proj`, `cd / && rm -rf ` + ws[1:],
		`pushd .. && rm -rf proj`, `cd .. && find proj -delete`, `cd .. && chmod -R 000 proj`, `cd .. && rm -rf pro*`, `cd .. && rm -rf ` + ws,
		`env -C .. rm -rf proj`, `zsh -c 'cd .. && rm -rf proj'`, `cd .. && rm -rf "$PWD"/proj`, `cd ../.. && (cd code; rm -rf ../code/proj)`,
		// By a pattern.
		`rm -rf ../pro*`, `rm -rf ../p*/`, `rm -rf ../*/*`, `rm -rf ../[!x]roj`, `rm -rf ../PRO?`, `rm -rf ` + parent + `/p*`, `rm -rf ` + filepath.Dir(parent) + `/*/proj/*`,
		`rm -rf [a-z]*`, `rm -rf ./[!x]*`, `rm -rf *.*`, `rm -rf to-home/code/p*`,
		// Behind an apostrophe in a comment or in a here document.
		"# don't\nrm -rf ./*\n# can't", "# don't\npushd sub; popd; rm -rf ../proj\n# can't", "cat <<EOF\nIt's\nEOF\nrm -rf ./*\ncat <<-'E O'\nIt's\n\tE O\n",
		"cat <<EOF\nIt's $(rm -rf ./*) isn't it\nEOF", "bash <<'EOF'\ncd ..\nrm -rf proj\nEOF", "cat <<A <<B; rm -rf .\nit's\nA\nit's\nB",
		"bash -c \"# don't\nrm -rf ./*\n# can't\"", "eval \"# don't\nrm -rf ../proj\n# can't\"", "bash <<'EOF'\n# don't\nrm -rf ./*\n# can't\nEOF", "bash <<EOF\n# don't\nrm -rf ./*\n# can't\nEOF",
		"x=$(cat <<'EOF'\nit's\nEOF\n); rm -rf ./*; y=\"$(cat <<'EOF'\nit's\nEOF\n)\"", "echo \"$(ls # it's )\nrm -rf ./* # it's\n)\"", "cat <<EOF\n# it's $(rm -rf ./*)\nEOF",
		"bash <<'A'\ncat <<'B'\nit's\nB\nrm -rf ./*\ncat <<'B'\nit's\nB\nA",
		// Text that is not followed: here documents, functions, arrays, hidden commands.
		"cat <<EOF\nx\nEOF\nrm -rf \"$PWD\"/*", "cat <<EOF\nx\nEOF\nrm -rf ../proj", "cat <<EOF\nx\nEOF\nrm -rf " + ws, "cat <<EOF\nx\nEOF\nif true; then rm -rf ./*; fi",
		`echo $'x'; rm -rf "$PWD"`, `x() { rm -rf "$PWD"; }; x`, `a=(1); rm -rf "$PWD"/*`, `eval true; rm -rf "$PWD"/*`, `alias x=y; rm -rf ../proj`,
		// Inside another command.
		`bash -c 'rm -rf "$PWD"/*'`, `bash -c 'rm -rf ../proj'`, `bash -c 'if true; then rm -rf .; fi'`, `eval "rm -rf $PWD"`,
		`env rm -rf "$PWD"`, `sudo rm -rf "$PWD"`, `nohup rm -rf ` + ws, `noglob rm -rf .`, `coproc rm -rf ./*`,
		`echo "$PWD" | xargs rm -rf`, `echo ../proj | xargs rm -rf`, `find "$PWD" -type f | xargs rm`, `find "$PWD" -type f -print0 | xargs -0 rm -f`,
		`find "$PWD" -type f -exec env rm {} \;`, `find "$PWD" -exec sh -c 'rm -rf "$0"' {} \;`,
		`/usr/bin/cd sub && rm -rf ./*`, // This cd is a program, and changes nothing.
	} {
		if got := DestructiveReason(command, ws, sandboxHome); !strings.Contains(got, "the whole project folder") {
			t.Errorf("%q: reason %q", command, got)
		}
	}
	for _, command := range []string{
		`rm -rf "$(git rev-parse --show-toplevel)"/*`, `rm -rf $(echo .)`, "rm -rf `echo .`", `rm -rf "$(ls -A)"`, `rm -rf ./"$(echo .)"`, `cd .. && rm -rf "$PWD"`,
		`cd .. && rm -rf "$PWD"/*`, `cd ../..; rm -rf [a-z]*`, `cd .. && rm -rf **/*`, `pushd sub; popd; rm -rf to-project/*`, "# don't\npushd sub; popd; rm -rf ../proj\n# can't",
		"cat <<EOF\nx\nEOF\nfor f in *; do rm -rf \"$f\"; done", `bash -c 'rm -rf "$1"' x "$PWD"`, `xargs rm -rf < list`, "# don't\nrm -rf ~\n# can't",
	} {
		if DestructiveReason(command, ws, sandboxHome) == "" {
			t.Errorf("%q must ask", command)
		}
	}
	if got := DestructiveReason("/usr/bin/cd", ws, sandboxHome); got != "" {
		t.Errorf("reason %q", got)
	}
}

// When the text does not show where a command runs, the owner decides.
func TestUnclearCleanUpNeedsAnApproval(t *testing.T) {
	ws, sandboxHome := cleanupProject(t)
	for _, command := range []string{
		`cd .. && rm -rf ./*`, `cd / && find . -name x.log -delete`, `cd "$X" && rm -rf ./*`, `cd ~ && rm -rf ./*`, `cd && rm -rf ./*`,
		`cd - && rm -rf ./*`, `cd to-home && rm -rf ./*`, `cd sub/up/.. && rm -rf ./*`, `cd missing && rm -rf ./*`, `cd file && rm -rf ./*`,
		`cd su* && rm -rf ./*`, `cd sub extra && rm -rf ./*`, `cd {sub,other} && rm -rf ./*`, `cd $(echo sub) && rm -rf ./*`,
		`pushd sub && rm -rf ./*`, `cd sub && popd && rm -rf ./*`, `builtin cd sub && rm -rf ./*`, `command cd / && find . -name x.log -delete`,
		`CDPATH=/ && cd sub && rm -rf ./*`, `export CDPATH=/; cd sub && rm -rf ./*`,
		`cd() { builtin cd /; }; cd sub && rm -rf ./*`, `alias cd=true; cd sub && rm -rf ./*`, `eval "cd /" && cd sub && rm -rf ./*`,
		`. ./x && cd sub && rm -rf ./*`, `X=cd; $X / && find . -name x.log -delete`,
		`rm -rf sub && ln -s . sub && cd sub && rm -rf ./*`, `mv other sub && cd sub && rm -rf ./*`,
		`while true; do cd sub && find . -delete; done; rm -rf *`, `{ cd sub && rm -rf ./*; }`,
		`if true; then rm -rf ~; fi`, `for f in *; do rm -rf "$f"; done`, `cd sub && if true; then rm -rf ./*; fi`,
		`cd sub && while ls && rm -rf ./*; do ls; cd ` + ws + `; done`,
		"cat <<EOF\ncd sub &&\nEOF\nrm -rf ./*", `cd sub '&&' ls; rm -rf ./*`,
		`rm -rf $TMPDIR`, `rm -rf $TMPDIR/`, `rm -rf $TMPDIR/..`, `rm -rf $TMPDIR/x/../../home`, `rm -rf $TMPDIR/$X`, `rm -rf $TMPDIRX/x`, `rm -rf $TMPDIR/*/`,
		`TMPDIR=/ ; rm -rf $TMPDIR/x`, `export TMPDIR=..; rm -rf $TMPDIR/x`, `unset TMPDIR; rm -rf $TMPDIR/x`, `read TMPDIR; rm -rf $TMPDIR/x`,
		`"TMP"DIR=/; rm -rf $TMPDIR/x`, `for TMPDIR in /; do ls; done; rm -rf $TMPDIR/x`,
		`mv ./* $TMPDIR/x && rm -rf $TMPDIR/x`,
		`rm -rf "$T"`, `rm -rf "$T"; T=$(mktemp -d)`, `T=$(mktemp -d); T=/; rm -rf "$T"`, `T=$(mktemp -d); read T; rm -rf "$T"`,
		`T=$(mktemp -d) && rm -rf "$T"/*`, `T=$(mktemp -d /x) && rm -rf "$T"`, `T=$(echo /) && rm -rf "$T"`, `(T=$(mktemp -d)); rm -rf "$T"`,
		`rm -rf ~`, `rm -rf ~/*`, `rm -rf $HOME`, `rm -rf /etc`, `rm -rf /usr`, `sudo rm -rf ./*`, `bash -c 'rm -rf ./*'`, `env X=1 rm -rf .`,
		`chmod -R u+w ~`, `chmod -R 755 /etc`, `chmod -RL u+w ./sub/..`, `chmod -R -w .`, `chown -R me .`, `find ~ -name x.log -delete`, `find / -name x.log -delete`,
		`find . -name '*.pyc' | xargs rm -rf`, `find . -name '*.sh' -exec sh -c 'rm -rf /' \;`,
		`cd sub && git reset --hard`, `cd sub && rm -rf ./* && git clean -fd`, `rm -rf $TMPDIR/x && shutdown now`, `cd sub && rm -rf ./* && rm -rf ~`,
		`rm -rf $TMPDIR/x > ~/.ssh/config`, `rm -rf $TMPDIR/"$(rm -rf /)"`,
	} {
		got := DestructiveReason(command, ws, sandboxHome)
		if got == "" {
			t.Errorf("%q must ask", command)
		}
		if strings.HasSuffix(got, "a top-level or home path") {
			t.Errorf("%q: the reason is too sure: %s", command, got)
		}
	}
}

// The exact old behavior stays when the sandbox is off.
func TestCleanUpRulesNeedTheSandbox(t *testing.T) {
	ws, _ := cleanupProject(t)
	for command, want := range map[string]string{
		`rm -rf $TMPDIR/nn`:                 "recursive rm on a top-level or home path",
		`cd sub && rm -rf ./*`:              "recursive rm on a top-level or home path",
		`find . -name '*.pyc' -delete`:      "find -delete on a top-level or home path",
		`chmod -R u+w .`:                    "recursive chmod on a top-level or home path",
		`rm -rf "$PWD"/*`:                   "",
		`rm -rf dist`:                       "",
		`if true; then rm -rf ~; fi`:        "",
		`find . -name x -exec rm -rf {} \;`: "find -exec rm on a top-level or home path",
	} {
		if got := DestructiveReason(command, ws, ""); got != want {
			t.Errorf("%q: %q, want %q", command, got, want)
		}
	}
}

// Nothing that was allowed before needs an approval now, except the project itself.
func TestOrdinaryCommandsStayAllowedInTheSandbox(t *testing.T) {
	ws, sandboxHome := cleanupProject(t)
	for _, command := range []string{
		`rm -rf dist build`, `rm -rf sub/*`, `rm -rf ./*.log`, `rm -f ./*`, `cd "$X" && rm -rf build`, `rm -rf ` + ws + `/dist`,
		`find sub -name '*.pyc' -delete`, `find . -type f | head`, `find . -name '*.go' -exec grep x {} +`, `git status && ls`,
		`for f in a b; do echo $f; done`, `if [ -d a ]; then rm -rf a; fi`, `cd sub && while read x; do echo "$x"; done < list`,
		`{ ls; }`, `! ls`, `time ls`, `case x in y) ls;; esac`, `chmod +x run.sh`, `chmod -R 644 sub`, `x() { echo hi; }; x`, `a=(1 2); echo $a`,
		`cd "$X" && rm -rf dist/*`, `cd sub; rm -rf ../dist`, `(cd sub; rm -rf dist)`, `pushd sub && rm -rf dist && popd`, `cd "$(git rev-parse --show-toplevel)" && rm -rf dist`,
		`rm -rf packages/*/dist`, `rm -rf **/node_modules`, `rm -rf build-* *.egg-info`, `rm -rf ../other`, `rm -rf "dist-$(date +%F)"`, `git commit -m "rm -rf ."`,
		"cat > clean.sh <<'EOF'\nif [ -d dist ]; then rm -rf dist; fi\nEOF",
		"cat > x.txt <<'EOF'\nhello\nEOF", "echo $((1<<2))", "cat <<EOF\n$HOME\nEOF", `cat <<< hello`, `echo "costs 5$"`, `echo "a ; b" | cat`,
	} {
		for _, home := range []string{"", sandboxHome} {
			if got := DestructiveReason(command, ws, home); got != "" {
				t.Errorf("%q was refused (sandbox %t): %s", command, home != "", got)
			}
		}
	}
}

// The rules above trust the folder that cleanup works out for each command. This
// compares it with what real shells do, on random lines.
func TestCdIsFollowedAsTheShellDoes(t *testing.T) {
	ws, sandboxHome := cleanupProject(t)
	project := pathid.Canonical(ws)
	random := rand.New(rand.NewSource(1))
	pick := func(items ...string) string { return items[random.Intn(len(items))] }
	for range 200 {
		var line strings.Builder
		marks, depth := 0, 0
		for n := 2 + random.Intn(6); n > 0; n-- {
			if random.Intn(5) == 0 {
				line.WriteString("(")
				depth++
			}
			if random.Intn(2) == 0 {
				marks++
				line.WriteString("echo mark " + strconv.Itoa(marks) + ` "$(pwd -P)" >&2`)
			} else {
				line.WriteString(pick("cd sub", "cd sub", "cd deep", "cd other", "cd to-sub", "cd missing", "true", "false", "cd "+ws+"/sub"))
			}
			if depth > 0 && random.Intn(3) == 0 {
				line.WriteString(")")
				depth--
			}
			if n > 1 {
				line.WriteString(pick(" && ", " && ", " && ", " || ", " || ", "; ", "\n", " | ", " & "))
			}
		}
		command := line.String() + strings.Repeat(")", depth)

		parts, ok := splitParts(command)
		if !ok || !followable(parts) {
			t.Fatalf("not followed: %q", command)
		}
		c := &cleanup{project: project, tmp: filepath.Join(filepath.Dir(sandboxHome), "tmp"), state: state{dirs: []string{project}}}
		expected := map[string][]string{}
		for i, p := range parts {
			if p.op != "" {
				c.operator(p.op)
				continue
			}
			if p.words[0] == "echo" {
				expected[p.words[2]] = c.dirs
			}
			c.command(parts, i)
		}
		for _, shell := range []string{"/bin/zsh", "/bin/sh"} {
			if _, err := os.Stat(shell); err != nil {
				continue
			}
			cmd := exec.Command(shell, "-c", command)
			cmd.Dir = ws
			out, _ := cmd.CombinedOutput()
			for _, text := range strings.Split(string(out), "\n") {
				fields := strings.SplitN(text, " ", 3)
				if len(fields) < 3 || fields[0] != "mark" {
					continue
				}
				if dirs := expected[fields[1]]; len(dirs) > 0 && !slices.Contains(dirs, fields[2]) {
					t.Errorf("%s: %q: mark %s ran in %s, expected one of %v", shell, command, fields[1], fields[2], dirs)
				}
			}
		}
	}
}

// Each cd can fail, so the next command has two possible folders. Equal ones
// must not pile up, or a line of 40 of them uses all memory.
func TestManyFoldersStayFew(t *testing.T) {
	ws, sandboxHome := cleanupProject(t)
	for _, line := range []string{strings.Repeat("cd .; ", 12) + "ls", "true || " + strings.Repeat("cd . && ", 12) + "ls"} {
		c := newCleanup("", ws, sandboxHome)
		if _, reason := c.without(line); reason != "" || len(c.dirs) != 1 || len(c.failed) > 1 {
			t.Errorf("%q: %d folders and %d after a failure, reason %q", line, len(c.dirs), len(c.failed), reason)
		}
	}
}
