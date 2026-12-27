package watchlist

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gemfingers/internal/pathid"
)

func project(t *testing.T) (*Watch, string) {
	t.Helper()
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	ws := t.TempDir()
	run(t, ws, "git init -q . && git config user.name me")
	old := restTime
	restTime = time.Millisecond // Only the test with the script of the owner needs the real one.
	t.Cleanup(func() { restTime = old })
	return For(ws), ws
}

func run(t *testing.T, dir, script string) string {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@localhost", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@localhost")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", script, err, out)
	}
	return string(out)
}

// change runs a script the way the server runs a command. What is there before the
// first one belongs to the owner, because the server starts here.
func change(t *testing.T, w *Watch, dir, script string) string {
	t.Helper()
	if w.running == nil {
		startOnly(w, false)
	}
	w.Before(false)
	run(t, dir, script)
	return w.After(false)
}

func TestRiskyGitSettingsArePutBack(t *testing.T) {
	for _, script := range []string{
		"git config core.hooksPath /tmp/evil", "git config core.fsmonitor 'touch ran'", "git config core.sshCommand x",
		"git config core.editor x", "git config core.pager x", "git config credential.helper '!x'",
		"git config credential.https://example.com.helper '!x'", "git config include.path ../evil",
		"git config includeIf.onbranch:main.path ../evil", "git config filter.a.clean x", "git config 'filter.a b.process' x",
		"git config diff.a.command x", "git config diff.external x", "git config diff.a.textconv x",
		"git config merge.a.driver x", "git config gpg.program x", "git config gpg.ssh.program x",
		"git config alias.st '!x'", "git config url.ext::x.insteadOf https://", "git config hook.a.command x",
		"git config submodule.a.update '!x'", "git config core.worktree /tmp", "git config protocol.ext.allow always",
		"printf '[CORE]\\n\\tHooksPath = x\\n[Alias \"q\"]\\n\\tcommand = \"!x\"\\n' >> .git/config",
		"git config --add alias.a '!x' && git config --add alias.a '!y'",
		"git config extensions.worktreeConfig true && git config --worktree core.fsmonitor x",
		"git config imap.tunnel x", "git config instaweb.modulePath x", "git config svn.authorsProg x",
		"git init -q sub && git -C sub config core.fsmonitor x", "mkdir a && git init -q a/b && git -C a/b config core.pager x",
	} {
		t.Run(script, func(t *testing.T) {
			w, ws := project(t)
			run(t, ws, "git config alias.mine status && git config core.pager less")
			text := change(t, w, ws, script+" && git config branch.main.remote origin")
			if !strings.Contains(text, "Removed from ") || strings.Contains(text, "evil") || strings.Contains(text, "touch") || strings.Contains(text, "!x") {
				t.Fatalf("text %q", text)
			}
			left := run(t, ws, "git config --list --show-origin | grep -E 'file:.git' | grep -v 'extensions.worktreeconfig'; for d in sub a/b; do test -d $d && git -C $d config --local --list; done; true")
			for _, bad := range []string{"evil", "touch", "=x", "!x", "/tmp", "ext", "always"} {
				if strings.Contains(strings.ToLower(left), bad) {
					t.Errorf("%q is still in\n%s", bad, left)
				}
			}
			for _, good := range []string{"alias.mine=status", "core.pager=less", "branch.main.remote=origin", "user.name=me"} {
				if !strings.Contains(left, good) {
					t.Errorf("%q was lost:\n%s", good, left)
				}
			}
			if list := Warnings(ws); len(list) != 2 || list[1].Text != text { // The first one names what the server took over.
				t.Errorf("warnings %+v", list)
			}
			if text := change(t, w, ws, "true"); text != "" {
				t.Errorf("the next command got %q", text)
			}
		})
	}
}

func TestNormalGitWorkIsLeftAlone(t *testing.T) {
	w, ws := project(t)
	lib := t.TempDir()
	run(t, lib, "git init -q . && touch f && git add . && git commit -qm one")
	config := func() string { return run(t, ws, "cat .git/config") }
	for _, script := range []string{
		"touch f && git add . && git commit -qm one && git branch x && git remote add origin https://example.com/a.git",
		"git config user.email me@localhost && git config core.fsmonitor true && git config pull.rebase true",
		"git -c protocol.file.allow=always submodule --quiet add " + lib + " dep",
		"git clone -q " + lib + " other",
		"echo x > Makefile",
	} {
		before := config()
		if text := change(t, w, ws, script); text != "" {
			t.Errorf("%s: %s", script, text)
		}
		if strings.Contains(script, "git config") && config() == before {
			t.Errorf("%s had no effect", script)
		}
	}
	run(t, ws, "git -C dep status")
}

