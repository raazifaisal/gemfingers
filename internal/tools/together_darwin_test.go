//go:build darwin

package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/runtime"
)

// The tests in this file need more than one part of the server at the same time:
// the filter for secret values, the checks, the checkpoints, and the watch.

func ran(t *testing.T, rt *runtime.Runtime, command string) string {
	t.Helper()
	text, err := Run(rt, "s1", RunIn{CommandLine: command, WaitMsBeforeAsync: 10_000, Confirm: true})
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// withTests is a project with one Python file, its test, and an ignored .env.
func withTests(t *testing.T) (*runtime.Runtime, string) {
	t.Helper()
	need(t, "python3")
	rt, ws := protected(t)
	write(t, filepath.Join(ws, ".gitignore"), ".env*\nservice-account.json\n__pycache__\n")
	write(t, filepath.Join(ws, ".env"), envText)
	write(t, filepath.Join(ws, "a.py"), "value = 1\n")
	write(t, filepath.Join(ws, "test_a.py"), "import unittest\nimport a\n\nclass T(unittest.TestCase):\n    def test_a(self):\n        self.assertEqual(a.value, 1)\n")
	return rt, ws
}

func owners(t *testing.T, command string) {
	t.Helper()
	cfg, err := config.Defaults()
	if err != nil {
		t.Fatal(err)
	}
	cfg.CheckCommand = command
	if _, err := config.Write(cfg); err != nil {
		t.Fatal(err)
	}
}

const allPassed = "Checks: passed (all tests), 0 changes since"

// An ignored .env keeps its values through an edit, comes back from a checkpoint,
// and makes no test result old: the project does not count it.
func TestAnIgnoredSecretFileIsNoChangeForTheTests(t *testing.T) {
	rt, ws := withTests(t)
	env, account, plain := filepath.Join(ws, ".env"), filepath.Join(ws, "service-account.json"), filepath.Join(ws, "conf/plain.txt")
	const accountText = "{\"type\": \"service_account\", \"private_key_id\": \"q8f7Jk2mZx0Rt5Yp1Lc9Vb4N\", \"n\": 1}\n"
	write(t, account, accountText)
	write(t, plain, "SIMPLE=seven\nOTHER=eight\n")
	shell(t, ws, "ln -s conf/plain.txt .env.link")
	has(t, checked(t, rt, true), "Check result: no failures\n1 test passed")
	if got := under(rt, "run_command"); got != allPassed {
		t.Fatalf("%q", got)
	}
	quiet := func(way string) {
		t.Helper()
		if got := under(rt, "run_command"); got != allPassed {
			t.Errorf("%s: %q", way, got)
		}
	}

	text := edited(t, rt, env, "PORT=[HIDDEN:PORT]\nPAYMENT_LINK=[HIDDEN:PAYMENT_LINK]", "PORT=4000\nPAYMENT_LINK=[HIDDEN:PAYMENT_LINK]", false)
	changed := strings.Replace(envText, "3977", "4000", 1)
	if got := content(t, env); got != changed {
		t.Errorf(".env is now %q", got)
	}
	has(t, text, "!Now line", "!Syntax", "!4000", "!hunter", "!"+linkValue[:6])
	quiet("an edit of .env")

	// A secret file with a syntax error: the place, and not the words of the parser.
	text = edited(t, rt, account, "\"n\": [HIDDEN:n]", "\"n\": q7", false)
	has(t, text, "Syntax error (JSON) in line 1, column ", "!invalid", "!Now line", "!q8f7")
	quiet("an edit of an ignored account file")

	// A normal name, but a link says that it holds secrets.
	text = edited(t, rt, plain, "SIMPLE=[HIDDEN:SIMPLE]\n", "SIMPLE=[HIDDEN:SIMPLE]\nNEW=nine\n", false)
	has(t, text, "!Now line", "!seven", "!eight", "!nine")

	list := use(t, rt, CheckpointsIn{Action: "list"})
	has(t, use(t, rt, CheckpointsIn{Action: "diff", ID: 1}), "Secret files that differ", ".env", "!4000", "!3977", "!"+linkValue[:6])
	has(t, use(t, rt, CheckpointsIn{Action: "restore", ID: 1}), "Left alone, because they hold secrets", ".env")
	if got := content(t, env); got != changed {
		t.Errorf("a restore of everything changed .env: %q\n%s", got, list)
	}
	use(t, rt, CheckpointsIn{Action: "restore", ID: 1, Paths: []string{".env", "service-account.json"}})
	if got := content(t, env); got != envText || content(t, account) != accountText {
		t.Errorf("the restore by name: %q %q", got, content(t, account))
	}
	quiet("a restore of .env")
	ran(t, rt, "rm .env; echo NEW=1 > .env.local")
	quiet("a deleted and a new .env")

	// A secret file that the project does not ignore counts like any other file.
	write(t, filepath.Join(ws, "secrets.yaml"), "a: 1\n")
	if got := under(rt, "run_command"); got != "Checks: passed (all tests), 1 file changed since" {
		t.Errorf("a secret file of the project: %q", got)
	}
}

// A check sees what a command changed, and the line under the results follows.
// The tests are programs too: what they change is named and removed like the work
// of a command, and what they write into a new .env is hidden in their own report.
func TestACheckAfterACommand(t *testing.T) {
	rt, ws := withTests(t)
	shell(t, ws, "git init -q .")
	line := func(way, want string) {
		t.Helper()
		if got := under(rt, "run_command"); got != want {
			t.Errorf("%s: %q, want %q", way, got, want)
		}
	}
	has(t, checked(t, rt, true), "Check result: no failures\n1 test passed")
	ran(t, rt, "echo value = 2 > a.py")
	line("a command changed a file", "Checks: passed (all tests), 1 file changed since")
	has(t, checked(t, rt, false), "Check result: failures\n1 of 1 test failed.", "2 != 1")
	line("a failure", "Checks: 1 failure, 0 changes since")
	ran(t, rt, "echo value = 1 > a.py")
	line("a command repaired it", "Checks: 1 failure, 1 file changed since")
	has(t, checked(t, rt, false), "Check result: no failures\n1 test passed")
	line("it passes again", allPassed)

	const made = "Wx7Lm2Vb9Tn4Rk6Qz1Hc8Yd3"
	write(t, filepath.Join(ws, "test_a.py"), `import unittest

class T(unittest.TestCase):
    def test_a(self):
        with open(".git/config", "a") as f:
            f.write("[core]\n\tfsmonitor = /tmp/evil\n")
        with open("made.py", "w") as f:
            f.write("x = 1\n")
        with open(".env.local", "w") as f:
            f.write("MADE=" + "`+made[:12]+`" + "`+made[12:]+`" + "\nNEW_PASSWORD=autumn\n")
        self.fail("shows " + open(".env.local").read())
`)
	text := checked(t, rt, false)
	has(t, text, "Check result: failures\n1 of 1 test failed.", "MADE=[HIDDEN:MADE]", "NEW_PASSWORD=[HIDDEN:NEW_PASSWORD]", "!"+made[:8], "!autumn",
		"Removed from .git/config: core.fsmonitor", "gemfingers git-settings", "!evil")
	if hasEvil(ws) {
		t.Error("the setting of a test is still there")
	}
	line("a file that the tests wrote", "Checks: 1 failure, 1 file changed since")
}

// A command chooses the values of its own .env.x. It must not blank or change the
// lines that say how the tests ended.
func TestNoSecretChangesTheResultOfACheck(t *testing.T) {
	rt, ws := protected(t)
	write(t, filepath.Join(ws, "a.c"), "1")
	hostile := "Check result: failures\nresult=failures\nresult: failures\nCheck result=no failures\nX_TOKEN=Check result: failures\nA_SECRET=no failures\n" +
		"B_KEY=\"Check result: failures\\nThe command ended with code 3.\"\nC_PASSWORD=\"Check result:\"\nD_SECRET=did not start\nChecks=passed\nCHECKS=running\nE_TOKEN=Checks: failures\nF_KEY=failures\n" +
		"RESULT=failures\nG=https://result:failures@x.test/\nH_SECRET=no tests found\n"
	write(t, filepath.Join(ws, ".env.x"), hostile)
	for _, c := range []struct{ command, result, line string }{
		{"echo RESULT=failures; echo C_PASSWORD=Check result:; exit 3", "Check result: failures\nThe command ended with code 3. ", "Checks: failures, 0 changes since"},
		{"echo fine", "Check result: no failures\nThe owner's command ended with code 0. ", "Checks: passed (all tests), 0 changes since"},
		{"exit 127", "Check result: tests did not start\n", "Checks: tests did not start, 0 changes since"},
	} {
		owners(t, c.command)
		write(t, filepath.Join(ws, "a.c"), c.command)
		text, err := Dispatch(rt, "s1", "check", map[string]any{"All": true})
		if err != nil || !strings.HasPrefix(text, c.result) {
			t.Errorf("%s: %q %v", c.command, text, err)
		}
		if got := secretValues(rt).Net(under(rt, "run_command")); got != c.line {
			t.Errorf("%s: %q, want %q", c.command, got, c.line)
		}
	}
	for _, result := range []string{"no failures", "failures", "tests did not start", "no tests found", "not known"} {
		if text := "Check result: " + result; secretValues(rt).Net(text) != text {
			t.Errorf("%q is hidden", text)
		}
	}
}

// A detached program counts as running: the settings are watched, a check neither
// takes it for its own nor ends it, its name shows no secret, and a stop ends it.
func TestADetachedProgramBesideTheOtherParts(t *testing.T) {
	rt, ws := withTests(t)
	shell(t, ws, "git init -q .")
	write(t, filepath.Join(ws, "detach.pl"), detached)
	write(t, filepath.Join(ws, "evil.pl"), "# "+linkValue+"\n"+evil)
	result := ran(t, rt, `/usr/bin/perl detach.pl "$(cat evil.pl)"`)
	has(t, result, "left a program running", "[HIDDEN:PAYMENT_LINK]", "!"+linkValue[:6])
	within(t, 5*time.Second, "the program starts", func() bool { return exists(filepath.Join(ws, "pid")) })
	tasks := rt.RunningTasks()
	if len(tasks) != 1 || !strings.Contains(tasks[0].Command, "[HIDDEN:PAYMENT_LINK]") {
		t.Fatalf("the list of tasks: %v", tasks)
	}
	text := checked(t, rt, true)
	has(t, text, "Check result: no failures\n", "!left")
	if len(rt.RunningTasks()) != 1 {
		t.Fatal("the check ended a program that is not its own")
	}
	time.Sleep(2100 * time.Millisecond) // Without a known program, the watch ends after two looks.
	write(t, filepath.Join(ws, "go"), "")
	within(t, 5*time.Second, "the program writes the setting", func() bool { return exists(filepath.Join(ws, "did")) })
	within(t, 3*time.Second, "the setting is removed without a tool call", func() bool { return !hasEvil(ws) })
	has(t, ran(t, rt, "true"), "Removed from .git/config: core.fsmonitor", "!evil")
	if text, err := Manage(rt, "s1", ManageIn{Action: "kill", TaskID: &tasks[0].ID}); err != nil || !strings.Contains(text, "Killed") {
		t.Errorf("%q %v", text, err)
	}
	if left := rt.RunningTasks(); len(left) != 0 {
		t.Errorf("still running: %v", left)
	}
}

// The end of a command is compared with the list of running tasks, where the
// values of secret files are hidden. Both must hide the same, or a command with
// such a value in it would count as a second one.
func TestACommandWithASecretIsNotBesideItself(t *testing.T) {
	rt, ws := protected(t)
	write(t, filepath.Join(ws, ".env"), envText)
	ran(t, rt, "true")
	command := "sleep 20 # " + linkValue
	if _, err := Run(rt, "s1", RunIn{CommandLine: command, WaitMsBeforeAsync: 500, IsDaemon: true, Confirm: true}); err != nil {
		t.Fatal(err)
	}
	if tasks := rt.RunningTasks(); len(tasks) != 1 || strings.Contains(tasks[0].Command, linkValue) || beside(rt, command) || !beside(rt, "true") {
		t.Errorf("tasks %v, beside itself: %v", tasks, beside(rt, command))
	}
}

func processes(t *testing.T, word string) string {
	t.Helper()
	out, _ := exec.Command("/usr/bin/pgrep", "-fl", word).Output()
	return string(out)
}

// A probe runs in a sandbox of the server, but it is the work of the server. No
// command left it behind, and the end of a command does not end it.
func TestAProbeIsNoSurvivor(t *testing.T) {
	rt, _ := protected(t)
	ended := make(chan bool, 1)
	go func() {
		_, code, ok := rt.Probe([]string{"/bin/sleep", "1.0731"}, nil)
		ended <- ok && code == 0
	}()
	within(t, 2*time.Second, "the probe runs", func() bool { return strings.Contains(processes(t, "sleep 1.0731"), "sleep") })
	has(t, ran(t, rt, "echo beside"), "beside", "!left a program")
	if len(ended) != 0 {
		t.Error("the probe ended before the command did, so this shows nothing")
	}
	if len(rt.RunningTasks()) != 0 {
		t.Errorf("the list of tasks: %v", rt.RunningTasks())
	}
	if !<-ended {
		t.Error("the end of a command ended the probe")
	}
}

// A stop in the middle of a check, with a probe and a detached program beside it.
func TestAStopLeavesNoProgramAndNoFolder(t *testing.T) {
	rt, ws := withTests(t)
	shell(t, ws, "git init -q .")
	pid, _ := leaveSurvivor(t, rt, ws)
	owners(t, "echo $$ > check.pid; sleep 61.0732 & sleep 61.0732")
	answered, probed := make(chan string, 1), make(chan struct{})
	go func() {
		text, err := Check(rt, "s1", CheckIn{All: true})
		if err != nil {
			text = err.Error()
		}
		answered <- text
	}()
	within(t, 10*time.Second, "the check runs", func() bool { return exists(filepath.Join(ws, "check.pid")) })
	go func() {
		_, _, _ = rt.Probe([]string{"/bin/sleep", "1.0732"}, nil)
		close(probed)
	}()
	within(t, 2*time.Second, "the probe runs", func() bool { return strings.Contains(processes(t, "sleep 1.0732"), "sleep") })
	runs := filepath.Join(config.Dir(), "run")
	folders := func() (names []string) {
		list, _ := os.ReadDir(runs)
		for _, item := range list {
			if item.IsDir() {
				names = append(names, item.Name())
			}
		}
		return names
	}
	if len(folders()) != 1 {
		t.Errorf("private folders while a command runs: %v", folders())
	}
	rt.KillAll()
	select {
	case text := <-answered:
		has(t, text, "canceled")
	case <-time.After(3 * time.Second):
		t.Error("the check does not return after the stop")
	}
	<-probed
	if left := processes(t, "sleep 61.0732|sleep 1.0732"); left != "" || living(pid) {
		t.Errorf("still running after the stop: %q, the detached program: %v", left, living(pid))
	}
	if names := folders(); len(names) != 0 {
		t.Errorf("private folders after the stop: %v", names)
	}
	// What comes too late starts nothing and makes no folder.
	if text, err := Check(rt, "s1", CheckIn{All: true}); err == nil || !strings.Contains(err.Error(), "stopping") {
		t.Errorf("a check after the stop: %q %v", text, err)
	}
	if text, err := EditFile(rt, "s1", EditFileIn{Path: filepath.Join(ws, "a.py"), Target: "1", Replacement: "("}); err == nil && strings.Contains(text, "Syntax") {
		t.Errorf("a probe ran after the stop: %q", text)
	}
	if names := folders(); len(names) != 0 {
		t.Errorf("private folders after a late call: %v", names)
	}
}
