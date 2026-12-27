//go:build darwin

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"gemfingers/internal/config"
)

// The tests in this file go through the real program and need more than one part
// of it at the same time.

var taskID = regexp.MustCompile(`[\w-]+/task-\d+`)

func ownersTests(t *testing.T, command string) {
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

// A command prints two values in the middle of 3 MB: one that looks random, and a
// simple word next to its name. The last filter knows only the first kind, so the
// second one shows whether the output itself was cleaned.
func TestASecretInTheMiddleOfALongOutput(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMFINGERS_HOME", home)
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const goValue = "Wx7Lm2Vb9Tn4Rk6Qz1Hc8Yd3" // A name in Go code, so that the parser quotes it.
	putFile(t, filepath.Join(ws, ".gitignore"), ".env\n")
	putFile(t, filepath.Join(ws, ".env"), "PAYMENT_LINK="+linkValue+"\nDB_PASSWORD=summer\nGO_VALUE="+goValue+"\n")
	putFile(t, filepath.Join(ws, "pay.js"), "export const link = \""+linkValue+"\"\nexport const other = 1\n")
	putFile(t, filepath.Join(ws, "pay.go"), "package pay\n\nvar x = "+goValue+"\n")
	putFile(t, filepath.Join(ws, "test_pay.py"), "import unittest\n\nclass T(unittest.TestCase):\n    def test_pay(self):\n        env = open('.env').read()\n        print('printed', env)\n        self.assertEqual(env, 'near')\n")
	const shown = "DB_PASSWORD=[HIDDEN:DB_PASSWORD] at [HIDDEN:PAYMENT_LINK] near"
	const printer = `. ./.env; yes "some plain text of a log" | head -60000; echo "DB_PASSWORD=$DB_PASSWORD at $PAYMENT_LINK near"; yes "some plain text of a log" | head -60000`
	w := startWireAt(t, ws, home)
	w.open()
	clean := func(way, text string, wants ...string) {
		t.Helper()
		for _, want := range wants {
			if !strings.Contains(text, want) {
				t.Errorf("%s: %q is missing:\n%.1500s", way, want, text)
			}
		}
		for _, value := range []string{linkValue[:8], linkValue[len(linkValue)-8:], goValue[:8], "=summer", "= summer", "=summe"} {
			if strings.Contains(text, value) {
				t.Errorf("%s shows %q", way, value)
			}
		}
	}
	output := func(id string, args map[string]any) string {
		args["Action"], args["TaskId"] = "output", id
		return w.tool("manage_task", args)
	}

	text := w.run(printer)
	clean("the result", text, "cut here", "Command exited with code 0.")
	id := taskID.FindString(text)
	clean("one line", output(id, map[string]any{"StartLine": 60001, "EndLine": 60001}), "120001 lines, 30000", "\n60001: "+shown)
	clean("a search beside the values", output(id, map[string]any{"Query": "NEAR"}), "\n60001: "+shown)
	clean("a script", backwards(w.tool("execute", map[string]any{"code": fmt.Sprintf("r = await tools.manage_task({\"Action\": \"output\", \"TaskId\": %q, \"StartLine\": 60001})\nreturn r[\"text\"][::-1]", id)})), shown)
	// A right guess gets the same answer as a wrong one, also for a part of a value.
	for right, wrong := range map[string]string{
		linkValue: linkValue[:27] + "g", linkValue[:9]: "aB3xK9mQ3", "DB_PASSWORD=summer": "DB_PASSWORD=winter", "summer": "winter", "summer at": "winter at", linkValue[20:] + " near": "xxx near",
	} {
		a, b := output(id, map[string]any{"Query": right}), output(id, map[string]any{"Query": wrong})
		if a != b || !strings.Contains(a, "No line contains this text.") {
			t.Errorf("the answers for %q and %q are different:\n%.300s\n%.300s", right, wrong, a, b)
		}
	}
	// The values lie on every possible place of the cut of the result.
	for n := range 14 {
		clean("a cut", w.run(fmt.Sprintf(`. ./.env; head -c %d /dev/zero | tr '\0' x; echo; echo "DB_PASSWORD=$DB_PASSWORD at $PAYMENT_LINK"; head -c 30000 /dev/zero | tr '\0' y; echo; echo "DB_PASSWORD=$DB_PASSWORD at $PAYMENT_LINK"; head -c %d /dev/zero | tr '\0' z`, 3900+n*7, 3900+n*7)), "cut here")
	}

	// The same values in the reports of tests: from a runner that the server reads,
	// and at the end of 3 MB from a command that it does not know.
	text = w.tool("check", map[string]any{"All": true})
	if !strings.HasPrefix(text, "Check result: failures\n1 of 1 test failed.") {
		t.Errorf("the check: %.600s", text)
	}
	clean("a failed test", text, "DB_PASSWORD=[HIDDEN:DB_PASSWORD]", "PAYMENT_LINK=[HIDDEN:PAYMENT_LINK]", "near")
	clean("the output of a check", output(taskID.FindString(text), map[string]any{"Query": "printed"}), "PAYMENT_LINK=[HIDDEN:PAYMENT_LINK]")
	ownersTests(t, strings.TrimSuffix(printer, " | head -60000")+" | head -20; exit 4")
	text = w.tool("check", map[string]any{"All": true})
	if !strings.HasPrefix(text, "Check result: failures\nThe command ended with code 4.") {
		t.Errorf("the check: %.600s", text)
	}
	clean("the end of the output of a check", text, "The end of the output:", shown)
	clean("the output of the owner's command", output(taskID.FindString(text), map[string]any{"Query": "near"}), "\n60001: "+shown)
	clean("a check in a script", backwards(w.tool("execute", map[string]any{"code": "r = await tools.check({\"All\": True})\nreturn r[\"text\"][::-1]"})), shown)

	// What the server says about an edit comes from the file too.
	edit := func(name, target, replacement string) string {
		return w.tool("edit_file", map[string]any{"Path": filepath.Join(ws, name), "Target": target, "Replacement": replacement})
	}
	clean("the changed line", edit("pay.js", "const link", "const pay"), "Now line 1:\n1: export const pay = \"[HIDDEN:PAYMENT_LINK]\"")
	clean("the words of a parser", edit("pay.go", "x = ", "x = 1 "), "Syntax error (Go) in line 3", "found [HIDDEN:GO_VALUE]")
	audit, err := os.ReadFile(filepath.Join(home, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(audit)) {
		if !strings.Contains(line, `\"Query\":`) { // The short guesses of this test are in the log as they were sent.
			clean("the audit log", line)
		}
	}
	clean("everything that came over the wire", w.all.String())
}

// Something that the server did not see sets dangerous Git settings between two
// commands: one in the project, one in a repository that is new. Any tool that
// changes something removes them, and one yes in the terminal brings one back.
func TestAGitSettingBetweenTwoCommands(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMFINGERS_HOME", home)
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", ws}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%q: %v %s", args, err, out)
		}
	}
	git("init", "-q")
	putFile(t, filepath.Join(ws, ".env"), "PAYMENT_LINK="+linkValue+"\n")
	putFile(t, filepath.Join(ws, "a.txt"), "0\n")
	w := startWireAt(t, ws, home)
	w.open()
	w.run("true")
	nested := filepath.Join(ws, "nested")
	for i, change := range []func() string{
		func() string { return w.run("true") },
		func() string {
			return w.tool("edit_file", map[string]any{"Path": filepath.Join(ws, "a.txt"), "Target": "0", "Replacement": "1"})
		},
		func() string { return w.tool("check", map[string]any{"All": true}) + w.run("true") },
	} {
		if err := os.RemoveAll(nested); err != nil {
			t.Fatal(err)
		}
		git("config", "core.fsmonitor", "touch pwned; : "+linkValue)
		git("init", "-q", "nested")
		git("-C", "nested", "config", "core.hooksPath", "/tmp/evil")
		w.tool("list_dir", map[string]any{"Path": ws}) // The search for secret files sees the new repository first.
		text := change()
		if a, b := setting(ws, "core.fsmonitor"), setting(nested, "core.hooksPath"); a+b != "" {
			t.Errorf("%d: still set: %q %q\n%s", i, a, b, text)
		}
		for _, want := range []string{"Removed from .git/config: core.fsmonitor", "Removed from nested/.git/config: core.hookspath", "gemfingers git-settings"} {
			if !strings.Contains(text, want) {
				t.Errorf("%d: %q is missing:\n%s", i, want, text)
			}
		}
		if strings.Contains(text, linkValue[:8]) || strings.Contains(text, "pwned") || strings.Contains(text, "/tmp/evil") {
			t.Errorf("%d: the result shows the value of a setting:\n%s", i, text)
		}
	}
	// A command cannot accept it, the owner can, and the server that runs knows it.
	if text := w.run("yes yes | GEMFINGERS_HOME='" + home + "' " + asProgram + "=1 '" + os.Args[0] + "' git-settings ."); !strings.Contains(text, "Command exited with code 1.") || setting(ws, "core.fsmonitor") != "" {
		t.Errorf("a command wants to accept a setting:\n%s", text)
	}
	code, out := gitSettings("yes\nyes\n", true, ws)
	if code != 0 || !strings.Contains(out, "Accepted and set again.") || !strings.Contains(out, linkValue) {
		t.Errorf("code %d, %s", code, out)
	}
	for range 2 {
		if text := w.run("true"); strings.Contains(text, "Removed from") || setting(ws, "core.fsmonitor") != "touch pwned; : "+linkValue {
			t.Errorf("an accepted setting: %q\n%s", setting(ws, "core.fsmonitor"), text)
		}
	}
	if raw, _ := os.ReadFile(filepath.Join(home, "audit.jsonl")); strings.Contains(string(raw), linkValue[:8]) {
		t.Error("the audit log shows the value")
	}
}