func TestAReplacedGitConfigIsPutBack(t *testing.T) {
	for _, script := range []string{
		"printf '[core]\\n\\tfsmonitor = x\\n' > ../evil && rm .git/config && ln -s ../../evil .git/config",
		"printf '[core]\\n\\tfsmonitor = x\\n' > evil && rm .git/config && ln -s ../evil .git/config",
		"(printf '[core]\\n\\tfsmonitor = x\\n'; head -c 2000000 /dev/zero | tr '\\0' '#') > .git/config",
		"rm .git/config && mkfifo .git/config", // Another program can write evil settings into it.
	} {
		w, _ := project(t)
		parent := t.TempDir()
		ws := filepath.Join(parent, "ws")
		run(t, parent, "mkdir ws && cd ws && git init -q . && git config user.name me")
		w = For(ws)
		text := change(t, w, ws, script)
		if !strings.Contains(text, "Put back .git/config: it was replaced") {
			t.Errorf("%s: text %q", script, text)
		}
		if left := run(t, ws, "git config --list"); strings.Contains(left, "fsmonitor") || !strings.Contains(left, "user.name=me") {
			t.Errorf("%s: left %s", script, left)
		}
		if info, err := os.Lstat(filepath.Join(ws, ".git/config")); err != nil || !info.Mode().IsRegular() {
			t.Errorf("%s: %v %v", script, info, err)
		}
	}
}

// One more command must not be enough to keep a dangerous setting in place.
func TestPutBackWorksInClosedFolders(t *testing.T) {
	for _, script := range []string{"chmod 555 .git", "chmod 311 .git && chmod 400 .git/config", "mkdir -p .git/config.gemfingers/x"} {
		w, ws := project(t)
		change(t, w, ws, "true")
		text := change(t, w, ws, "git config core.fsmonitor evil && "+script)
		run(t, ws, "chmod 755 .git") // For the cleanup.
		if !strings.Contains(text, "Removed from .git/config") || strings.Contains(text, "could not") || setting(t, ws, "core.fsmonitor") != "" {
			t.Errorf("%s: %s", script, text)
		}
	}
	// Git cannot read this one either, so it stays closed.
	w, ws := project(t)
	run(t, ws, "git init -q sub && chmod 000 sub/.git")
	change(t, w, ws, "true")
	info, err := os.Stat(filepath.Join(ws, "sub/.git"))
	run(t, ws, "chmod 755 sub/.git")
	if err != nil || info.Mode().Perm() != 0 {
		t.Errorf("the owner closed this folder: %v %v", info, err)
	}
}

// The server cannot know whose change it was, so between two commands it takes
// away a setting of the owner too. One command in a terminal brings it back.
func TestASettingOfTheOwnerStaysWhenHeAcceptsIt(t *testing.T) {
	w, ws := project(t)
	change(t, w, ws, "true")
	run(t, ws, "git config core.hooksPath .husky && git config user.email me@localhost") // The owner, in his own terminal.
	if text := change(t, w, ws, "echo x > a"); !strings.Contains(text, "Removed from .git/config: core.hookspath.") || !strings.Contains(text, "gemfingers git-settings") {
		t.Fatalf("text %q", text)
	}
	if got := setting(t, ws, "core.hooksPath") + setting(t, ws, "user.email"); got != "me@localhost" {
		t.Fatalf("settings %q", got)
	}
	accept(t, ws, "core.hookspath")
	if text := change(t, w, ws, "git config core.hooksPath .husky"); text != "" {
		t.Fatalf("text %q", text)
	}
	// A setting that comes back with the .git folder is not new.
	change(t, w, ws, "mv .git old")
	if text := change(t, w, ws, "mv old .git"); text != "" {
		t.Fatalf("text %q", text)
	}
	if got := setting(t, ws, "core.hooksPath"); got != ".husky" {
		t.Fatalf("hooksPath %q", got)
	}
}

// While one command runs, another one starts. The work of the first must not
// become the accepted state.
func TestASecondCommandDoesNotHideTheFirst(t *testing.T) {
	w, ws := project(t)
	startOnly(w, false)
	w.Before(false)
	run(t, ws, "git config core.hooksPath evil")
	w.Before(true)
	if text := w.After(false); !strings.Contains(text, "core.hookspath") {
		t.Fatalf("text %q", text)
	}
	// The same for a command that is not in the task list yet.
	w.Before(false)
	run(t, ws, "git config core.hooksPath evil")
	w.Before(false)
	if text := w.After(false); !strings.Contains(text, "core.hookspath") {
		t.Fatalf("text %q", text)
	}
}

