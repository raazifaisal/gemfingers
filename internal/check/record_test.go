package check

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"gemfingers/internal/checkpoint"
)

const goFail = `{"Action":"fail","Package":"x/a","Test":"TestA"}` + "\n" + `{"Action":"fail","Package":"x/a"}` + "\n"

// pyThree is the report of three tests that passed.
const pyThree = `{"ok": 3, "skipped": 0, "failed": []}`

// begin starts the next check, as the tool does.
func (l *lab) begin(all bool) *Run {
	l.t.Helper()
	x, text := l.next(all)
	if x == nil {
		l.t.Fatalf("nothing to run: %s", text)
	}
	l.save()
	if err := x.Begin("x/task-7"); err != nil {
		l.t.Fatal(err)
	}
	return x
}

func (x *Run) finish(report string, code int) string {
	_, _ = x.Write([]byte(report))
	return x.Finish(End{TaskID: "x/task-7", Code: code}, nil)
}

// passes runs the next check with a pass and returns the command.
func (l *lab) passes(all bool) string {
	l.t.Helper()
	x := l.begin(all)
	report := goPass
	if x.reader == "unittest" {
		report = pyThree
	}
	text := x.finish(report, 0)
	if !strings.HasPrefix(text, "Check result: no failures\n") {
		l.t.Fatal(text)
	}
	return x.Command
}

func (l *lab) fails(all bool) string {
	l.t.Helper()
	x := l.begin(all)
	report := goFail
	if x.reader == "unittest" {
		report = `{"ok": 2, "skipped": 0, "failed": [["test_a.A.test_a", "AssertionError"]]}`
	}
	text := x.finish(report, 1)
	if !strings.HasPrefix(text, "Check result: failures\n") {
		l.t.Fatal(text)
	}
	return x.Command
}

func (l *lab) line(want string) {
	l.t.Helper()
	if got := l.r.Line(l.t.Context(), "s1", false, l.owner); got != want {
		l.t.Errorf("%q, want %q", got, want)
	}
}

func (l *lab) owner() string { return l.setup.Owner }

func goLab(t *testing.T) *lab {
	return newLab(t, map[string]string{"go.mod": goModule, "a/a.go": "1", "b/b.go": "1", "c/c.go": "1", "a/a_test.go": "1", "b/b_test.go": "1", "c/c_test.go": "1", "README.md": "1"})
}

func TestTheLineFollowsTheFiles(t *testing.T) {
	l := goLab(t)
	l.line("")
	l.put("a/a.go", "2")
	l.line("Checks: not run since the last change (1 file)")
	l.put("a/a.go", "1") // Nothing is different now.
	l.line("")
	l.put("README.md", "2")
	l.line("")
	l.put("a/a.go", "2")
	l.put("b/b.go", "2")
	l.line("Checks: not run since the last change (2 files)")
	x := l.begin(false)
	l.line("Checks: running (task x/task-7)")
	x.finish(goPass, 0)
	l.line("Checks: passed (tests of the changed files), 0 changes since")
	l.put("a/a.go", "3") // Also when the owner writes it.
	l.line("Checks: passed (tests of the changed files), 1 file changed since")
	l.put("a/a.go", "1") // As it was at the start, but the tests that passed saw "2".
	l.line("Checks: passed (tests of the changed files), 1 file changed since")
	l.fails(false)
	l.line("Checks: 1 failure, 0 changes since")
	l.put("c/c.go", "2")
	l.line("Checks: 1 failure, 1 file changed since")
	x = l.begin(false)
	x.finish("", 2)
	l.line("Checks: tests did not start, 0 changes since")
	l.passes(true)
	l.line("Checks: passed (all tests), 0 changes since")
}