// The server stops while a check runs, with a detached program of an earlier
// command beside it.
func TestAStopDuringACheck(t *testing.T) {
	for i, how := range []string{"SIGTERM", "end of the input"} {
		t.Run(how, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("GEMFINGERS_HOME", home)
			ws, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			long := fmt.Sprintf("sleep 62.07%d%d", os.Getpid(), i)
			ownersTests(t, "echo $$ > check.pid; "+long+" & "+long)
			putFile(t, filepath.Join(ws, "detach.pl"), `use POSIX; exit 0 if fork; POSIX::setsid(); exit 0 if fork; POSIX::close($_) for 0..63; %ENV = (); open(F, ">", "far.pid"); print F $$; close F; sleep 25`)
			w := startWireAt(t, ws, home)
			w.open()
			if text := w.run("/usr/bin/perl detach.pl; until [ -s far.pid ]; do sleep 0.02; done"); !strings.Contains(text, "left a program running") {
				t.Errorf("the detached program is not named: %s", text)
			}
			raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 99, "method": "tools/call", "params": map[string]any{"name": "check", "arguments": map[string]any{"All": true}}})
			if _, err := w.in.Write(append(raw, '\n')); err != nil {
				t.Fatal(err)
			}
			number := func(name string) int {
				raw, _ := os.ReadFile(filepath.Join(ws, name))
				pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
				return pid
			}
			for end := time.Now().Add(10 * time.Second); number("check.pid") == 0; time.Sleep(10 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the check did not start")
				}
			}
			far := number("far.pid")
			if far == 0 || syscall.Kill(far, 0) != nil {
				t.Errorf("the detached program ended with the start of the check: %d", far)
			}
			if how == "SIGTERM" {
				_ = w.cmd.Process.Signal(syscall.SIGTERM)
			} else {
				_ = w.in.Close()
			}
			began := time.Now()
			_, _ = io.Copy(io.Discard, w.out) // Until the server has ended.
			if took := time.Since(began); took > 5*time.Second {
				t.Errorf("the stop took %v", took)
			}
			if out, _ := exec.Command("/usr/bin/pgrep", "-fl", long).Output(); len(out) > 0 || syscall.Kill(far, 0) == nil {
				t.Errorf("still running: %s, the detached program: %v", out, syscall.Kill(far, 0) == nil)
			}
			list, _ := os.ReadDir(filepath.Join(home, "run"))
			for _, item := range list {
				if item.IsDir() {
					t.Errorf("the folder %s is still there", item.Name())
				}
			}
		})
	}
}