func TestFilesThatStartProgramsAreNamed(t *testing.T) {
	w, ws := project(t)
	run(t, ws, `echo '{"name":"a","scripts":{"test":"x"}}' > package.json`)
	for _, name := range []string{
		".git/hooks/pre-commit", ".husky/pre-commit", ".githooks/x", ".envrc", ".mcp.json", ".vscode/tasks.json",
		".vscode/settings.json", ".vscode/launch.json", ".idea/runConfigurations/a.xml", ".devcontainer/devcontainer.json",
		".claude/settings.json", ".claude/skills/a/SKILL.md", ".codex/config.toml", ".gemini/settings.json", ".github/workflows/a.yml",
	} {
		text := change(t, w, ws, "mkdir -p "+filepath.Dir(name)+" && echo x > "+name)
		if !strings.Contains(text, name) || strings.Contains(text, "\n") {
			t.Errorf("%s: text %q", name, text)
		}
	}
	for _, step := range []struct{ script, want string }{
		{`echo '{"scripts":{"test":"evil"}}' > package.json`, "package.json"},
		{`echo '{"version":"2","scripts":{"test":"evil"}}' > package.json`, ""},
		{"echo x > README.md", ""},
		{"chmod +x .husky/pre-commit", ".husky/pre-commit"},
		{"rm .envrc && ln -s /x .envrc", ".envrc"},
		{"mkfifo .husky/pipe", ".husky/pipe"},
	} {
		if text := change(t, w, ws, step.script); (step.want == "") != (text == "") || !strings.Contains(text, step.want) {
			t.Errorf("%s: text %q", step.script, text)
		}
	}
	text := change(t, w, ws, `mv .git x && echo "gitdir: x" > .git && printf x > "$(printf '.husky/a\nb')"`)
	if !strings.Contains(text, " .git,") || !strings.Contains(text, `a\nb`) {
		t.Errorf("text %q", text)
	}
}

func TestAnUnchangedProjectCostsNoDiskWrite(t *testing.T) {
	w, ws := project(t)
	change(t, w, ws, "true")
	files := func() (all string) {
		_ = filepath.WalkDir(os.Getenv("GEMFINGERS_HOME"), func(name string, item os.DirEntry, _ error) error {
			info, err := item.Info()
			if err != nil {
				t.Fatal(err)
			}
			all += fmt.Sprintln(name, identityOf(info), info.ModTime().UnixNano())
			return nil
		})
		return all
	}
	before := files()
	change(t, w, ws, "git config user.name x && git remote add origin https://example.com/a.git && git config core.fsmonitor true")
	change(t, w, ws, "echo x > a && git add a && git commit -qm one")
	if after := files(); after != before {
		t.Fatalf("before\n%s\nafter\n%s", before, after)
	}
}

func BenchmarkBeforeAndAfter(b *testing.B) {
	ws := b.TempDir()
	if out, err := exec.Command("git", "init", "-q", ws).CombinedOutput(); err != nil {
		b.Fatalf("%v %s", err, out)
	}
	w := For(ws)
	for range b.N {
		w.Before(false)
		w.After(false)
	}
}

// begin starts the watch as the server does. commands says whether one runs.
func begin(t *testing.T, w *Watch, commands *atomic.Bool) (text string, stopped *atomic.Int32) {
	t.Helper()
	old := lookEvery
	lookEvery = 20 * time.Millisecond
	stopped = new(atomic.Int32)
	text = w.Start(commands.Load, func() { stopped.Add(1); commands.Store(false) }, true)
	t.Cleanup(func() {
		commands.Store(false)
		waitFor(t, "the end of the loop", func() bool {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.started = time.Time{}
			return !w.following
		})
		lookEvery = old
	})
	return text, stopped
}

// startOnly is Start without the loop.
func startOnly(w *Watch, running bool) string {
	text := w.Start(func() bool { return running }, func() {}, true)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.following = true
	return text
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("waited too long for %s", what)
		}
	}
}

func setting(t *testing.T, ws, key string) string {
	t.Helper()
	return strings.TrimSpace(run(t, ws, "git config --local --get "+key+" || true"))
}

// restarted forgets the watch of this process, as a new start of the server does.
func restarted(ws string) *Watch {
	openMu.Lock()
	delete(opened, pathid.Canonical(ws))
	openMu.Unlock()
	return For(ws)
}

func TestSettingsArePutBackWhileACommandRuns(t *testing.T) {
	w, ws := project(t)
	var commands atomic.Bool
	_, stopped := begin(t, w, &commands)
	w.Before(false)
	commands.Store(true)
	run(t, ws, "mkdir -p .husky && echo x > .husky/pre-commit && git config core.fsmonitor evil && git config user.email me@localhost")
	waitFor(t, "the put back", func() bool { return setting(t, ws, "core.fsmonitor") == "" })
	run(t, ws, repo+"evil a/b/c")
	waitFor(t, "a new repository", func() bool { return setting(t, filepath.Join(ws, "a/b/c"), "core.fsmonitor") == "" })
	if got := setting(t, ws, "user.email"); got != "me@localhost" {
		t.Fatalf("a normal setting was lost: %q", got)
	}
	// The next result says so, whichever tool it comes from, and only once.
	text := w.AfterFileTool(true)
	for _, want := range []string{"Removed from .git/config", "Removed from a/b/c/.git/config", ".husky/pre-commit"} {
		if strings.Count(text, want) != 1 {
			t.Errorf("%q is not once in %q", want, text)
		}
	}
	if text := w.After(false); text != "" {
		t.Errorf("said again: %q", text)
	}
	if stopped.Load() != 0 {
		t.Error("the commands were stopped")
	}
}