func TestAFailedCheckForgetsNothing(t *testing.T) {
	l := goLab(t)
	l.put("a/a.go", "2")
	l.fails(false)
	l.put("b/b.go", "2")
	if got := l.passes(false); got != "go test -json -count=1 './a' './b' 1>&3" {
		t.Errorf("the failed package is not tested again: %s", got)
	}
	// The failure can be older than the change, so the old content proves nothing.
	l.put("a/a.go", "3")
	l.fails(false)
	l.put("a/a.go", "2")
	if got := l.passes(false); got != "go test -json -count=1 './a' 1>&3" {
		t.Errorf("%s", got)
	}
	// All tests failed. A pass of the changed files would hide that.
	l.fails(true)
	l.put("b/b.go", "3")
	if got := l.passes(false); got != "go test -json -count=1 ./... 1>&3" {
		t.Errorf("%s", got)
	}
}

func TestAFileThatChangesDuringTheCheckIsNotTested(t *testing.T) {
	l := goLab(t)
	l.put("a/a.go", "2")
	x := l.begin(false)
	l.put("a/a.go", "3")
	l.put("b/snapshot.json", "written by a test")
	if text := x.finish(goPass, 0); !strings.HasPrefix(text, "Check result: not known\n") {
		t.Error(text)
	}
	l.line("Checks: result not known, 2 files changed since")
	if got := l.passes(false); got != "go test -json -count=1 './a' './b' 1>&3" {
		t.Errorf("%s", got)
	}
	l.line("Checks: passed (tests of the changed files), 0 changes since")
}

// Bad code, good while the tests read it, and bad again: "git stash" and "git stash
// pop" of the owner. The content is the same as at the start.
func TestContentThatWasPutBackDuringTheCheck(t *testing.T) {
	l := goLab(t)
	for _, bad := range []string{"bad", "worse"} {
		l.put("a/a.go", bad)
		x := l.begin(false)
		l.put("a/a.go", "good")
		l.put("a/a.go", bad)
		if text := x.finish(goPass, 0); !strings.HasPrefix(text, "Check result: not known\n1 test passed, ") || !strings.Contains(text, "written while the tests ran, so nobody knows what the tests read: a/a.go. Call check again.") {
			t.Fatal(text)
		}
		l.line("Checks: result not known, 0 changes since")
		l.passes(false) // A run in which nobody wrote the file.
	}
	// The old content comes back only after the end.
	x := l.begin(true)
	l.put("a/a.go", "good")
	x.finish(goPass, 0)
	l.put("a/a.go", "worse")
	if x, text := l.next(false); x == nil || !x.all {
		t.Fatal(text)
	}
	l.passes(false)
	l.line("Checks: passed (all tests), 0 changes since")
}

// Some tests write files of the project, each time. Then the second run counts.
func TestFilesThatTheTestsWrite(t *testing.T) {
	l := newLab(t, map[string]string{"a/go.mod": goModule, "a/a.go": "1", "a/a_test.go": "1", "b/go.mod": goModule, "b/b_test.go": "1", "a/gen.go": "1", "a/out.json": "0"})
	n := 0
	run := func(want Result) {
		t.Helper()
		x := l.begin(true)
		if x.dir == "a" {
			n++
			l.put("a/gen.go", "1")
			l.put("a/out.json", fmt.Sprint(n))
			l.put("a/new.json", "1")
		}
		if text := x.finish(goPass, 0); !strings.HasPrefix(text, "Check result: "+string(want)+"\n") {
			t.Fatal(text)
		}
	}
	run(Unknown)    // a
	run(NoFailures) // a again
	run(NoFailures) // b
	if x, text := l.next(true); x != nil {
		t.Fatalf("All never ends: %s", text)
	}
	l.put("a/out.json", "by Gemini") // Not what the tests left there.
	if x, text := l.next(true); x == nil {
		t.Fatalf("an edit of such a file keeps the old pass: %s", text)
	}
	x := l.begin(false) // out.json is different from what the tests saw.
	l.put("a/gen.go", "1")
	l.put("a/a.go", "2") // Not by the tests.
	if text := x.finish(goPass, 0); !strings.HasPrefix(text, "Check result: not known\n") || !strings.Contains(text, "what the tests read: a/a.go. Call") {
		t.Fatal(text)
	}
	x = l.begin(false)
	l.put("a/a.go", "3") // Program code with new content is never taken for the work of the tests.
	if text := x.finish(goPass, 0); !strings.HasPrefix(text, "Check result: not known\n") {
		t.Fatal(text)
	}
}

