package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gemfingers/internal/checkpoint"
	"gemfingers/internal/config"
	"gemfingers/internal/watchlist"
)

// watched is a project that the server has looked at once. set changes Git settings,
// and look is what the server does around the next tool call: gemini says that a
// command made the change.
func watched(t *testing.T) (ws string, set func(args ...string), look func(gemini bool)) {
	t.Helper()
	ws = t.TempDir()
	set = func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", ws}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%q: %v %s", args, err, out)
		}
	}
	set("init", "-q")
	w := watchlist.For(ws)
	w.Start(func() bool { return false }, func() {}, true)
	return ws, set, func(gemini bool) {
		if !gemini {
			w.Before(false)
		}
		w.After(false)
	}
}

func setting(ws, key string) string {
	out, _ := exec.Command("git", "-C", ws, "config", "--local", "--get-all", key).Output()
	return strings.TrimSuffix(string(out), "\n")
}

func gitSettings(answers string, terminal bool, args ...string) (int, string) {
	var out bytes.Buffer
	code := runGitSettings(args, strings.NewReader(answers), terminal, &out, &out)
	return code, out.String()
}

func TestGitSettingsComeBackWithOneYes(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	ws, set, look := watched(t)
	if code, out := gitSettings("yes\n", true, ws); code != 0 || !strings.Contains(out, "No removed Git setting waits for you.") {
		t.Fatalf("code %d, %s", code, out)
	}
	// Git LFS and husky, set by the owner, and one setting of a command.
	set("config", "filter.lfs.clean", "git-lfs clean -- %f")
	set("config", "filter.lfs.smudge", "git-lfs smudge -- %f")
	set("config", "filter.lfs.process", "git-lfs filter-process")
	set("config", "filter.lfs.required", "true")
	set("config", "core.hooksPath", ".husky/_")
	look(false)
	set("config", "core.sshCommand", "evil")
	look(true)

	code, out := gitSettings("", false, "--show", ws)
	for _, want := range []string{
		`filter.lfs.clean = "git-lfs clean -- %f"`, `filter.lfs.smudge = "git-lfs smudge -- %f"`, `filter.lfs.process = "git-lfs filter-process"`,
		`core.hookspath = ".husky/_"`, `core.sshcommand = "evil"`, "while no command of Gemini was running", "Gemini or a program that it started probably set this",
		"You have accepted no Git setting here.", "gemfingers git-settings '" + ws,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("%q is not in\n%s", want, out)
		}
	}
	if code != 0 || strings.Index(out, "hookspath") > strings.Index(out, "sshcommand") {
		t.Errorf("code %d, the setting of the command is first:\n%s", code, out)
	}
	if code, out := gitSettings("yes\nyes\n", false, ws); code != 1 || !strings.Contains(out, "needs a person at a terminal") || setting(ws, "core.hooksPath") != "" {
		t.Errorf("without a terminal: code %d, %s", code, out)
	}
	if code, out := gitSettings("y\n", true, ws); code != 0 || strings.Count(out, "Not accepted.") != 2 || setting(ws, "core.hooksPath") != "" {
		t.Errorf("another answer: code %d, %s", code, out)
	}
	code, out = gitSettings("yes\nno\n", true, ws)
	if code != 0 || strings.Count(out, "Type yes: ") != 2 || strings.Count(out, "Accepted and set again.") != 1 {
		t.Errorf("code %d, %s", code, out)
	}
	look(false)
	for key, want := range map[string]string{
		"filter.lfs.clean": "git-lfs clean -- %f", "filter.lfs.smudge": "git-lfs smudge -- %f", "filter.lfs.process": "git-lfs filter-process",
		"filter.lfs.required": "true", "core.hooksPath": ".husky/_", "core.sshCommand": "",
	} {
		if got := setting(ws, key); got != want {
			t.Errorf("%s is %q", key, got)
		}
	}
	if code, out := gitSettings("", true, "--show", ws); code != 0 || !strings.Contains(out, "Accepted\n\n  .git/config\n") || strings.Count(out, "sshcommand") != 1 {
		t.Errorf("code %d, %s", code, out)
	}
}