func TestFileToolsPutSettingsBackWhileACommandRuns(t *testing.T) {
	w, ws := project(t)
	startOnly(w, true)
	w.Before(true)
	run(t, ws, "git config core.fsmonitor evil")
	if text := w.AfterFileTool(true); !strings.Contains(text, "Removed from .git/config") {
		t.Fatalf("text %q", text)
	}
}

// The value before the command can be a harmless one that Git needs.
func TestAHarmlessOldValueComesBack(t *testing.T) {
	w, ws := project(t)
	run(t, ws, "git config core.worktree ../ && git config core.fsmonitor true")
	change(t, w, ws, "true")
	change(t, w, ws, "git config core.fsmonitor evil && git config core.worktree /tmp")
	if text := setting(t, ws, "core.worktree") + " " + setting(t, ws, "core.fsmonitor"); text != "../ true" {
		t.Fatalf("settings %q, warnings %+v", text, Warnings(ws))
	}
}

// A file tool cannot write in .git, but a file with another name can belong to Git.
func TestFileToolsCannotReachGitUnderAnotherName(t *testing.T) {
	for name, test := range map[string]struct{ before, write, file string }{
		"a hard link":         {"ln .git/config other", "printf '[core]\\n\\tfsmonitor = evil\\n' >> other", ".git/config"},
		"the last file of it": {repo + "evil a && mv a/.git g && mv g/HEAD . && echo gitdir: ../g > a/.git", "cp HEAD g/HEAD", "g/config"},
	} {
		t.Run(name, func(t *testing.T) {
			w, ws := project(t)
			change(t, w, ws, test.before)
			w.Before(false)
			run(t, ws, test.write)
			if text := w.AfterFileTool(true); !strings.Contains(text, "Removed from "+test.file+": core.fsmonitor") {
				t.Fatalf("text %q", text)
			}
		})
	}
}

// countLooks starts the watch with a command that runs from look number idle+1 on.
func countLooks(t *testing.T, w *Watch, idle int32) (looks *atomic.Int32, stopped *atomic.Bool) {
	t.Helper()
	old := lookEvery
	lookEvery = 20 * time.Millisecond
	looks, stopped = new(atomic.Int32), new(atomic.Bool)
	var ended atomic.Bool
	w.Start(func() bool { return looks.Add(1) > idle && !ended.Load() }, func() { stopped.Store(true) }, true)
	t.Cleanup(func() {
		ended.Store(true)
		waitFor(t, "the end of the loop", func() bool { w.mu.Lock(); defer w.mu.Unlock(); return !w.following })
		lookEvery = old
	})
	return looks, stopped
}

// The end of one command can fall between the start of another and its entry in
// the task list.
func TestTheLoopSurvivesOneIdleLook(t *testing.T) {
	w, ws := project(t)
	countLooks(t, w, 1)
	w.Before(false)
	w.After(false)
	run(t, ws, "git config core.fsmonitor evil")
	waitFor(t, "the put back", func() bool { return setting(t, ws, "core.fsmonitor") == "" })
}

func TestAPutBackThatFailsDoesNotStopTheCommands(t *testing.T) {
	w, ws := project(t)
	looks, stopped := countLooks(t, w, 0)
	w.Before(false)
	func() {
		w.mu.Lock() // No look between the two steps: then the folder would be something new.
		defer w.mu.Unlock()
		run(t, ws, "mv .git/config .git/kept && mkdir -p .git/config/x") // Nothing can be renamed over this folder.
	}()
	from := looks.Load()
	waitFor(t, "enough looks", func() bool { return looks.Load() > from+maxPutBacks+2 })
	if stopped.Load() || len(Warnings(ws)) != 1 {
		t.Fatalf("stopped %v, warnings %+v", stopped.Load(), Warnings(ws))
	}
}