// What the tests of one project write is new for the tests of another one.
func TestDataFromTheTestsOfAnotherProject(t *testing.T) {
	l := newLab(t, map[string]string{"a/go.mod": goModule, "a/a_test.go": "1", "b/go.mod": goModule, "b/b_test.go": "1", "a/out.json": "0"})
	n := 0
	run := func(dir, report string, code int) {
		t.Helper()
		x := l.begin(true)
		if x.dir != dir {
			t.Fatalf("%s instead of %s", x.dir, dir)
		}
		if dir == "a" {
			n++
			l.put("a/out.json", fmt.Sprint(n))
		}
		x.finish(report, code)
	}
	run("a", goFail, 1)
	run("a", goFail, 1)
	run("b", goPass, 0)
	run("a", goPass, 0)
	run("b", goPass, 0) // Its last pass saw what the failed run had written.
	if x, _ := l.next(true); x != nil {
		t.Fatalf("All never ends: %s", x.Label)
	}
}

// A changed test file that is not in the report of jest or vitest did not run.
func TestAChangedTestFileThatTheRunnerDoesNotFind(t *testing.T) {
	l := newLab(t, map[string]string{"package.json": `{"scripts":{"test":"jest"}}`, "a.test.js": "1", "b.spec.js": "1"})
	l.next(false)
	l.put("a.test.js", "2")
	report := fmt.Sprintf(`{"testResults":[{"name":%q,"status":"passed","assertionResults":[{"fullName":"ok","status":"passed"}]}]}`, filepath.Join(l.ws, "a.test.js"))
	if text := l.begin(false).finish(report, 0); !strings.HasPrefix(text, "Check result: no failures\n") {
		t.Fatal(text)
	}
	l.put("b.spec.js", "2")
	if text := l.begin(false).finish(report, 0); !strings.HasPrefix(text, "Check result: not known\n") || !strings.Contains(text, "These changed test files did not run: b.spec.js.") {
		t.Fatal(text)
	}
}

func TestATouchedFileBeforeTheCheckIsNoChange(t *testing.T) {
	l := goLab(t)
	l.put("a/a.go", "2")
	l.put("b/b.go", "1") // The same content with a new time.
	l.passes(false)
	l.put("b/b.go", "1")
	if x, _ := l.next(false); x != nil {
		t.Fatal(x.Command)
	}
}

func TestANewCommandOfTheOwnerForgetsTheOldResults(t *testing.T) {
	l := newLab(t, map[string]string{"go.mod": goModule, "a/a.go": "1", "a/a_test.go": "1"})
	own := func(command string, all bool) {
		t.Helper()
		x := l.begin(all)
		if x.Command != command {
			t.Fatalf("%q instead of %q", x.Command, command)
		}
		if text := x.Finish(End{Output: []byte("fine")}, nil); !strings.HasPrefix(text, "Check result: no failures\n") {
			t.Fatal(text)
		}
		l.line("Checks: passed (all tests), 0 changes since")
	}
	l.put("a/a.go", "2")
	l.passes(false)
	l.setup.Owner = "make test"
	l.line("Checks: not run since the last change (1 file)")
	own("make test", false)
	l.setup.Owner = "make strict"
	own("make strict", false)
	l.setup.Owner = "make all"
	own("make all", true)
	// It changes while the old one runs.
	l.put("a/a.go", "3")
	x := l.begin(false)
	l.setup.Owner = "make other"
	l.line("Checks: running (task x/task-7)")
	x.Finish(End{Output: []byte("fine")}, nil)
	l.line("Checks: not run since the last change (1 file)")
	own("make other", false)
}