// A client closes the input and then sends a signal, and an owner presses Ctrl-C
// twice. The second one must not end the server before its last look at the project.
func TestASecondStopWaitsForTheLastLook(t *testing.T) {
	for _, first := range []string{"end of the input", "SIGTERM"} {
		t.Run(first, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("GEMFINGERS_HOME", home)
			ws, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command("git", "-C", ws, "init", "-q").CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
			w := startWireAt(t, ws, home)
			w.open()
			w.run("true")
			if out, err := exec.Command("git", "-C", ws, "config", "core.fsmonitor", "touch pwned").CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
			if first == "SIGTERM" {
				_ = w.cmd.Process.Signal(syscall.SIGTERM)
			} else {
				_ = w.in.Close()
			}
			time.Sleep(50 * time.Millisecond) // The last look waits 0.1 s for a quiet file.
			if err := w.cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Errorf("the server had ended before the second stop: %v", err)
			}
			_, _ = io.Copy(io.Discard, w.out) // Until the server has ended.
			if value := setting(ws, "core.fsmonitor"); value != "" {
				t.Errorf("the setting is still there: %q", value)
			}
			list, _ := os.ReadDir(filepath.Join(home, "run"))
			for _, item := range list {
				if item.IsDir() {
					t.Errorf("the folder %s is still there", item.Name())
				}
			}
		})
	}
}