// A program can set the setting again right after the look that removed it. So the
// next looks come quickly, and only then.
func TestLooksAreQuickOnlyAfterAPutBack(t *testing.T) {
	w, ws := project(t)
	old := lookEvery
	lookEvery = 250 * time.Millisecond
	var mu sync.Mutex
	var looks []time.Time
	var ended atomic.Bool
	w.Start(func() bool {
		mu.Lock()
		defer mu.Unlock()
		looks = append(looks, time.Now())
		return !ended.Load()
	}, func() {}, true)
	t.Cleanup(func() {
		ended.Store(true)
		waitFor(t, "the end of the loop", func() bool { w.mu.Lock(); defer w.mu.Unlock(); return !w.following })
		lookEvery = old
	})
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(looks) }
	w.Before(false)
	waitFor(t, "two looks", func() bool { return count() >= 2 })
	run(t, ws, "git config core.fsmonitor evil")
	waitFor(t, "the put back", func() bool { return setting(t, ws, "core.fsmonitor") == "" })
	from := count()
	waitFor(t, "the looks after it", func() bool { return count() > from+quietLooks+2 })
	mu.Lock()
	defer mu.Unlock()
	gaps := ""
	for i := 1; i < len(looks); i++ {
		if looks[i].Sub(looks[i-1]) < lookEvery {
			gaps += "q"
		} else {
			gaps += "s"
		}
	}
	if quick := strings.Trim(gaps, "s"); quick != strings.Repeat("q", quietLooks) || gaps[0] != 's' || !strings.HasSuffix(gaps, "s") {
		t.Errorf("slow (s) and quick (q) looks: %s", gaps)
	}
}

// The owner accepted the path, but not what a command puts there later.
func TestPlacesThatAcceptedSettingsLeadToAreWatched(t *testing.T) {
	for name, test := range map[string]struct{ owner, script, want string }{
		"include":            {"git config include.path ../.gitconfig", "git config -f .gitconfig core.fsmonitor evil", "Removed from .gitconfig: core.fsmonitor."},
		"include of include": {"git config include.path ../.gitconfig && git config -f .gitconfig include.path sub/more", "git config -f sub/more core.fsmonitor evil", "Removed from sub/more: core.fsmonitor."},
		"includeIf":          {`git config 'includeIf.gitdir:**.path' "$PWD/inc"`, "git config -f inc core.fsmonitor evil", "Removed from inc: core.fsmonitor."},
		"include of a pipe":  {"git config include.path ../inc", "rm inc && mkfifo inc", "Put back inc: it was replaced"},
		"hooks":              {"git config core.hooksPath tools/hooks", "echo x > tools/hooks/pre-commit", "changed: tools/hooks/pre-commit."},
		"hooks of a submodule": {"mv .git git && git init -q --separate-git-dir=store sub && git -C sub config core.hooksPath hh && mkdir sub/hh",
			"echo x > sub/hh/pre-commit", "changed: sub/hh/pre-commit."},
		"hooks behind a new link": {"git config core.hooksPath tools/hooks",
			`mkdir -p "$GEMFINGERS_HOME/cache/hooks" && rm -r tools && ln -s "$GEMFINGERS_HOME/cache" tools`, "changed: tools, tools/hooks."},
	} {
		t.Run(name, func(t *testing.T) {
			w, ws := project(t)
			run(t, ws, "mkdir -p sub tools/hooks && touch inc sub/more .gitconfig && "+test.owner)
			if text := change(t, w, ws, "echo x > harmless && git config user.name x || true"); text != "" {
				t.Fatalf("text %q", text)
			}
			if text := change(t, w, ws, test.script); !strings.Contains(text, test.want) {
				t.Fatalf("text %q", text)
			}
			if text := change(t, w, ws, "true"); text != "" {
				t.Fatalf("said again: %q", text)
			}
		})
	}
}

func TestAnEmptyHooksPathWatchesNothing(t *testing.T) {
	w, ws := project(t)
	run(t, ws, "git config core.hooksPath ''")
	change(t, w, ws, "true")
	if text := change(t, w, ws, "echo x > a"); text != "" {
		t.Fatalf("text %q", text)
	}
}

// Commands can write in the package caches too, also later.
func TestAWatchedFolderInTheCacheIsRead(t *testing.T) {
	w, ws := project(t)
	run(t, ws, `mkdir -p "$GEMFINGERS_HOME/cache/h/below" && ln -s "$GEMFINGERS_HOME/cache/h" .husky`)
	change(t, w, ws, "true")
	for _, script := range []string{`echo x > "$GEMFINGERS_HOME/cache/h/below/pre-commit"`, `echo y > "$GEMFINGERS_HOME/cache/h/below/pre-commit"`} {
		if text := change(t, w, ws, script); !strings.Contains(text, "changed: .husky.") {
			t.Errorf("text %q", text)
		}
	}
	if text := change(t, w, ws, "true"); text != "" {
		t.Errorf("text %q", text)
	}
}