// A restore makes its checkpoint itself. As the first action after a start it must
// count as a change.
func TestTheStateBeforeARestoreIsTheBase(t *testing.T) {
	l := goLab(t)
	l.r = &Record{workspace: l.r.workspace, store: l.r.store, tested: map[string]string{}, runs: map[project]*run{}, full: map[project]*run{}, missed: map[string]string{}, made: map[string]string{}, told: map[string]string{}}
	l.put("a/a.go", "bad") // Before the start.
	l.r.Before()
	l.put("a/a.go", "restored")
	l.line("Checks: not run since the last change (1 file)")
	l.passes(false)
}

func TestNothingRunsTwiceForTheSameFiles(t *testing.T) {
	l := goLab(t)
	x, text := l.next(false)
	if x != nil || !strings.Contains(text, "Nothing changed since the server started") {
		t.Fatalf("%s", text)
	}
	l.put("a/a.go", "2")
	l.passes(false)
	for range 2 {
		if x, text = l.next(false); x != nil || !strings.HasPrefix(text, "Check result: no failures\n") || !strings.HasSuffix(text, "\n"+sameResult) || strings.Count(text, sameResult) != 1 {
			t.Fatalf("%s", text)
		}
	}
	if got := l.passes(true); got != "go test -json -count=1 ./... 1>&3" { // Not all of them ran before.
		t.Fatal(got)
	}
	if x, text = l.next(true); x != nil || !strings.Contains(text, "all 3 packages") || !strings.HasSuffix(text, sameResult) {
		t.Fatalf("%s", text)
	}
	l.put("README.md", "2")
	if x, _ = l.next(true); x != nil {
		t.Fatal("a document started all tests")
	}
	l.put("a/a.go", "3")
	l.passes(false)
	if x, _ = l.next(true); x == nil {
		t.Fatal("the pass of all tests is older than the change")
	}
	// A result that is no pass can come from outside the files, so it runs again.
	l.fails(true)
	if x, _ = l.next(false); x == nil || !x.all {
		t.Fatal("a failure counts as a result that stays")
	}
}

func TestNoTestsIsSaidOnce(t *testing.T) {
	l := newLab(t, map[string]string{"go.mod": goModule, "a/a.go": "1", "deploy/k8s.yaml": "1", "b/b.go": "1", "b/b_test.go": "1"})
	l.put("a/a.go", "2")
	x := l.begin(false)
	if text := x.finish(`{"Action":"skip","Package":"x/a"}`+"\n", 0); !strings.HasPrefix(text, "Check result: no tests found\n") {
		t.Fatal(text)
	}
	l.line("")
	if x, _ := l.next(false); x != nil {
		t.Fatal("it looks for tests again")
	}
	l.put("deploy/k8s.yaml", "2")
	l.line("Checks: not run since the last change (1 file)")
	if got := l.begin(false); got.Command != "go test -json -count=1 './a' 1>&3" { // The .yaml has no folder of its own to test.
		t.Fatal(got.Command)
	} else {
		got.finish(goPass, 0)
	}
	l.line("Checks: passed (tests of the changed files), 0 changes since, 1 changed file without a test")
	l.put("a/a.go", "1")
	l.put("deploy/k8s.yaml", "3")
	for range 2 {
		if x, text := l.next(false); x != nil || !strings.Contains(text, "No test belongs to the 1 changed file: deploy/k8s.yaml.") {
			t.Fatal(text)
		}
	}
}

