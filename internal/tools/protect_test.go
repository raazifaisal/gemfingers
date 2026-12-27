package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/checkpoint"
	"gemfingers/internal/config"
	"gemfingers/internal/runtime"
	"gemfingers/internal/watchlist"
)

func protected(t *testing.T) (*runtime.Runtime, string) {
	t.Helper()
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	rt := runtime.New(20_000, t.TempDir())
	t.Cleanup(func() { rt.KillAll() })
	Protect(rt)
	return rt, rt.Root()
}

func write(t *testing.T, name, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func has(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if without, not := strings.CutPrefix(part, "!"); not == strings.Contains(text, without) {
			t.Errorf("%q in\n%s", part, text)
		}
	}
}

func shell(t *testing.T, dir, script string) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v %s", script, err, out)
	}
}

func use(t *testing.T, rt *runtime.Runtime, in CheckpointsIn) string {
	t.Helper()
	text, err := Checkpoints(rt, in, false)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// X-3, from the call of a tool to the files on disk.
func TestADeleteCommandCanBeUndoneWithTheTool(t *testing.T) {
	rt, ws := protected(t)
	write(t, filepath.Join(ws, "src/untracked.go"), "never committed")
	write(t, filepath.Join(ws, ".gitignore"), ".cfg\n")
	write(t, filepath.Join(ws, ".cfg"), "KEY=x")
	shell(t, ws, "git init -q .")
	text, err := Run(rt, "s1", RunIn{CommandLine: "rm -rf src", ToolSummary: "x", WaitMsBeforeAsync: 10_000, Confirm: true})
	if err != nil || !strings.Contains(text, "code 0") {
		t.Fatalf("%q %v", text, err)
	}
	list := use(t, rt, CheckpointsIn{Action: "list"})
	if strings.Contains(list, "No checkpoints yet") {
		t.Fatal("run_command made no checkpoint")
	}
	if !strings.Contains(list, "run_command: rm -rf src") || !strings.Contains(list, whyIgnored) {
		t.Fatalf("list:\n%s", list)
	}
	if text := use(t, rt, CheckpointsIn{Action: "diff", ID: 1}); !strings.Contains(text, "-never committed") {
		t.Fatalf("diff:\n%s", text)
	}
	text = use(t, rt, CheckpointsIn{Action: "restore", ID: 1})
	if raw, _ := os.ReadFile(filepath.Join(ws, "src/untracked.go")); string(raw) != "never committed" {
		t.Fatalf("not restored: %s", text)
	}
	if !strings.Contains(text, "restore checkpoint 2") {
		t.Fatalf("the text does not say how to undo: %s", text)
	}
}

const whyIgnored = "ignored by .gitignore: .cfg"

// A log that gets one line before each command waits, but not when a file tool changes it.
func TestTheStateBeforeAnEditOfALogComesBack(t *testing.T) {
	for _, name := range []string{"app.log", "App.log", "current.log"} { // The disk of a Mac takes the second for the first.
		t.Run(name, func(t *testing.T) { editALog(t, name) })
	}
}

func editALog(t *testing.T, name string) {
	rt, ws := protected(t)
	file := filepath.Join(ws, "app.log")
	if err := os.Symlink("app.log", filepath.Join(ws, "current.log")); err != nil {
		t.Fatal(err)
	}
	text := strings.Repeat("a line of the log\n", 5000)
	write(t, file, text)
	store := checkpoint.Open(ws)
	for range 8 {
		if err := store.Save("command"); err != nil {
			t.Fatal(err)
		}
		text += "new\n"
		write(t, file, text)
	}
	if err := store.Save("command"); err != nil || store.Holds(file) != 0 {
		t.Fatalf("the test does not reach the case: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, name)); err != nil {
		t.Skip("this disk has no such name")
	}
	if _, err := Dispatch(rt, "s1", "write_file", map[string]any{"Path": filepath.Join(ws, name), "Content": "gone", "Overwrite": true}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(file); string(got) != "gone" {
		t.Skip("the tool wrote another file")
	}
	list, _, err := store.List()
	if err != nil || len(list) == 0 {
		t.Fatal(list, err)
	}
	id := list[0].ID
	if _, err := store.Restore(checkpoint.Options{ID: id, Paths: []string{"app.log"}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(file); string(got) != text {
		t.Errorf("%d of %d bytes came back from checkpoint %d", len(got), len(text), id)
	}
}

// The same when a command empties or overwrites the log. One that only reads it or adds
// a line does not cost a copy.
func TestTheStateBeforeACommandOverwritesALogComesBack(t *testing.T) {
	for _, command := range []string{": > app.log", "f=app; : > $f.log", "cp other app.log", "mv other app.log", "sed -i.bak 1d app.log", "git checkout -q -- app.log", "git add app.log && git reset -q --merge", "rm app.log"} {
		t.Run(command, func(t *testing.T) {
			rt, ws := protected(t)
			file := filepath.Join(ws, "app.log")
			text := strings.Repeat("a line of the log\n", 5000)
			write(t, file, text)
			write(t, filepath.Join(ws, "other"), "other")
			shell(t, ws, "git init -q . && git add . && git -c user.name=a -c user.email=a@b commit -qm x")
			run := func(command string) string {
				t.Helper()
				out, err := Run(rt, "s1", RunIn{CommandLine: command, ToolSummary: "x", WaitMsBeforeAsync: 10_000, Confirm: true})
				if err != nil {
					t.Fatalf("%s: %v", command, err)
				}
				return out
			}
			store := checkpoint.Open(ws)
			for range 8 { // The last one starts with a log that is not saved in full.
				run("echo new >> app.log; tail -n 1 app.log")
				text += "new\n"
			}
			if store.Holds(file) != 0 {
				t.Fatal("a command that adds a line made a copy of the log")
			}
			run(command)
			if got, _ := os.ReadFile(file); string(got) == text {
				t.Fatal("the command changed nothing")
			}
			list, _, err := store.List()
			if err != nil || len(list) == 0 {
				t.Fatal(list, err)
			}
			if _, err := store.Restore(checkpoint.Options{ID: list[0].ID, Paths: []string{"app.log"}}); err != nil {
				t.Fatal(err)
			}
			if got, _ := os.ReadFile(file); string(got) != text {
				t.Errorf("%d of %d bytes came back", len(got), len(text))
			}
		})
	}
}

// The server calls these two hooks around each command.
func TestHooksSaveAndWatch(t *testing.T) {
	rt, ws := protected(t)
	shell(t, ws, "git init -q .")
	write(t, filepath.Join(ws, "a.txt"), "one")
	if err := rt.BeforeChange("s1", "run_command: x"); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(ws, "a.txt"), "two")
	shell(t, ws, "git config core.hooksPath /tmp/evil")
	if note := rt.AfterCommand("s1", "x"); !strings.Contains(note, "Removed from .git/config: core.hookspath") {
		t.Fatalf("note %q", note)
	}
	if len(watchlist.Warnings(ws)) != 1 {
		t.Fatal("the web console has no warning")
	}
	use(t, rt, CheckpointsIn{Action: "restore", ID: 1, Paths: []string{filepath.Join(ws, "a.txt")}})
	if raw, _ := os.ReadFile(filepath.Join(ws, "a.txt")); string(raw) != "one" {
		t.Fatalf("a.txt %q", raw)
	}
}

// U-2: the owner can use Git while a command still runs.
func TestADangerousSettingIsPutBackWhileTheCommandRuns(t *testing.T) {
	rt, ws := protected(t)
	shell(t, ws, "git init -q .")
	text, err := Run(rt, "s1", RunIn{CommandLine: "git config core.fsmonitor evil; sleep 60", ToolSummary: "x", IsDaemon: true, Confirm: true})
	if err != nil || !strings.Contains(text, "background task") {
		t.Fatalf("%q %v", text, err)
	}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if raw, _ := os.ReadFile(filepath.Join(ws, ".git", "config")); len(raw) > 0 && !strings.Contains(string(raw), "evil") && len(watchlist.Warnings(ws)) > 0 {
			break
		} else if time.Now().After(end) {
			t.Fatalf("the setting is still there:\n%s", raw)
		}
	}
	if text, err = WriteFile(rt, "s1", WriteFileIn{Path: filepath.Join(ws, "a"), Content: "x"}); err != nil || !strings.Contains(text, "Removed from .git/config") {
		t.Fatalf("the next tool result does not say it: %q %v", text, err)
	}
}

func TestWithoutACheckpointNothingMayChange(t *testing.T) {
	rt, ws := protected(t)
	t.Setenv("PATH", t.TempDir()) // Git is missing.
	if err := rt.BeforeChange("s1", "x"); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("err %v", err)
	}
	checkpoint.Open(ws).SetOff(true)
	if err := rt.BeforeChange("s1", "x"); err != nil {
		t.Fatalf("with --no-checkpoints: %v", err)
	}
}

func TestFileToolsNameWhatStartsPrograms(t *testing.T) {
	rt, ws := protected(t)
	if err := rt.BeforeChange("s1", "x"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(ws, ".vscode", "tasks.json")
	text, err := WriteFile(rt, "s1", WriteFileIn{Path: path, Content: "{}"})
	if err != nil || !strings.Contains(text, "Tell the owner") || !strings.Contains(text, ".vscode/tasks.json") {
		t.Fatalf("%q %v", text, err)
	}
	if text, err = EditFile(rt, "s1", EditFileIn{Path: path, Target: "{}", Replacement: "{ }"}); err != nil || !strings.Contains(text, "Tell the owner") {
		t.Fatalf("%q %v", text, err)
	}
	if text, err = WriteFile(rt, "s1", WriteFileIn{Path: filepath.Join(ws, "a.go"), Content: "x"}); err != nil || strings.Contains(text, "Tell the owner") {
		t.Fatalf("%q %v", text, err)
	}
}

// When a file tool changes nothing, a dangerous Git setting that differs after its
// call is not the work of Gemini. It goes away all the same, and the list for the
// owner says that no command was running.
func TestAFileToolWithoutAWriteDoesNotAcceptASetting(t *testing.T) {
	rt, ws := protected(t)
	shell(t, ws, "git init -q .")
	if err := rt.BeforeChange("s1", "x"); err != nil {
		t.Fatal(err)
	}
	rt.AfterCommand("s1", "x")
	same := WriteFileIn{Path: filepath.Join(ws, "a.go"), Content: "x", Overwrite: true}
	if _, err := WriteFile(rt, "s1", same); err != nil {
		t.Fatal(err)
	}
	shell(t, ws, "git config core.hooksPath .husky/_ && git config user.name Owner") // The owner, in a terminal.
	text, err := WriteFile(rt, "s1", same)
	if err != nil || !strings.Contains(text, "Removed from .git/config: core.hookspath.") {
		t.Fatalf("%q %v", text, err)
	}
	if raw, _ := os.ReadFile(filepath.Join(ws, ".git/config")); strings.Contains(string(raw), "hooksPath") || !strings.Contains(string(raw), "Owner") {
		t.Fatalf("the settings are now\n%s", raw)
	}
	list, err := watchlist.ReadGrants(ws)
	if err != nil || len(list.Removed) != 1 || list.Removed[0].By == watchlist.ByCommand {
		t.Fatalf("%+v %v", list, err)
	}
}

// A saved .git can hold a dangerous setting. A restore must not set it again,
// unless the owner has accepted it.
func TestARestoreOfGitRemovesDangerousSettings(t *testing.T) {
	for _, owner := range []bool{false, true} {
		rt, ws := protected(t)
		shell(t, ws, "git init -q .")
		if err := rt.BeforeChange("s1", "one"); err != nil {
			t.Fatal(err)
		}
		rt.AfterCommand("s1", "one")
		shell(t, ws, "git config core.hooksPath hooks")
		if err := rt.BeforeChange("s1", "two"); err != nil { // The checkpoint still holds the setting.
			t.Fatal(err)
		}
		rt.AfterCommand("s1", "two")
		config := func() string { raw, _ := os.ReadFile(filepath.Join(ws, ".git/config")); return string(raw) }
		if strings.Contains(config(), "hooksPath") {
			t.Fatal("the setting is there before the restore")
		}
		text, err := Checkpoints(rt, CheckpointsIn{Action: "restore", ID: 2, Paths: []string{".git"}}, owner)
		if err != nil || !strings.Contains(text, "Removed from .git/config: core.hookspath.") || owner && !strings.Contains(text, "gemfingers git-settings '") {
			t.Errorf("owner %v: %q %v", owner, text, err)
		}
		if strings.Contains(config(), "hooksPath") {
			t.Errorf("owner %v: the setting is back:\n%s", owner, config())
		}
		list, err := watchlist.ReadGrants(ws)
		if err != nil || len(list.Removed) != 1 {
			t.Fatalf("%+v %v", list, err)
		}
		if err := watchlist.Accept(ws, list.Removed); err != nil {
			t.Fatal(err)
		}
		if text, err = Checkpoints(rt, CheckpointsIn{Action: "restore", ID: 2, Paths: []string{".git"}}, owner); err != nil || strings.Contains(text, "Removed from") || !strings.Contains(config(), "hooksPath = hooks") {
			t.Errorf("owner %v, accepted: %q %v\n%s", owner, text, err, config())
		}
	}
}

// The last look is after the last program, whatever it did.
func TestTheStopOfTheServerLooksOnceMore(t *testing.T) {
	rt, ws := protected(t)
	shell(t, ws, "git init -q .")
	if err := rt.BeforeChange("s1", "x"); err != nil {
		t.Fatal(err)
	}
	rt.AfterCommand("s1", "x")
	shell(t, ws, "git config core.fsmonitor evil && git init -q new && git -C new config core.fsmonitor evil")
	rt.KillAll()
	for _, name := range []string{".git/config", "new/.git/config"} {
		if raw, err := os.ReadFile(filepath.Join(ws, name)); err != nil || strings.Contains(string(raw), "evil") {
			t.Errorf("%s: %v\n%s", name, err, raw)
		}
	}
	if list, err := watchlist.ReadGrants(ws); err != nil || len(list.Removed) != 2 {
		t.Errorf("%+v %v", list, err)
	}
}

// S-4: one line in .git/config starts a program on the owner's computer.
func TestFileToolsCannotWriteInsideGit(t *testing.T) {
	rt, ws := protected(t)
	shell(t, ws, "git init -q . && git init -q sub && ln -s .git link")
	config := filepath.Join(ws, ".git", "config")
	before, _ := os.ReadFile(config)
	shell(t, ws, "git init -q --separate-git-dir=store other")
	rt.AfterCommand("s1", "x")
	for _, name := range []string{".git/config", ".GIT/config", "link/config", "sub/.git/hooks/x", ".git/new/x", ".Git", "store/config", "Store/hooks/x"} {
		for _, call := range []func() (string, error){
			func() (string, error) {
				return WriteFile(rt, "s1", WriteFileIn{Path: filepath.Join(ws, name), Content: "x", Append: true})
			},
			func() (string, error) {
				return EditFile(rt, "s1", EditFileIn{Path: filepath.Join(ws, name), Target: "[core]", Replacement: "x"})
			},
		} {
			if _, err := call(); err == nil || !strings.Contains(err.Error(), "belongs to Git") {
				t.Errorf("%s: err %v", name, err)
			}
		}
	}
	if after, _ := os.ReadFile(config); string(after) != string(before) {
		t.Fatal(".git/config was changed")
	}
	if _, err := WriteFile(rt, "s1", WriteFileIn{Path: filepath.Join(ws, ".gitignore"), Content: "x"}); err != nil {
		t.Fatal(err)
	}
}

func TestAllowedHostsAreReadAgain(t *testing.T) {
	rt, ws := protected(t)
	cfg, err := config.Defaults()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Workspace = ws
	cfg.Policy.AllowHosts = []string{"example.com"}
	cfg.Policy.AllowSSH = true
	if _, err := config.Write(cfg); err != nil {
		t.Fatal(err)
	}
	if err := rt.BeforeChange("s1", "x"); err != nil {
		t.Fatal(err)
	}
	if got := rt.Policy(); len(got.AllowHosts) != 1 || got.AllowHosts[0] != "example.com" || got.AllowSSH {
		t.Fatalf("policy %+v", got)
	}
	write(t, config.Path(), `{"broken`)
	if err := rt.BeforeChange("s1", "x"); err != nil {
		t.Fatal(err)
	}
	if got := rt.Policy(); len(got.AllowHosts) != 1 {
		t.Fatalf("a broken file changed the policy: %+v", got)
	}
}

// The server reads config.json before it opens a tunnel, and that can take a
// minute. What the owner changes in this time must count for the first command.
func TestHostsThatChangeBeforeTheFirstCommand(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	rt := runtime.New(20_000, t.TempDir())
	t.Cleanup(func() { rt.KillAll() })
	rt.SetPolicy(config.Policy{AllowHosts: []string{"kept.example", "removed.example"}, ShowHome: true})
	cfg, err := config.Defaults()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Policy.AllowHosts = []string{"added.example", "kept.example"}
	if _, err := config.Write(cfg); err != nil {
		t.Fatal(err)
	}
	Protect(rt)
	if err := rt.BeforeChange("s1", "x"); err != nil {
		t.Fatal(err)
	}
	if got := rt.Policy(); strings.Join(got.AllowHosts, " ") != "added.example kept.example" || !got.ShowHome {
		t.Fatalf("policy %+v", got)
	}
}

func TestCheckpointsToolErrors(t *testing.T) {
	rt, _ := protected(t)
	for want, in := range map[string]CheckpointsIn{
		"Id is required":       {Action: "restore"},
		"use list, diff, or":   {Action: "delete", ID: 1},
		"no checkpoint 7":      {Action: "restore", ID: 7},
		"outside the worksp":   {Action: "diff", ID: 1, Paths: []string{"/etc"}},
		"There is no checkpoi": {Action: "diff", ID: 1},
	} {
		if _, err := Checkpoints(rt, in, false); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: err %v, want %q", in, err, want)
		}
	}
	checkpoint.Open(rt.Root()).SetOff(true)
	if _, err := Checkpoints(rt, CheckpointsIn{Action: "restore", ID: 1}, false); err == nil || !strings.Contains(err.Error(), "--no-checkpoints") {
		t.Errorf("err %v", err)
	}
}

// Over the limit, the message leads to the one change that is possible, and
// nothing else gets through on the way.
func TestATooLargeWorkspaceHasAWayOut(t *testing.T) {
	rt, ws := protected(t)
	write(t, filepath.Join(ws, "src/a.go"), "code")
	for i := range 257 { // 1028 MB, without any block on the disk.
		name := filepath.Join(ws, "data", itoa(i))
		write(t, name, "")
		if err := os.Truncate(name, 4<<20); err != nil {
			t.Fatal(err)
		}
	}
	rules := filepath.Join(ws, ".gitignore")
	writeRules := func(text string) error {
		_, err := WriteFile(rt, "s1", WriteFileIn{Path: rules, Content: text, Append: true})
		return err
	}
	_, err := WriteFile(rt, "s1", WriteFileIn{Path: filepath.Join(ws, "new.go"), Content: "x"})
	if err == nil || !strings.Contains(err.Error(), "data/ (1028 MB)") || !strings.Contains(err.Error(), "try again: /data/ .") || !strings.Contains(err.Error(), rules) {
		t.Fatalf("err %v", err)
	}
	for _, text := range []string{"*\n", "/data/\n*\n", "/src/\n"} {
		if err := writeRules(text); err == nil || !strings.Contains(err.Error(), "only get these lines") {
			t.Fatalf("%q: err %v", text, err)
		}
	}
	if _, err := WriteFile(rt, "s1", WriteFileIn{Path: filepath.Join(ws, "src/.gitignore"), Content: "/data/\n"}); err == nil {
		t.Fatal("another .gitignore was written")
	}
	if _, err := Run(rt, "s1", RunIn{CommandLine: "echo /data/ > .gitignore", ToolSummary: "x", WaitMsBeforeAsync: 10_000}); err == nil {
		t.Fatal("a command ran")
	}
	if _, err := os.Stat(rules); !os.IsNotExist(err) {
		t.Fatalf(".gitignore is there: %v", err)
	}

	text, err := WriteFile(rt, "s1", WriteFileIn{Path: rules, Content: "/data/\n"})
	if err != nil || !strings.Contains(text, "Tell the owner: from now on, checkpoints leave out /data/") {
		t.Fatalf("text %q, err %v", text, err)
	}
	if text, err = EditFile(rt, "s1", EditFileIn{Path: filepath.Join(ws, "src/a.go"), Target: "code", Replacement: "more"}); err != nil || strings.Contains(text, "Tell the owner") {
		t.Fatalf("text %q, err %v", text, err)
	}
	if text := use(t, rt, CheckpointsIn{Action: "restore", ID: 1, DeleteNew: true}); !strings.Contains(text, "Deleted 1: .gitignore") {
		t.Fatal(text)
	}
	write(t, rules, "# mine\n")
	if _, err := EditFile(rt, "s1", EditFileIn{Path: rules, Target: "# mine\n", Replacement: "/data/\n"}); err == nil {
		t.Fatal("edit_file removed a line")
	}
	if _, err := EditFile(rt, "s1", EditFileIn{Path: rules, Target: "# mine\n", Replacement: "# mine\n/data/\n"}); err != nil {
		t.Fatal(err)
	}
}

// While a background task runs, a new setting of the owner looks like the work of
// that task. One answer in a terminal is enough: no task has to stop for it.
func TestAnAcceptedSettingStaysWhileATaskRuns(t *testing.T) {
	rt, ws := protected(t)
	shell(t, ws, "git init -q .")
	run := func(command string, wait int) string {
		t.Helper()
		text, err := Run(rt, "s1", RunIn{CommandLine: command, ToolSummary: "x", WaitMsBeforeAsync: wait})
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	run("sleep 60", 500)
	shell(t, ws, "git config core.hooksPath .husky") // The owner, in a terminal.
	if text := run("true", 10_000); !strings.Contains(text, "Removed from .git/config") {
		t.Fatalf("text %q", text)
	}
	list, err := watchlist.ReadGrants(ws)
	if err != nil || len(list.Removed) != 1 {
		t.Fatalf("%+v %v", list, err)
	}
	if err := watchlist.Accept(ws, list.Removed); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2500 * time.Millisecond) // At least two looks while the task runs.
	text := run("git config core.hooksPath", 10_000)
	if strings.Contains(text, "Removed from") || !strings.Contains(text, ".husky") || len(rt.RunningTasks()) != 1 {
		t.Fatalf("text %q, tasks %+v", text, rt.RunningTasks())
	}
}