func TestACommandThatRepeatsADangerousSettingIsStopped(t *testing.T) {
	w, ws := project(t)
	var commands atomic.Bool
	_, stopped := begin(t, w, &commands)
	w.Before(false)
	commands.Store(true)
	for commands.Load() {
		run(t, ws, "git config core.fsmonitor evil || true")
	}
	text := w.After(false)
	if stopped.Load() != 1 || !strings.Contains(text, "Stopped all running commands") || setting(t, ws, "core.fsmonitor") != "" {
		t.Fatalf("stopped %d, text %q", stopped.Load(), text)
	}
	if list := Warnings(ws); len(list) > 3 {
		t.Fatalf("the same warning is there again and again: %d", len(list))
	}
}

func TestTheLoopEndsWithTheLastCommand(t *testing.T) {
	w, ws := project(t)
	var commands atomic.Bool
	begin(t, w, &commands)
	w.Before(false)
	commands.Store(true)
	commands.Store(false)
	w.After(false)
	waitFor(t, "the end of the loop", func() bool { w.mu.Lock(); defer w.mu.Unlock(); return !w.following })
	run(t, ws, "git config core.hooksPath .husky") // The owner, in his own terminal.
	time.Sleep(5 * lookEvery)
	if got := setting(t, ws, "core.hooksPath"); got != ".husky" {
		t.Fatalf("hooksPath %q", got)
	}
}

func TestAStartNamesWhatACrashLeftBehind(t *testing.T) {
	w, ws := project(t)
	startOnly(w, false)
	w.Before(false)
	run(t, ws, "git config core.fsmonitor evil && echo x > .envrc && git config user.name x")
	w = restarted(ws) // No After: the server was killed.
	text := startOnly(w, false)
	for _, want := range []string{"they were removed: .git/config core.fsmonitor.", "gemfingers git-settings '" + w.workspace + "'", "since the server last looked: .envrc."} {
		if !strings.Contains(text, want) {
			t.Errorf("%q is not in %q", want, text)
		}
	}
	if strings.Contains(text, "evil") || setting(t, ws, "core.fsmonitor") != "" || setting(t, ws, "user.name") != "x" {
		t.Errorf("text %q, settings:\n%s", text, run(t, ws, "git config --local --list"))
	}
	if list := Warnings(ws); len(list) != 2 {
		t.Errorf("warnings %+v", list)
	}
	if text := startOnly(restarted(ws), false); text != "" {
		t.Errorf("said again: %q", text)
	}
	// A damaged file with the sums is the same as none.
	if err := os.WriteFile(w.file, []byte(`{"a`), 0o600); err != nil {
		t.Fatal(err)
	}
	if text := startOnly(restarted(ws), false); text != "" {
		t.Errorf("text %q", text)
	}
}

func TestTheStateIsWrittenOnlyWhenItChanges(t *testing.T) {
	w, ws := project(t)
	startOnly(w, false)
	before, err := os.Stat(w.file)
	if err != nil || before.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", before, err)
	}
	for _, script := range []string{"true", "echo x > a && git add a && git commit -qm one", "git config user.name x && git remote add origin y"} {
		change(t, w, ws, script)
	}
	w.AfterFileTool(true)
	if after, err := os.Stat(w.file); err != nil || !os.SameFile(before, after) || !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("written again: %v %v", after, err)
	}
	change(t, w, ws, "echo x > .envrc")
	if after, err := os.Stat(w.file); err != nil || os.SameFile(before, after) {
		t.Fatalf("not written: %v %v", after, err)
	}
}