// A changed file that no test saw is named, and it never counts as tested.
func TestFilesThatNoTestSees(t *testing.T) {
	l := newLab(t, map[string]string{"go.mod": goModule, "a/a.go": "package a", "a/a_test.go": "package a", "a/int_test.go": "//go:build integration\n\npackage a",
		"none/n.go": "package none", "web/package.json": `{"scripts":{"build":"x"}}`, "web/app.js": "1", "c/c.go": "package c"})
	l.put("a/a.go", "package a // new")
	l.put("a/int_test.go", "//go:build integration\n\npackage a // new")
	l.put("none/n.go", "package none // new")
	l.put("web/app.js", "2")
	const without = "Checks: passed (tests of the changed files), 0 changes since, 3 changed files without a test"
	x := l.begin(false)
	text := x.finish(goPass, 0)
	if !strings.Contains(text, "No test of this run sees these changed files: a/int_test.go, none/n.go, web/app.js.") || strings.Contains(text, "part of the tests") {
		t.Error(text)
	}
	l.line(without)
	if x, text = l.next(false); x != nil || !strings.Contains(text, "web/app.js") || !strings.HasSuffix(text, sameResult) {
		t.Fatalf("the same files run again: %s", text)
	}
	l.put("a/a.go", "package a // newer")
	l.passes(false)
	l.line(without)
	// All packages: the tests of another one can use the package without tests.
	l.passes(true)
	l.line("Checks: passed (all tests), 0 changes since, 2 changed files without a test")
	if x, text = l.next(true); x != nil || !strings.Contains(text, "a/int_test.go, web/app.js") {
		t.Fatal(text)
	}
	l.put("a/int_test.go", "//go:build integration\n\npackage a // newer")
	if x, text = l.next(false); x != nil || !strings.HasPrefix(text, "Check result: no tests found\nNo test belongs to the 2 changed files: a/int_test.go, web/app.js.") {
		t.Fatal(text)
	}
	l.put("web/app.js", "3")
	if x, text = l.next(false); x != nil || !strings.HasPrefix(text, "Check result: no tests found\n") || !strings.Contains(text, "web/app.js") {
		t.Fatal(text)
	}
}

const (
	pyPass = "import unittest\nclass A(unittest.TestCase):\n    def test_a(self): pass\n"
	pyFunc = "def test_f():\n    assert 1 == 2\n"
)

// unittest passes without a word about the test files that it did not find.
func TestTestFilesThatUnittestDoesNotFind(t *testing.T) {
	for _, c := range []struct {
		name  string
		files map[string]string
		lost  string
	}{
		{"a folder without __init__.py", map[string]string{"setup.py": "", "tests/test_a.py": pyPass, "tests/unit/test_b.py": pyPass}, "tests/unit/test_b.py"},
		{"a folder with it", map[string]string{"setup.py": "", "tests/test_a.py": pyPass, "tests/unit/test_b.py": pyPass, "tests/unit/__init__.py": ""}, ""},
		{"tests beside a test at the top", map[string]string{"test_a.py": pyPass, "tests/test_b.py": pyPass}, "tests/test_b.py"},
		{"two folders", map[string]string{"setup.py": "", "tests/test_a.py": pyPass, "test/test_b.py": pyPass}, "test/test_b.py"},
		{"another name", map[string]string{"test_a.py": pyPass, "calc_test.py": pyPass, "test-b.py": pyPass, "testing.py": "x = 1"}, "calc_test.py"},
		{"a function for pytest", map[string]string{"test_a.py": pyPass, "test_f.py": pyFunc}, "test_f.py"},
		{"a class for pytest", map[string]string{"test_a.py": pyPass, "test_f.py": "class TestF:\n    def test_f(self): pass\n"}, "test_f.py"},
		{"a class that others use", map[string]string{"test_a.py": "class TestBase:\n    pass\n" + pyPass}, ""},
		{"another project", map[string]string{"setup.py": "", "test_a.py": pyPass, "api/setup.py": "", "api/tests/test_b.py": pyPass, "testdata/test_x.py": pyFunc}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newLab(t, c.files)
			x := l.begin(true)
			if x.dir != "." || !strings.Contains(x.Command, "unittest") {
				x.Abort()
				t.Fatal(x.Command)
			}
			text := x.finish(pyThree, 0)
			if c.lost == "" {
				if !strings.HasPrefix(text, "Check result: no failures\n") {
					t.Fatal(text)
				}
				return
			}
			if !strings.HasPrefix(text, "Check result: not known\n3 tests passed, ") || !strings.Contains(text, "These test files did not run: "+c.lost+".") || strings.Contains(text, "all tests.") {
				t.Fatal(text)
			}
			l.line("Checks: result not known, 0 changes since")
			if x, text := l.next(false); x == nil {
				t.Fatalf("it counts as a pass: %s", text)
			}
		})
	}
}

