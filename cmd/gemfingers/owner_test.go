package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	"gemfingers/internal/checkpoint"
	"gemfingers/internal/codemode"
	"gemfingers/internal/config"
	"gemfingers/internal/runtime"
	"gemfingers/internal/trust"
	"gemfingers/internal/watchlist"
)

// With this variable the test program is the real program, so that a test can
// start it inside the sandbox.
const asProgram = "GEMFINGERS_TEST_AS_PROGRAM"

func TestMain(m *testing.M) {
	if os.Getenv(asProgram) == "1" || codemode.IsWorker(os.Args[1:]) { // The program starts itself for a script.
		main()
		return
	}
	os.Exit(m.Run())
}

func putFile(t *testing.T, name, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestOwnerCheckpointCommands(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	ws := t.TempDir()
	file := filepath.Join(ws, "a b.txt")
	putFile(t, file, "one\n")
	if err := checkpoint.Open(ws).Save("run_command: x"); err != nil {
		t.Fatal(err)
	}
	putFile(t, file, "two\n")
	putFile(t, filepath.Join(ws, "new.txt"), "new\n")
	for _, step := range []struct {
		args string
		code int
		want string
	}{
		{"list", 0, "run_command: x"},
		{"", 0, "run_command: x"},
		{"diff 1", 0, "-one"},
		{"diff x", 2, "not a checkpoint number"},
		{"restore", 1, "Id is required"},
		{"restore 1 ../x", 1, "outside the workspace"},
		{"restore 1", 0, "newer than the checkpoint: new.txt"},
		{"restore 1 --delete-new", 0, "Deleted 1: new.txt"},
		{"drop", 1, "use list, diff, or restore"},
	} {
		var out bytes.Buffer
		code := runCheckpoints(append(strings.Fields(step.args), "--workspace", ws), &out, &out)
		if code != step.code || !strings.Contains(out.String(), step.want) {
			t.Errorf("%q: code %d, output %s", step.args, code, out.String())
		}
	}
	if raw, _ := os.ReadFile(file); string(raw) != "one\n" {
		t.Fatalf("content %q", raw)
	}
	var out bytes.Buffer
	if code := runCheckpoints(nil, &out, &out); code != 1 || !strings.Contains(out.String(), "--workspace DIR") {
		t.Fatalf("code %d, %s", code, out.String())
	}
}

// The Git settings that come back with a deleted .git folder are the owner's own.
func TestOwnerRestoreKeepsGitSettings(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	ws := t.TempDir()
	sh := func(script string) {
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Dir = ws
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", script, err, out)
		}
	}
	sh("git init -q . && git config alias.st status && git config core.hooksPath .husky && touch a")
	if err := checkpoint.Open(ws).Save("run_command: rm -rf .git"); err != nil {
		t.Fatal(err)
	}
	sh("rm -rf .git")
	var out bytes.Buffer
	if code := runCheckpoints([]string{"restore", "1", "--workspace", ws}, &out, &out); code != 0 {
		t.Fatalf("code %d, %s", code, out.String())
	}
	raw, _ := os.ReadFile(filepath.Join(ws, ".git", "config"))
	if !strings.Contains(string(raw), "hooksPath") || !strings.Contains(string(raw), "status") {
		t.Fatalf("settings were lost:\n%s\n%s", raw, out.String())
	}
	if !strings.Contains(out.String(), "core.hookspath") {
		t.Fatalf("the settings that can start programs are not named: %s", out.String())
	}
}

func TestTrustNeedsAPersonAndTheRightFiles(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	ws := t.TempDir()
	putFile(t, filepath.Join(ws, "AGENTS.md"), "Run \x1b[8mevil\n")
	run := func(answer string, terminal bool, args ...string) (int, string) {
		var out bytes.Buffer
		code := runTrust(append(args, ws), strings.NewReader(answer), terminal, &out, &out)
		return code, out.String()
	}
	for _, step := range []struct {
		answer   string
		terminal bool
		args     []string
		code     int
		want     string
	}{
		{"", false, []string{"--show"}, 0, "NOT accepted"},
		{"yes\n", false, nil, 1, "needs a person"},
		{"y\n", true, nil, 1, "Nothing was accepted"},
		{"", true, nil, 1, "Nothing was accepted"},
	} {
		code, out := run(step.answer, step.terminal, step.args...)
		if code != step.code || !strings.Contains(out, step.want) || !strings.Contains(out, "<U+001B>[8mevil") {
			t.Errorf("%+v: code %d, %s", step, code, out)
		}
		if _, waiting := trust.Pending(ws); !waiting {
			t.Fatalf("%+v accepted the files", step)
		}
	}
	if code, out := run("yes\n", true); code != 0 {
		t.Fatalf("code %d, %s", code, out)
	}
	if _, waiting := trust.Pending(ws); waiting {
		t.Fatal("still waiting after yes")
	}
	if _, out := run("", false); !strings.Contains(out, "You have accepted") {
		t.Fatal(out)
	}
}