// What people have in their projects: names, signing, aliases, diff tools, delta,
// Git LFS, and husky. Nothing may get lost, and one yes must be enough.
func TestTheUsualSettingsOfAnOwner(t *testing.T) {
	usual := [][2]string{
		{"user.name", "Owner"}, {"user.email", "me@localhost"}, {"user.signingKey", "~/.ssh/id_ed25519.pub"}, {"commit.gpgSign", "true"}, {"gpg.format", "ssh"},
		{"alias.co", "checkout"}, {"alias.lg", "log --graph --pretty=format:'%h %s'"}, {"diff.tool", "vscode"}, {"difftool.vscode.cmd", `code --wait --diff "$LOCAL" "$REMOTE"`},
		{"merge.tool", "vscode"}, {"mergetool.vscode.cmd", `code --wait "$MERGED"`}, {"core.pager", "delta"}, {"interactive.diffFilter", "delta --color-only"},
		{"delta.navigate", "true"}, {"merge.conflictStyle", "zdiff3"}, {"filter.lfs.clean", "git-lfs clean -- %f"}, {"filter.lfs.smudge", "git-lfs smudge -- %f"},
		{"filter.lfs.process", "git-lfs filter-process"}, {"filter.lfs.required", "true"}, {"core.hooksPath", ".husky/_"}, {"pull.rebase", "true"}, {"push.autoSetupRemote", "true"},
	}
	list := func(ws string) string {
		out, _ := exec.Command("git", "-C", ws, "config", "--local", "--list").Output()
		lines := strings.Split(string(out), "\n")
		slices.Sort(lines)
		return strings.Join(lines, "\n") + "\n"
	}
	t.Run("there before the first start", func(t *testing.T) {
		t.Setenv("GEMFINGERS_HOME", t.TempDir())
		ws := t.TempDir()
		run := func(args ...string) {
			if out, err := exec.Command("git", append([]string{"-C", ws}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
		}
		run("init", "-q")
		for _, item := range usual {
			run("config", item[0], item[1])
		}
		before, _ := os.ReadFile(filepath.Join(ws, ".git/config"))
		w := watchlist.For(ws)
		w.Start(func() bool { return false }, func() {}, true)
		w.Before(false)
		w.After(false)
		w.Stop()
		if after, _ := os.ReadFile(filepath.Join(ws, ".git/config")); !bytes.Equal(before, after) {
			t.Fatalf("before\n%s\nafter\n%s", before, after)
		}
	})
	t.Run("set later", func(t *testing.T) {
		t.Setenv("GEMFINGERS_HOME", t.TempDir())
		ws, set, look := watched(t)
		for _, item := range usual {
			set("config", item[0], item[1])
		}
		before := list(ws)
		look(false)
		after := list(ws)
		for _, want := range []string{"user.name=Owner", "user.signingkey=~/.ssh/id_ed25519.pub", "commit.gpgsign=true", "gpg.format=ssh", "diff.tool=vscode", "merge.tool=vscode", "delta.navigate=true", "merge.conflictstyle=zdiff3", "pull.rebase=true", "push.autosetupremote=true"} {
			if !strings.Contains(after, want+"\n") {
				t.Errorf("%s was removed", want)
			}
		}
		code, out := gitSettings("yes\n", true, ws)
		if code != 0 || strings.Count(out, "Type yes: ") != 1 || list(ws) != before {
			t.Fatalf("code %d, %s\nbefore\n%s\nnow\n%s", code, out, before, list(ws))
		}
		if look(false); list(ws) != before {
			t.Fatalf("the next look changed\n%s", list(ws))
		}
	})
}

// The newest value is the first question. After a yes, the older one is no question.
func TestTwoValuesOfOneSettingAreTwoQuestions(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	ws, set, look := watched(t)
	for _, value := range []string{"old", "new"} {
		set("config", "core.hooksPath", value)
		look(false)
	}
	code, out := gitSettings("no\nyes\n", true, ws)
	if code != 0 || strings.Index(out, `"new"`) > strings.Index(out, `"old"`) || setting(ws, "core.hooksPath") != "old" {
		t.Fatalf("code %d, now %q, %s", code, setting(ws, "core.hooksPath"), out)
	}
	set("config", "core.hooksPath", "newest")
	look(false)
	if got := setting(ws, "core.hooksPath"); got != "old" {
		t.Fatalf("now %q", got)
	}
	code, out = gitSettings("yes\nyes\n", true, ws)
	if code != 0 || strings.Count(out, "Type yes: ") != 1 || setting(ws, "core.hooksPath") != "newest" {
		t.Fatalf("code %d, now %q, %s", code, setting(ws, "core.hooksPath"), out)
	}
}

// A command chooses the text. It must not move the cursor or look like another one.
func TestGitSettingsShowEveryLetter(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	ws, set, look := watched(t)
	set("config", "alias.a", "x\x1b[2K\r\nharmless \u202e \u0430")
	set("config", "filter.\u0430\x1b[8m.clean", strings.Repeat("long ", 300)+"end")
	look(true)
	_, out := gitSettings("no\nno\n", true, ws)
	for _, bad := range []string{"\x1b", "\r", "\u202e", "\u0430"} {
		if strings.Contains(out, bad) {
			t.Errorf("%q is in %q", bad, out)
		}
	}
	for _, want := range []string{`"x\x1b[2K\r\nharmless \u202e \u0430"`, `long end"`, `"filter.\u0430\x1b[8m.clean" = `, "filter.\\u0430\\x1b[8m.required", "When you accept, it goes away again.", "git config --unset-all \"filter."} {
		if !strings.Contains(out, want) {
			t.Errorf("%q is not in %s", want, out)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasSuffix(line, ":") {
			t.Errorf("only the question ends like this: %q", line)
		}
	}
}

func TestGitSettingsOfSeveralFolders(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	first, setFirst, lookFirst := watched(t)
	second, setSecond, lookSecond := watched(t)
	setFirst("config", "alias.st", "status")
	setSecond("config", "alias.st", "status -s")
	lookFirst(false)
	lookSecond(false)
	code, out := gitSettings("yes\nyes\n", true, first, second)
	if code != 0 || setting(first, "alias.st") != "status" || setting(second, "alias.st") != "status -s" || strings.Count(out, "\nProject ") != 1 {
		t.Fatalf("code %d, %s", code, out)
	}
	if code, out := gitSettings("", true, first, filepath.Join(first, "missing"), second); code != 1 || strings.Count(out, "Project ") != 2 || !strings.Contains(out, "missing is not a folder") {
		t.Fatalf("one folder is missing: code %d, %s", code, out)
	}

	// Without a name: the project around this folder, and else the one in config.json.
	cfg, err := config.Defaults()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Workspace = second
	if _, err := config.Write(cfg); err != nil {
		t.Fatal(err)
	}
	below := filepath.Join(first, "a/b")
	if err := os.MkdirAll(below, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(first)
	if code, out := gitSettings("", true, "--show", "."); code != 0 || !strings.Contains(out, `alias.st = "status"`) {
		t.Errorf("code %d, %s", code, out)
	}
	for dir, want := range map[string]string{below: "status", t.TempDir(): "status -s"} {
		t.Chdir(dir)
		if code, out := gitSettings("", true, "--show"); code != 0 || !strings.Contains(out, `alias.st = "`+want+`"`) {
			t.Errorf("in %s: code %d, %s", dir, code, out)
		}
	}
	if code, out := gitSettings("", true, t.TempDir()); code != 0 || !strings.Contains(out, "has not run in this project yet") {
		t.Errorf("code %d, %s", code, out)
	}
}

// "gemfingers checkpoints restore" is another program than the server, so it has
// to read the list of accepted settings itself.
func TestTheOwnersRestoreFollowsTheList(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	ws, set, look := watched(t)
	set("config", "core.hooksPath", ".husky")
	look(false)
	if code, out := gitSettings("yes\n", true, ws); code != 0 || setting(ws, "core.hooksPath") != ".husky" {
		t.Fatalf("code %d, %s", code, out)
	}
	shared := filepath.Join(ws, "shared")
	putFile(t, shared, "[alias]\n\tst = status\n")
	set("config", "include.path", "../shared")
	set("config", "alias.x", "!evil")
	if err := checkpoint.Open(ws).Save("one"); err != nil {
		t.Fatal(err)
	}
	look(false)
	if setting(ws, "include.path")+setting(ws, "alias.x") != "" {
		t.Fatal("the settings are there before the restore")
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(program, "checkpoints", "restore", "1", "--workspace", ws, ".git")
	cmd.Env = append(os.Environ(), asProgram+"=1")
	raw, err := cmd.CombinedOutput()
	out := string(raw)
	if err != nil || !strings.Contains(out, "Removed from .git/config: alias.x, include.path.") || !strings.Contains(out, "gemfingers git-settings '") || strings.Contains(out, "evil") {
		t.Errorf("%v: %s", err, out)
	}
	if setting(ws, "include.path")+setting(ws, "alias.x") != "" || setting(ws, "core.hooksPath") != ".husky" {
		t.Errorf("the settings are now %q, %q, %q", setting(ws, "include.path"), setting(ws, "alias.x"), setting(ws, "core.hooksPath"))
	}
	// Nobody has accepted that Git reads this file, so it is a file like all others.
	if now, _ := os.ReadFile(shared); string(now) != "[alias]\n\tst = status\n" {
		t.Errorf("the restore changed a file of the project: %q\n%s", now, out)
	}
}