// Shared code: the tests of the project with the change say nothing about the
// projects that use it. So All runs every project again.
func TestAllLooksAtTheWholeWorkspace(t *testing.T) {
	l := newLab(t, map[string]string{"lib/go.mod": goModule, "lib/l.go": "1", "lib/l_test.go": "1", "app/go.mod": goModule, "app/a_test.go": "1", "shared/x.json": "1"})
	all := func(want int) {
		t.Helper()
		ran := map[string]bool{}
		for range want {
			ran[l.passes(true)] = true
		}
		if len(ran) != want {
			t.Fatalf("%v", ran)
		}
		if x, text := l.next(true); x != nil || !strings.HasSuffix(text, sameResult) {
			t.Fatal("All runs again")
		}
	}
	all(2)
	l.put("lib/l.go", "2")
	x := l.begin(false)
	if text := x.finish(goPass, 0); x.dir != "lib" || !strings.Contains(text, "Other projects that use them were not tested; All true tests everything.") {
		t.Fatal(text)
	}
	x, _ = l.next(true)
	if x == nil || x.dir != "app" {
		t.Fatal("All repeats the old pass of a project that can use the changed one")
	}
	l.passes(true)
	all(0)
	l.put("shared/x.json", "2") // Data that belongs to no project.
	l.line("Checks: passed (all tests of go test (app)), 1 file changed since")
	if x, text := l.next(false); x != nil || !strings.HasPrefix(text, "Check result: no tests found\n") || !strings.Contains(text, "shared/x.json. All true runs the tests of all projects.") {
		t.Fatal(text)
	}
	first := l.passes(true)
	l.line("Checks: passed (all tests of go test (" + first[len("cd './"):len("cd './")+3] + ")), 1 file changed since")
	l.passes(true)
	if got := l.r.Line(t.Context(), "s1", false, l.owner); !strings.HasSuffix(got, "), 0 changes since") {
		t.Error(got)
	}
	all(0)
}

// Two projects that fail: each call takes the other one, and no text asks for a
// call that can only repeat what is known.
func TestFailingProjectsTakeTurns(t *testing.T) {
	for _, all := range []bool{false, true} {
		l := newLab(t, map[string]string{"api/go.mod": goModule, "api/a.go": "1", "api/a_test.go": "1", "web/go.mod": goModule, "web/w.go": "1", "web/w_test.go": "1"})
		l.put("api/a.go", "2")
		l.put("web/w.go", "2")
		before := ""
		for n := range 5 {
			x := l.begin(all)
			text := x.finish(goFail, 1)
			if x.dir == before {
				t.Fatalf("all=%v: %s twice", all, before)
			}
			if n == 0 && !strings.Contains(text, "Not checked yet: ") {
				t.Error(text)
			}
			if n > 0 && (strings.Contains(text, "again") || !strings.Contains(text, "No change since the last result of go test ("+before+"): failures.")) {
				t.Errorf("all=%v: %s", all, text)
			}
			before = x.dir
		}
	}
}

func TestAProjectWithoutTestsGetsNoLine(t *testing.T) {
	l := newLab(t, map[string]string{"p.js": "1", "d.json": "1"})
	l.put("d.json", "2") // Data, or a language that the server does not know.
	if _, text := l.next(false); !strings.Contains(text, "no test setup for d.json") {
		t.Fatal(text)
	}
	l.put("d.json", "1")
	l.put("p.js", "2")
	l.line("")
	if _, text := l.next(false); !strings.Contains(text, "no test setup for p.js") || !strings.Contains(text, "check-command") {
		t.Fatal(text)
	}
	if _, text := l.next(true); !strings.Contains(text, "check-command") {
		t.Fatal(text)
	}
	l.line("")
}

