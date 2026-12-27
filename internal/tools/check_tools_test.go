//go:build darwin

package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/checkpoint"
	"gemfingers/internal/config"
	"gemfingers/internal/runtime"
)

var taskID = regexp.MustCompile(`\w+/task-\d+`)

// checked runs the check to its end, also when it became a background task.
func checked(t *testing.T, rt *runtime.Runtime, all bool) string {
	t.Helper()
	text, err := Check(rt, "s1", CheckIn{All: all})
	for start := time.Now(); err == nil && !strings.HasPrefix(text, "Check result: ") && time.Since(start) < 90*time.Second; {
		id := taskID.FindString(text)
		text, err = Manage(rt, "s1", ManageIn{Action: "status", TaskID: &id})
	}
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func need(t *testing.T, program string) {
	t.Helper()
	if _, err := exec.LookPath(program); err != nil {
		if _, err := os.Stat(filepath.Join("/opt/homebrew/bin", program)); err != nil {
			t.Skip("no " + program)
		}
	}
}

// under returns what a result of this tool shows below its text.
func under(rt *runtime.Runtime, tool string) string {
	content := textResult(context.Background(), rt, "s1", "", tool, "text").Content
	if len(content) == 1 {
		return ""
	}
	return content[1].(*mcp.TextContent).Text
}

// The real compiler in the sandbox of the product, from a pass to a package that
// does not build. One workspace for all, because each new one builds the
// standard library again.
func TestCheckWithRealGo(t *testing.T) {
	need(t, "go")
	rt, ws := protected(t)
	rt.SetWebApproval(true, "/web") // The usual tests need no approval.
	for name, text := range map[string]string{
		"go.mod": "module x\n\ngo 1.25\n", "top.go": "package x\n", "deploy/k8s.yaml": "a: 1\n", "gen/gen.go": "//go:build ignore\n\npackage main\n",
		"top_test.go":       "package x\n\nimport \"testing\"\n\nfunc TestTop(t *testing.T) {}\n",
		"sum/sum.go":        "package sum\n\nfunc Sum(a, b int) int { return a + b }\n",
		"sum/sum_test.go":   "package sum\n\nimport \"testing\"\n\nfunc TestSum(t *testing.T) {\n\tprintln(\"noise\")\n\tif got := Sum(1, 2); got != 3 {\n\t\tt.Fatalf(\"got %d\", got)\n\t}\n}\n",
		"none/none.go":      "package none\n",
		"main/main_test.go": "package main\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) { os.Exit(0) }\n",
	} {
		write(t, filepath.Join(ws, name), text)
	}
	edit := func(name, target, replacement string) {
		t.Helper()
		if _, err := EditFile(rt, "s1", EditFileIn{Path: filepath.Join(ws, name), Target: target, Replacement: replacement}); err != nil {
			t.Fatal(err)
		}
	}
	has(t, checked(t, rt, false), "Check result: no tests found\n", "Nothing changed since the server started")

	edit("sum/sum.go", "{ return a + b }", "{ return b + a }")
	edit("deploy/k8s.yaml", "a: 1", "a: 2")
	start := time.Now()
	text := checked(t, rt, false)
	t.Logf("the first check took %s", time.Since(start))
	has(t, text, "Check result: no failures\n2 tests passed, ", "go test, 2 of 4 packages: those with changes.", "!deploy")
	if len(rt.BuildCache()) == 0 {
		t.Error("no folder for the build cache")
	}
	has(t, checked(t, rt, false), "Check result: no failures\n", "Nothing changed since this result.")

	edit("sum/sum.go", "b + a", "b - a")
	text = checked(t, rt, false)
	has(t, text, "Check result: failures\n1 of 1 test failed.", "1) x/sum TestSum\n", "sum_test.go:8: got 1", "!deploy")
	edit("sum/sum.go", "b - a", "b - ")
	text = checked(t, rt, false)
	has(t, text, "Check result: tests did not start\ngo test, 1 of 4 packages: those with changes ended with code 1 before a test ran.", "sum/sum.go:3:")
	edit("top.go", "package x", "package x // The folder of the module itself.")
	text = checked(t, rt, false)
	has(t, text, "Check result: failures\n", "1 test passed", "sum/sum.go:3:") // One passes beside the broken one.
	edit("sum/sum.go", "b - ", "a + b")
	has(t, checked(t, rt, false), "Check result: no failures\n2 tests passed")

	write(t, filepath.Join(ws, "none/none.go"), "package none // new\n") // The owner's editor.
	has(t, checked(t, rt, false), "Check result: no tests found\n")
	write(t, filepath.Join(ws, "main/main_test.go"), "package main\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) { os.Exit(0) }\n\nfunc TestNever(t *testing.T) { t.Fatal() }\n")
	has(t, checked(t, rt, false), "Check result: no tests found\n") // Exit code 0 and no test: no pass.
	has(t, checked(t, rt, true), "Check result: no failures\n2 tests passed", "all 4 packages")
	has(t, under(rt, "run_command"), "Checks: passed (all tests), 0 changes since")
}

// go keeps an old pass when a file changed that only a child process reads. A
// check must see the change, also when a Makefile calls go.
func TestNoPassComesFromTheCacheOfGo(t *testing.T) {
	need(t, "go")
	rt, ws := protected(t)
	tool := filepath.Join(ws, "tool/run.sh")
	write(t, filepath.Join(ws, "go.mod"), "module x\n\ngo 1.25\n")
	write(t, filepath.Join(ws, "Makefile"), "test:\n\tgo build ./... && go test ./...\n")
	write(t, tool, "echo good\n")
	write(t, filepath.Join(ws, "e/e_test.go"), "package e\n\nimport (\n\t\"os/exec\"\n\t\"testing\"\n)\n\nfunc TestTool(t *testing.T) {\n\tif out, _ := exec.Command(\"sh\", \"../tool/run.sh\").Output(); string(out) != \"good\\n\" {\n\t\tt.Fatalf(\"%s\", out)\n\t}\n}\n")
	for _, command := range []string{"", "make test"} {
		owners(t, command)
		write(t, tool, "echo good\n")
		has(t, checked(t, rt, true), "Check result: no failures\n")
		write(t, tool, "echo broken\n")
		has(t, checked(t, rt, true), "Check result: failures\n", "broken")
	}
}

func TestCheckWithRealNode(t *testing.T) {
	need(t, "node")
	rt, ws := protected(t)
	rt.SetWebApproval(true, "/web")
	put := func(name, text string) { write(t, filepath.Join(ws, name), text) }
	put("package.json", `{"type":"module","scripts":{"test":"node --test"}}`)
	put("sum.js", "export const sum = (a, b) => a - b\n")
	put("sum.test.js", "import test from 'node:test'\nimport assert from 'node:assert'\nimport { sum } from './sum.js'\ntest('adds', () => { console.log('{\"t\":\"end\"}'); assert.equal(sum(1, 2), 3) })\ntest('later', { skip: true }, () => {})\n")
	has(t, checked(t, rt, true), "Check result: failures\n1 of 1 test failed, 1 skipped. node --test, all tests.", "sum.test.js:4 adds", "-1 == 3", "!node:internal")
	put("sum.js", "export const sum = (a, b) => a + b\n")
	has(t, checked(t, rt, false), "Check result: no failures\n1 test passed, 1 skipped, ")
	put("sum.js", "export const sum = (a, b) => a + b +\n")
	has(t, checked(t, rt, false), "Check result: tests did not start\n", "1) sum.test.js\n", "SyntaxError")
	put("sum.test.js", "import './sum.js'\n")
	put("sum.js", "export const sum = 1\n")
	has(t, checked(t, rt, false), "Check result: no tests found\n") // Node says 1 passed for this file.
	put("sum.test.js", "process.exit(0)\n")
	has(t, checked(t, rt, false), "Check result: no tests found\n")

	script := func(script string) {
		put("package.json", `{"scripts":{"build":"true","test":"`+script+`"}}`)
	}
	const head = "const { test, describe, it } = require('node:test'); const wait = ms => new Promise(r => setTimeout(r, ms));\n"
	put("setup.js", "console.log('a line of another package')\n")
	put("sum.test.js", head+"console.log('and one of the code'); test('one', () => {})\n")
	for _, flags := range []string{"-r ./setup.js --test", "--test --test-isolation=none"} {
		script("node " + flags)
		has(t, checked(t, rt, false), "Check result: no failures\n1 test passed, ")
	}
	script("node --test")
	put("sum.test.js", head+"test('big', () => { throw new Error('x'.repeat(300_000) + ' the end') })\n")
	has(t, checked(t, rt, false), "Check result: failures\n1 of 1 test failed.", "the end")
	put("sum.test.js", head+"test('one', () => {}); test('two', async () => { await wait(2000); throw 1 }); setTimeout(() => process.exit(0), 300)\n")
	has(t, checked(t, rt, false), "Check result: not known\n1 test passed, ", "These tests started and never ended. Probably the code ended the process: sum.test.js:2 two.")
	put("sum.test.js", head+"test('first', async () => { await wait(100); console.error('the reason'); process.exit(1) })\n")
	has(t, checked(t, rt, false), "Check result: failures\n", "the reason", "never ended", "sum.test.js:2 first")
	// node does not look for files with the name .spec.js.
	put("sum.test.js", head+"test('one', () => {})\n")
	put("b.spec.js", head+"test('bad', () => { throw 1 })\n")
	has(t, checked(t, rt, false), "Check result: not known\n1 test passed, ", "These changed test files did not run: b.spec.js.")
	if err := os.Remove(filepath.Join(ws, "b.spec.js")); err != nil {
		t.Fatal(err)
	}
	// All of these end, also the ones that do not run.
	put("sum.test.js", head+`describe('group', () => { it('a', () => {}); it('b', { skip: true }, () => {}); it.todo('c'); describe('inner', () => { it('d', async () => { await wait(5) }) }) })
describe('left out', { skip: true }, () => { it('e', () => {}) }); describe('empty', () => {})
test('parent', async t => { await t.test('child', () => {}); await t.test('child', () => {}); t.test('skipped', { skip: 'why' }, () => {}); await Promise.all([1, 2, 3].map(n => t.test('same name', { concurrency: true }, () => wait(n)))) })
`)
	has(t, checked(t, rt, false), "Check result: no failures\n")
	script("node --test --test-name-pattern=a")
	has(t, checked(t, rt, false), "Check result: no failures\n")

	// Through npm, the server reads the text of node.
	script("npm run build && node --test")
	put("sum.test.js", "// nothing here yet\n")
	has(t, checked(t, rt, false), "Check result: no tests found\n")
	put("sum.test.js", head+"test('one', () => {})\n")
	has(t, checked(t, rt, false), "Check result: no failures\n1 test passed, ")
	script("node run.js")
	put("run.js", "console.log('subtracts: FAILED'); process.exit(1)\n")
	has(t, checked(t, rt, false), "Check result: failures\n", "so it is not known whether a test ran", "subtracts: FAILED")
}

func TestCheckWithRealUnittest(t *testing.T) {
	need(t, "python3")
	rt, ws := protected(t)
	put := func(name, text string) { write(t, filepath.Join(ws, name), text) }
	head := "import unittest\nfrom calc import mean\n\nclass T(unittest.TestCase):\n"
	put("calc.py", "def mean(xs):\n    return sum(xs) / (len(xs) + 1)\n")
	put("test_calc.py", head+"    def test_mean(self):\n        self.assertEqual(mean([2, 4]), 3)\n")
	has(t, checked(t, rt, true), "Check result: failures\n1 of 1 test failed. unittest, all tests.", "test_mean", "AssertionError: 2.0 != 3")
	put("calc.py", "def mean(xs):\n    return sum(xs) / len(xs)\n")
	has(t, checked(t, rt, false), "Check result: no failures\n1 test passed, ")
	put("calc.py", "def mean(xs):\n    return sum(xs) / len(xs\n")
	has(t, checked(t, rt, false), "Check result: tests did not start\n", "SyntaxError")
	put("test_calc.py", "import unittest\n")
	has(t, checked(t, rt, false), "Check result: no tests found\n")
	if _, err := os.Stat(filepath.Join(ws, "__pycache__")); err == nil {
		t.Error("the check left compiled files in the project")
	}

	// The printed numbers of these runs are misleading, and the report is not.
	rt.SetWebApproval(true, "/web") // The command needs no approval.
	one := "import os, subprocess, sys, unittest\nclass A(unittest.TestCase):\n    def test_a(self): pass\n"
	for _, c := range []struct{ more, want string }{
		{"    @unittest.expectedFailure\n    def test_b(self): self.fail()\n", "no failures\n1 test passed, 1 skipped, "},
		{"    @unittest.expectedFailure\n    def test_b(self): pass\n", "failures\n1 of 2 tests failed."},
		{"class S(unittest.TestCase):\n    @classmethod\n    def setUpClass(c): raise unittest.SkipTest('no db')\n    def test_b(self): pass\n", "no failures\n1 test passed, 1 skipped, "},
		{"    def test_b(self): subprocess.run([sys.executable, '-c', 'import unittest\\nclass T(unittest.TestCase):\\n def test_x(s): s.fail()\\nunittest.main()'])\n", "no failures\n2 tests passed, "},
		{"    def test_b(self): os.write(1, bytes(range(256)) * 4)\n", "no failures\n2 tests passed, "},
		{"    def test_b(self): os.write(1, bytes(range(256)) * 4); self.fail('x' * 200_000)\n", "failures\n1 of 2 tests failed."},
	} {
		put("test_calc.py", one+c.more)
		has(t, checked(t, rt, false), "Check result: "+c.want)
	}
	rt.SetWebApproval(false, "")

	// Slower than one call may take: the result comes with the task.
	put("calc.py", "def mean(xs):\n    return sum(xs) / len(xs)\n")
	put("test_calc.py", head+"    def test_slow(self):\n        import time; time.sleep(2)\n")
	rt.HoldMs = 1000
	text, err := Check(rt, "s1", CheckIn{})
	id := taskID.FindString(text)
	if err != nil || id == "" || strings.Contains(text, "Check result") {
		t.Fatalf("%q %v", text, err)
	}
	has(t, under(rt, "run_command"), "Checks: running (task "+id+")")
	if _, err := Check(rt, "s1", CheckIn{}); err == nil || !strings.Contains(err.Error(), id) {
		t.Errorf("a second check at the same time: %v", err)
	}
	has(t, checkedTask(t, rt, id), "Check result: no failures\n1 test passed, ")
	has(t, under(rt, "run_command"), "Task "+id+" has ended. Check result: no failures", "Checks: passed (all tests), 0 changes since")
}

func checkedTask(t *testing.T, rt *runtime.Runtime, id string) (text string) {
	t.Helper()
	for range 20 {
		var err error
		if text, err = Manage(rt, "s1", ManageIn{Action: "status", TaskID: &id}); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(text, "Check result: ") {
			return text
		}
	}
	return text
}

// Real reports of runners that are not installed here. A small script takes the
// place of the runner: it notes its arguments and writes the report to file 3.
func TestCheckWithSavedReports(t *testing.T) {
	const (
		pass = `{"testResults":[{"assertionResults":[{"fullName":"g ok","status":"passed","failureMessages":[]}],"message":"","name":"/w/g.test.js","status":"passed"}]}`
		fail = `{"testResults":[{"assertionResults":[{"fullName":"adds","status":"failed","failureMessages":["AssertionError: expected 4 to be 3\n    at /w/node_modules/vitest/x.js:1:1"]}],"message":"","name":"/w/sum.test.ts","status":"failed"}]}`
		none = `{"numTotalTests":0,"testResults":[]}`
	)
	for _, c := range []struct{ name, script, report, tail, want, args string }{
		{"vitest", "vitest", fail, "exit 1", "Check result: failures\n1 of 1 test failed. vitest, tests related to 1 changed file.", "related --run --coverage.enabled=false --reporter=json --outputFile=/dev/fd/3 ./src/a'$(touch pwned).ts"},
		{"vitest passes", "vitest", pass, "", "Check result: no failures\n1 test passed", ""},
		{"nothing related", "jest", none, "", "Check result: no tests found\n", "--json --outputFile=/dev/fd/3 --passWithNoTests --coverage=false --findRelatedTests ./src/a'$(touch pwned).ts"},
		{"half a report and exit code 0", "jest", pass[:80], "exit 0", "Check result: not known\n", ""},
		{"no report and exit code 0", "jest", "", "exec 3>&-; echo '1 passed'", "Check result: not known\n", ""},
		{"more after the report", "vitest", pass, "echo '{}' >&3", "Check result: not known\n", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			rt, ws := protected(t)
			write(t, filepath.Join(ws, "package.json"), `{"scripts":{"test":"`+c.script+`"}}`)
			write(t, filepath.Join(ws, "report"), c.report)
			write(t, filepath.Join(ws, "node_modules/.bin", c.script), "#!/bin/sh\nprintf '%s ' \"$@\" > \"$TMPDIR/args\"\ncat report >&3\n"+c.tail+"\n")
			if err := os.Chmod(filepath.Join(ws, "node_modules/.bin", c.script), 0o755); err != nil {
				t.Fatal(err)
			}
			name := filepath.Join(ws, "src", "a'$(touch pwned).ts")
			write(t, name, "1\n")
			has(t, checked(t, rt, false), "Nothing changed")
			write(t, name, "2\n")
			has(t, checked(t, rt, false), c.want, "!pwned")
			if text, err := Run(rt, "s1", RunIn{CommandLine: "cat $TMPDIR/args; ls", WaitMsBeforeAsync: 5000}); err != nil || !strings.Contains(text, c.args) || strings.Contains(text, "\npwned") {
				t.Errorf("%s %v", text, err)
			}
		})
	}
	t.Run("pytest", func(t *testing.T) {
		rt, ws := protected(t)
		write(t, filepath.Join(ws, "conftest.py"), "")
		write(t, filepath.Join(ws, "a.py"), "")
		write(t, filepath.Join(ws, "report"), `<?xml version="1.0"?><testsuites><testsuite hostname="the-name-of-the-mac"><testcase classname="test_p" name="test_ok"/><testcase classname="test_p" name="test_bad"><failure message="x">E   assert 1 == 2</failure></testcase></testsuite></testsuites>`)
		write(t, filepath.Join(ws, ".venv/bin/python"), "#!/bin/sh\n[ \"$*\" = '-m pytest -q --junitxml=/dev/fd/3' ] || exit 9\ncat report >&3\nexit 1\n")
		if err := os.Chmod(filepath.Join(ws, ".venv/bin/python"), 0o755); err != nil {
			t.Fatal(err)
		}
		has(t, checked(t, rt, true), "Check result: failures\n1 of 2 tests failed. pytest, all tests.\n1) test_p.test_bad\nE   assert 1 == 2", "!the-name")
	})
}