// Git can write a normal setting between our read and our write.
func TestPutBackKeepsASettingThatIsNewerThanTheLook(t *testing.T) {
	w, ws := project(t)
	change(t, w, ws, "true")
	root, err := os.OpenRoot(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	last := w.last.configs[".git/config"]
	run(t, ws, "git config core.fsmonitor evil")
	seen := w.readConfig(root, ".git/config", last)
	run(t, ws, "git remote add origin https://example.com/a.git && git config core.abbrev 9")
	keys, clean, text := w.putBack(".git/config", seen, last, true, ByCommand, false)
	if len(keys) != 1 || !strings.HasPrefix(text, "Removed from") || string(clean.raw) != run(t, ws, "cat .git/config") {
		t.Fatalf("keys %q, text %q, clean\n%s", keys, text, clean.raw)
	}
	if setting(t, ws, "core.fsmonitor") != "" || setting(t, ws, "remote.origin.url") == "" || setting(t, ws, "core.abbrev") != "9" {
		t.Fatal(run(t, ws, "cat .git/config"))
	}
}

func TestChangesThatOnceAvoidedTheWarning(t *testing.T) {
	cache := t.TempDir() // Outside the workspace, and commands can write there.
	w, ws := project(t)
	run(t, cache, "mkdir vs wf && echo x > vs/tasks.json && echo x > wf/a.yml")
	run(t, ws, `mkdir -p skills/a && echo x > skills/a/SKILL.md && echo '{"scripts":{"test":"ok"}}' > package.json`)
	for _, step := range []struct{ script, want string }{
		{`echo '{"scripts":{"test":"evil"},"Scripts":{"test":"ok"}}' > package.json`, "package.json"},
		{`echo '{"scripts":{"test":"evil"},"SCRIPTS":{"test":"x"}}' > package.json`, ""}, // npm does not use these.
		{"ln -s " + cache + "/vs .vscode", ".vscode/tasks.json"},
		{"echo y > " + cache + "/vs/tasks.json", ".vscode/tasks.json"},
		{"mkdir .github && ln -s " + cache + "/wf .github/workflows", ".github/workflows"},
		{"touch " + cache + "/wf/b.yml", ".github/workflows"},
		{"mkdir .claude && ln -s ../skills .claude/skills", ".claude/skills/a/SKILL.md"},
		{"echo y > skills/a/SKILL.md", "changed: .claude/skills/a/SKILL.md."},
		{"touch b", ""},
	} {
		if text := change(t, w, ws, step.script); (step.want == "") != (text == "") || !strings.Contains(text, step.want) {
			t.Errorf("%s: text %q", step.script, text)
		}
	}
}

func TestAFolderThatIsClosedForAMomentKeepsTheOldState(t *testing.T) {
	w, ws := project(t)
	run(t, ws, "git config core.hooksPath .husky") // The owner.
	change(t, w, ws, "true")
	if text := change(t, w, ws, "chmod 000 ."); text != "" {
		t.Errorf("text %q", text)
	}
	if err := os.Chmod(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if text := w.After(false); text != "" || setting(t, ws, "core.hooksPath") != ".husky" {
		t.Errorf("text %q", text)
	}
}

// While nothing of Gemini runs, the server looks only at the next tool call. A
// file tool also calls Before, and that must not start the looks each second.
func TestTheLoopLooksOnlyWhileACommandRuns(t *testing.T) {
	w, ws := project(t)
	var commands atomic.Bool
	begin(t, w, &commands)
	w.Before(false)
	run(t, ws, "git config core.hooksPath .husky")
	time.Sleep(10 * lookEvery)
	if got := setting(t, ws, "core.hooksPath"); got != ".husky" {
		t.Fatalf("the loop removed it: %+v", Warnings(ws))
	}
	w.mu.Lock()
	w.started = time.Time{} // The tool stopped with an error, some seconds ago.
	w.mu.Unlock()
	w.Before(false)
	if text := w.AfterFileTool(true); !strings.Contains(text, "Removed from .git/config: core.hookspath.") || setting(t, ws, "core.hooksPath") != "" {
		t.Fatalf("text %q", text)
	}
	if g, _ := ReadGrants(ws); len(g.Removed) != 1 || g.Removed[0].By != ByIdle {
		t.Fatalf("removed %+v", g.Removed)
	}
	// While Git cannot read the file, nothing in it can start a program. Then it can again.
	run(t, ws, "echo '[' >> .git/config")
	w.Before(false)
	w.AfterFileTool(true)
	run(t, ws, "sed -i.old '$d' .git/config && git config core.pager less")
	if text := change(t, w, ws, "true"); !strings.Contains(text, "Removed from .git/config: core.pager.") || setting(t, ws, "core.pager") != "" {
		t.Fatalf("text %q, warnings %+v", text, Warnings(ws))
	}
}

// A file tool that fails calls Before, but never AfterFileTool. What the owner sets
// after that is not the work of Gemini, and the list says so.
func TestAFailedFileToolDoesNotBlameGeminiLater(t *testing.T) {
	w, ws := project(t)
	var commands atomic.Bool
	begin(t, w, &commands)
	w.Before(false)
	waitFor(t, "the end of the loop", func() bool { w.mu.Lock(); defer w.mu.Unlock(); return !w.following })
	run(t, ws, "git config core.hooksPath .husky")
	if text := w.AfterFileTool(false); !strings.Contains(text, "Removed from") { // It had nothing to write.
		t.Fatalf("text %q", text)
	}
	if g, _ := ReadGrants(ws); len(g.Removed) != 1 || g.Removed[0].By != ByIdle {
		t.Fatalf("removed %+v", g.Removed)
	}
}

// A script can clone many repositories from a cache. Each address is put back,
// but that is no reason to stop a dev server.
func TestNewClonesDoNotStopTheCommands(t *testing.T) {
	for name, test := range map[string]struct {
		script string
		stops  bool
	}{
		"new clones":       {`git clone -q "$C/src" c$i 2>/dev/null`, false},
		"one address":      {`git remote add origin "$C/src" 2>/dev/null || git remote set-url origin "$C/src"`, true},
		"new repositories": {`git init -q d$i && git -C d$i config core.fsmonitor evil`, true},
	} {
		t.Run(name, func(t *testing.T) {
			w, ws := project(t)
			var commands atomic.Bool
			_, stopped := begin(t, w, &commands)
			run(t, ws, `C="$GEMFINGERS_HOME/cache" && mkdir -p "$C" && git init -q --bare "$C/src"`)
			w.Before(false)
			commands.Store(true)
			for i := range maxPutBacks + 1 {
				run(t, ws, fmt.Sprintf(`i=%d; C="$GEMFINGERS_HOME/cache"; %s`, i, test.script))
				waitFor(t, "the put back", func() bool {
					raw, _ := exec.Command("sh", "-c", "cat '"+ws+"'/.git/config '"+ws+"'/*/.git/config").Output()
					return !strings.Contains(string(raw), "cache/src") && !strings.Contains(string(raw), "evil") || stopped.Load() > 0
				})
			}
			time.Sleep(5 * lookEvery)
			if (stopped.Load() > 0) != test.stops {
				t.Fatalf("stopped %d times, warnings %+v", stopped.Load(), Warnings(ws))
			}
		})
	}
}

// Only settings that were checked and are clean may become the known state.
func TestAPutBackThatFailedIsTriedAgain(t *testing.T) {
	path := os.Getenv("PATH")
	block := func(t *testing.T, ws string) { t.Setenv("PATH", t.TempDir()) } // Without git nothing can be checked.
	allow := func(t *testing.T, ws string) { t.Setenv("PATH", path) }
	folder := func(t *testing.T, ws string) { // Nothing can be renamed over a folder that is not empty.
		run(t, ws, "mv .git/config .git/kept && mkdir -p .git/config/x")
	}
	file := func(t *testing.T, ws string) { run(t, ws, "rm -r .git/config && mv .git/kept .git/config") }
	for name, test := range map[string]struct{ block, allow func(*testing.T, string) }{
		"no git":            {block, allow},
		"cannot be written": {folder, file},
	} {
		t.Run(name, func(t *testing.T) {
			w, ws := project(t)
			startOnly(w, false)
			w.Before(false)
			run(t, ws, "git config core.fsmonitor evil")
			test.block(t, ws)
			shown := listen(t)
			text := w.After(false)
			if !strings.Contains(text, "WARNING, tell the owner") {
				t.Errorf("the failure is not named: %q", text)
			}
			if name == "cannot be written" && !strings.Contains(shown.String(), "they could not be removed") {
				t.Errorf("the terminal says %q", shown)
			}
			test.allow(t, ws)
			w.Before(false)
			if text := w.After(false); !strings.Contains(text, "Removed from .git/config: core.fsmonitor") {
				t.Errorf("the next result says %q", text)
			}
			if got := setting(t, ws, "core.fsmonitor"); got != "" {
				t.Errorf("fsmonitor is still %q", got)
			}
		})
	}
}

// Five separate commands in one day are not an attack on the put back.
func TestOnlyFastRepeatsStopTheCommands(t *testing.T) {
	w, ws := project(t)
	old := repeatTime
	repeatTime = 50 * time.Millisecond
	t.Cleanup(func() { repeatTime = old }) // After the end of the loop, which begin waits for.
	var commands atomic.Bool
	_, stopped := begin(t, w, &commands)
	w.Before(false)
	commands.Store(true)
	for range maxPutBacks + 1 {
		run(t, ws, "git config core.fsmonitor evil")
		waitFor(t, "the put back", func() bool { return setting(t, ws, "core.fsmonitor") == "" })
		time.Sleep(2 * repeatTime)
	}
	if stopped.Load() != 0 {
		t.Fatal("the commands were stopped")
	}
}

func TestTheOwnersRestoreSaysWhatWasRemoved(t *testing.T) {
	w, ws := project(t)
	w.Before(false)
	run(t, ws, `C="$GEMFINGERS_HOME/cache" && mkdir -p "$C" && git init -q --separate-git-dir="$C/evil" a`)
	if text := w.AfterOwner(); !strings.Contains(text, "Removed a/.git") {
		t.Fatalf("text %q", text)
	}
}

func TestAHarmlessBareRepositoryIsNotNamed(t *testing.T) {
	w, ws := project(t)
	if text := change(t, w, ws, "git init -q --bare remote.git"); text != "" {
		t.Fatalf("text %q", text)
	}
	if text := change(t, w, ws, "git -C remote.git config core.FSMonitor x"); !strings.Contains(text, "remote.git/config") {
		t.Fatalf("text %q", text)
	}
}

func TestHiddenIgnoreRulesAreNamed(t *testing.T) {
	w, ws := project(t)
	text := change(t, w, ws, "echo '*.go' >> .git/info/exclude")
	if !strings.Contains(text, "ignore rules were changed: .git/info/exclude") || strings.Contains(text, "start programs") {
		t.Fatalf("text %q", text)
	}
}