func TestTwoProjects(t *testing.T) {
	l := newLab(t, map[string]string{"api/setup.py": "1", "api/a.py": "1", "srv/go.mod": goModule, "srv/a.go": "1", "srv/b.go": "1", "srv/a_test.go": "1", "x.js": "1"})
	l.put("api/a.py", "2")
	l.put("srv/a.go", "2")
	l.put("srv/b.go", "2")
	x := l.begin(false)
	if x.dir != "srv" { // It has more changes.
		t.Fatal(x.Label)
	}
	if text := x.finish(goFail, 1); !strings.Contains(text, "Not checked yet: unittest (api), 1 changed file. Call check again.") {
		t.Fatal(text)
	}
	// The same files would fail again, so the other project is next.
	if got := l.passes(false); !strings.HasPrefix(got, "cd './api' && ") {
		t.Fatal(got)
	}
	l.line("Checks: 1 failure of go test (srv), 0 changes since")
	l.put("srv/a.go", "3")
	l.put("api/a.py", "3")
	if got := l.passes(false); !strings.HasPrefix(got, "cd './srv' && ") {
		t.Fatal(got)
	}
	l.line("Checks: passed (all tests of go test (srv)), 1 file changed since")

	// All tests of all projects need one call for each of them. The ones of srv
	// have just passed, because it has only one package.
	if got := l.passes(true); !strings.HasPrefix(got, "cd './api' && ") {
		t.Fatal(got)
	}
	if x, text := l.next(true); x != nil || !strings.HasSuffix(text, sameResult) {
		t.Fatal(text)
	}
	l.put("srv/a.go", "4")
	l.put("api/a.py", "4")
	first, second := l.passes(true), l.passes(true)
	if first == second {
		t.Fatalf("%q twice", first)
	}
	if x, text := l.next(true); x != nil || !strings.HasSuffix(text, sameResult) {
		t.Fatal(text)
	}
	l.put("x.js", "2") // No project, but it changed.
	if x, text := l.next(false); x != nil || strings.Contains(text, sameResult) || !strings.Contains(text, "no test setup for x.js") {
		t.Fatal(text)
	}
}

func TestADeletedProjectIsForgotten(t *testing.T) {
	l := newLab(t, map[string]string{"go.mod": goModule, "a/a.go": "1", "old/go.mod": goModule, "old/a.go": "1"})
	l.put("old/a.go", "2")
	l.fails(false)
	l.line("Checks: 1 failure of go test (old), 0 changes since")
	l.remove("old/a.go")
	l.remove("old/go.mod")
	if got := l.r.Line(t.Context(), "s1", false, l.owner); strings.Contains(got, "failure") {
		t.Error(got)
	}
	for range 3 {
		x, _ := l.next(false)
		if x == nil {
			return
		}
		if x.dir != "." {
			t.Fatal(x.Command)
		}
		l.passes(false)
	}
	t.Fatal("it never ends")
}

func TestOnlyOneCheckAtATime(t *testing.T) {
	l := goLab(t)
	l.put("a/a.go", "2")
	other, _ := l.next(false)
	x := l.begin(false)
	if err := other.Begin("x/task-8"); err == nil || !strings.Contains(err.Error(), "already running as task x/task-7") {
		t.Fatal(err)
	}
	if _, _, err := l.r.Next(false, l.setup); err == nil {
		t.Fatal("a second plan")
	}
	x.Abort()
	l.line("Checks: not run since the last change (1 file)")
	x = l.begin(false)
	if text := x.Finish(End{Canceled: true, Code: -1}, nil); text != "Check was canceled. The record did not change." {
		t.Fatal(text)
	}
	l.line("Checks: not run since the last change (1 file)")
	l.passes(false)
}

func TestTheLineIsRepeatedOnlyWhenItIsNew(t *testing.T) {
	l := goLab(t)
	count := 0
	for i := range 10 {
		l.put("a/a.go", fmt.Sprint("edit ", i))
		if l.r.Line(t.Context(), "s1", true, l.owner) != "" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("%d lines for ten edits", count)
	}
	if l.r.Line(t.Context(), "s2", true, l.owner) == "" || l.r.Line(t.Context(), "s1", false, l.owner) == "" {
		t.Error("another client, or a command, needs the line")
	}
	checkpoint.Open(l.ws).SetOff(true)
	defer checkpoint.Open(l.ws).SetOff(false)
	if got := l.r.Line(t.Context(), "s1", false, l.owner); got != "" {
		t.Errorf("without checkpoints: %q", got)
	}
}