func TestTheOwnersCommandIsReadBeforeEachCheck(t *testing.T) {
	rt, ws := protected(t)
	write(t, filepath.Join(ws, "p.c"), "1")
	has(t, checked(t, rt, true), "Check result: no tests found\n", "check-command")
	set := func(command string) {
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
	set("echo fine")
	has(t, checked(t, rt, true), "Check result: no failures\nThe owner's command ended with code 0.")
	set("echo bad; exit 3")
	write(t, filepath.Join(ws, "p.c"), "2")
	has(t, checked(t, rt, false), "Check result: failures\nThe command ended with code 3.", "\nbad\n")
	rt.SetWebApproval(true, "/web")
	set("git push --force")
	if _, err := Check(rt, "s1", CheckIn{}); err == nil || !strings.Contains(err.Error(), "Approve once") {
		t.Errorf("a dangerous command ran without a question: %v", err)
	}
}

// The first action after a start is a restore: its checkpoint does not come from
// the hook that every other change has.
func TestARestoreAsTheFirstActionIsAChange(t *testing.T) {
	rt, ws := protected(t)
	write(t, filepath.Join(ws, "a.py"), "a = 1\n")
	write(t, filepath.Join(ws, "test_a.py"), "import unittest\n")
	if err := checkpoint.Open(rt.Root()).Save("before the start"); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(ws, "a.py"), "a = 2\n")
	use(t, rt, CheckpointsIn{Action: "restore", ID: 1})
	if got := under(rt, "run_command"); got != "Checks: not run since the last change (1 file)" {
		t.Errorf("%q", got)
	}
}