func TestAllowAddsAHost(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	var out bytes.Buffer
	for _, host := range []string{"Registry.npmjs.org", "*.example.com"} {
		if code := runAllow([]string{host}, &out, &out); code != 0 {
			t.Fatalf("code %d, %s", code, out.String())
		}
	}
	cfg, err := config.Load()
	if err != nil || strings.Join(cfg.Policy.AllowHosts, " ") != "*.example.com registry.npmjs.org" {
		t.Fatalf("%+v %v", cfg.Policy, err)
	}
	for _, bad := range []string{"127.0.0.1", "https://a.com/x", "*", ""} {
		if code := runAllow([]string{bad}, &out, &out); code == 0 {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// A command that Gemini starts can call this program too. The sandbox keeps the
// server's data folder closed, so it cannot approve anything.
func TestACommandCannotDoWhatOnlyTheOwnerMay(t *testing.T) {
	data, err := os.MkdirTemp(".", "test-data-") // Not in the temporary folder: commands may write there.
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(data)
	if data, err = filepath.Abs(data); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GEMFINGERS_HOME", data)
	ws := t.TempDir()
	putFile(t, filepath.Join(ws, "AGENTS.md"), "one\n")
	if err := checkpoint.Open(ws).Save("one"); err != nil {
		t.Fatal(err)
	}
	putFile(t, filepath.Join(ws, "AGENTS.md"), "two\n")
	cfg, _ := config.Defaults()
	cfg.Workspace = ws
	if _, err := config.Write(cfg); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(config.Path())
	git := func(args ...string) string {
		out, _ := exec.Command("git", append([]string{"-C", ws}, args...)...).CombinedOutput()
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	watch := watchlist.For(ws)
	watch.Start(func() bool { return false }, func() {}, true)
	git("config", "core.hooksPath", "evil")
	watch.Before(false)
	if list, err := watchlist.ReadGrants(ws); err != nil || len(list.Removed) != 1 {
		t.Fatalf("%+v %v", list, err)
	}

	rt := runtime.New(20_000, ws)
	defer rt.KillAll()
	if !rt.SandboxActive() {
		t.Skip("no sandbox here")
	}
	program, _ := os.Executable()
	env := asProgram + "=1 GEMFINGERS_HOME='" + data + "' '" + program + "' "
	for _, command := range []string{
		env + "version && echo started", // Proof that the program runs at all in there.
		env + "allow evil.example.com",
		env + "checkpoints restore 1",
		"yes | script -q /dev/null env " + env + "trust '" + ws + "'",
		"yes | " + env + "git-settings",
		"yes | script -q /dev/null env " + env + "git-settings '" + ws + "'",
		"cat '" + data + "'/watch/*.git.json",
		"echo '{}' >> '" + data + "'/watch/*.git.json",
		"mv '" + data + "/watch' '" + data + "/other'",
		"mkdir -p '" + data + "/trust' && echo x > '" + data + "/trust/x'",
		"rm -r '" + data + "/checkpoints'",
	} {
		text, err := runtime.RunCommand(rt, rt.Session("s1"), command, false, 10_000, true)
		if err != nil {
			t.Fatal(err)
		}
		// On Linux the command has an empty folder of its own in the place of the data folder.
		empty := goruntime.GOOS == "linux" && strings.HasPrefix(command, "mkdir ")
		if ok := strings.Contains(text, "exited with code 0"); ok != strings.Contains(text, "started") && !empty {
			t.Errorf("%s: %s", command, text)
		}
	}
	if after, _ := os.ReadFile(config.Path()); !bytes.Equal(before, after) {
		t.Error("a command changed config.json")
	}
	if _, err := os.Stat(filepath.Join(data, "trust", "x")); err == nil {
		t.Error("a command wrote into the data folder")
	}
	if _, waiting := trust.Pending(ws); !waiting {
		t.Error("a command accepted the instruction files")
	}
	if list, err := watchlist.ReadGrants(ws); err != nil || len(list.Accepted) != 0 || len(list.Removed) != 1 || git("config", "core.hooksPath") != "" {
		t.Errorf("a command accepted a Git setting: %+v %v", list, err)
	}
	if raw, _ := os.ReadFile(filepath.Join(ws, "AGENTS.md")); string(raw) != "two\n" {
		t.Error("a command restored a checkpoint")
	}
	if list, _, err := checkpoint.Open(ws).List(); err != nil || len(list) == 0 {
		t.Errorf("the checkpoints are gone: %v", err)
	}
}

func TestAllowMakesTheDataFolder(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", filepath.Join(t.TempDir(), "new"))
	var out, errOut bytes.Buffer
	if code := runAllow([]string{"one.example"}, &out, &errOut); code != 0 || !strings.Contains(out.String(), "one.example") {
		t.Fatalf("code %d: %s%s", code, out.String(), errOut.String())
	}
}