// Gemini can make a check pass by changing the test. The result names it.
func TestChangedTestsAreNamed(t *testing.T) {
	l := newLab(t, map[string]string{"go.mod": goModule, "a/a.go": "1", "a/a_test.go": "1", "b/b.go": "1"})
	l.put("a/a_test.go", "2")
	l.put("a/a.go", "2")
	x := l.begin(false)
	text := x.finish(goPass, 0)
	want := "Check result: no failures\n1 test passed, 0.0 s. go test, 1 of 2 packages: those with changes. Packages that use them were not tested; All true tests everything.\nChanged since the last pass, and part of the tests: a/a_test.go."
	if text != want {
		t.Errorf("%s\nwant\n%s", text, want)
	}
	l.put("a/a.go", "3")
	if x = l.begin(false); strings.Contains(x.finish(goPass, 0), "part of the tests") {
		t.Error("the test did not change since the last pass")
	}
}

func TestTheGrowthOfTheCacheIsShown(t *testing.T) {
	for size, want := range map[int64]string{19 << 20: "", 78 << 20: "\nThe tests wrote 78 MB of cache to the disk."} {
		l := goLab(t)
		l.put("a/a.go", "2")
		x := l.begin(false)
		x.Wrote = func() int64 { return size }
		if text := x.finish(goPass, 0); !strings.HasSuffix(text, "everything."+want) {
			t.Errorf("%s", text)
		}
	}
}

func TestTheRecordTakesManyCallersAtOnce(t *testing.T) {
	l := goLab(t)
	var all sync.WaitGroup
	for i := range 6 {
		all.Go(func() {
			for n := range 5 {
				l.put(fmt.Sprintf("a/f%d.go", i), fmt.Sprint(n))
				l.r.Line(t.Context(), fmt.Sprint(i), true, l.owner)
				l.r.Saved()
				if x, _, err := l.r.Next(n%2 == 0, l.setup); err == nil && x != nil && x.Begin(fmt.Sprint(i, n)) == nil {
					x.finish(goPass, 0)
				}
			}
		})
	}
	all.Wait()
	l.put("a/a.go", "last")
	l.passes(true) // Files that somebody wrote after the last check are in this one.
	l.line("Checks: passed (all tests), 0 changes since")
}

func TestAListStaysShort(t *testing.T) {
	names := slices.Repeat([]string{"a\nb"}, 7)
	if got := list(names, 5); got != "a b, a b, a b, a b, a b, and 2 more" {
		t.Fatal(got)
	}
}

// A large repository with many projects, all of them changed.
func BenchmarkNextWith200Projects(b *testing.B) {
	b.Setenv("GEMFINGERS_HOME", b.TempDir())
	ws := b.TempDir()
	put := func(name, text string) {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(ws, name)), 0o755)
		if err := os.WriteFile(filepath.Join(ws, name), []byte(text), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	for p := range 200 {
		put(fmt.Sprintf("p%d/go.mod", p), goModule)
		for f := range 20 {
			put(fmt.Sprintf("p%d/d%d/f.go", p, f), "package f")
		}
	}
	r := For(ws)
	if err := r.store.Save("one"); err != nil {
		b.Fatal(err)
	}
	r.Saved()
	for p := range 200 {
		put(fmt.Sprintf("p%d/d0/f.go", p), "package f // new")
	}
	for _, all := range []bool{false, true} {
		b.Run(fmt.Sprint("all=", all), func(b *testing.B) {
			for range b.N {
				if x, _, err := r.Next(all, Setup{}); err != nil || x == nil {
					b.Fatal(x, err)
				}
			}
		})
	}
	b.Run("line", func(b *testing.B) {
		for range b.N {
			r.Line(b.Context(), "s", false, func() string { return "" })
		}
	})
}