func TestAFullBuildCacheStopsTheCheck(t *testing.T) {
	rt, ws := protected(t)
	write(t, filepath.Join(ws, "Makefile"), "test:\n\ttouch ran\n")
	write(t, filepath.Join(rt.BuildCache(), "00/x-d"), strings.Repeat("x", 3<<20))
	defer func(old int64) { maxTestCache = old }(maxTestCache)
	maxTestCache = 2 << 20
	text := checked(t, rt, true)
	has(t, text, "Check result: tests did not start\nThe build cache of this workspace has 3 MB, and a check starts only below 2 MB", "go clean -cache", rt.BuildCache())
	if _, err := os.Stat(filepath.Join(ws, "ran")); err == nil {
		t.Error("the tests ran")
	}
	maxTestCache = 4 << 20
	has(t, checked(t, rt, true), "Check result: no tests found\nThe command ended with code 0 but printed no number of tests.")
}

// The line comes where Gemini works, and not where it reads.
func TestWhichResultsHaveTheLine(t *testing.T) {
	rt, ws := protected(t)
	file := filepath.Join(ws, "a.py")
	write(t, file, "a = 1\n")
	write(t, filepath.Join(ws, "test_a.py"), "import unittest\n")
	if got := under(rt, "run_command"); got != "" {
		t.Errorf("nothing changed: %q", got)
	}
	want := "Checks: not run since the last change (1 file)"
	for i, target := range []string{"a = 1", "a = 2", "a = 3"} {
		if _, err := EditFile(rt, "s1", EditFileIn{Path: file, Target: target, Replacement: "a = " + string(rune('2'+i))}); err != nil {
			t.Fatal(err)
		}
		if got := under(rt, "edit_file"); (got == want) != (i == 0) {
			t.Errorf("edit %d: %q", i, got)
		}
	}
	for tool, line := range map[string]string{"run_command": want, "execute": want, "read_file": "", "grep_search": "", "check": "", "manage_task": ""} {
		if got := under(rt, tool); got != line {
			t.Errorf("%s: %q, want %q", tool, got, line)
		}
	}
	if n := len(textResult(context.Background(), rt, "s1", "", "run_command", runtime.LateText).Content); n != 1 { // It would wait for a slow checkpoint.
		t.Errorf("a late answer has %d parts", n)
	}
	// "npm test" by hand is no check. Code Mode has the tool too.
	if _, err := Run(rt, "s1", RunIn{CommandLine: "python3 -m unittest", WaitMsBeforeAsync: 9000}); err != nil {
		t.Fatal(err)
	}
	if got := under(rt, "run_command"); got != want {
		t.Errorf("%q", got)
	}
	text, err := Dispatch(rt, "s1", "check", map[string]any{"All": true})
	if err != nil || !strings.HasPrefix(text, "Check result: no tests found\n") {
		t.Errorf("%q %v", text, err)
	}
	use(t, rt, CheckpointsIn{Action: "restore", ID: 1})
	if got := under(rt, "checkpoints"); got != "" {
		t.Errorf("everything is as it was: %q", got)
	}
}
