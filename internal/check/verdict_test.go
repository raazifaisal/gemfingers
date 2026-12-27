package check

import (
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The last lines that real runners print. The numbers must never turn "no test
// ran" into a pass, and a hidden exit code must not hide a failed test.
func TestVerdictOfText(t *testing.T) {
	const jest = "Tests:       1 failed, 1 skipped, 2 passed, 4 total\n"
	for _, c := range []struct {
		name, out string
		code      int
		want      Result
		numbers   string // passed/failed/skipped/broken
	}{
		{"unittest 3.9 without tests", "\n----\nRan 0 tests in 0.000s\n\nOK\n", 0, NoTests, "0/0/0/0"},
		{"unittest 3.12 without tests", "Ran 0 tests in 0.000s\n\nNO TESTS RAN\n", 5, NoTests, "0/0/0/0"},
		{"unittest fails", "Ran 6 tests in 0.000s\n\nFAILED (failures=1, errors=2, skipped=1)\n", 1, Failures, "2/3/1/0"},
		{"unittest passes", "Ran 3 tests in 0.000s\n\nOK (skipped=1)\n", 0, NoFailures, "2/0/1/0"},
		{"unittest, all skipped", "Ran 1 test in 0.000s\n\nOK (skipped=1)\n", 0, NoTests, "0/0/1/0"},
		{"unittest, a file does not load", "E\n====\nERROR: test_br (unittest.loader._FailedTest.test_br)\n----\nRan 1 test in 0.000s\n\nFAILED (errors=1)\n", 1, NotStarted, "0/0/0/1"},
		{"unittest, a file does not load beside a pass", "ERROR: test_br (unittest.loader._FailedTest.test_br)\n----\nRan 2 tests in 0.000s\n\nFAILED (errors=1)\n", 1, Failures, "1/0/0/1"},
		{"pytest fails", "1 failed, 1 passed, 1 skipped in 0.02s\n", 1, Failures, "1/1/1/0"},
		{"pytest passes", "=== 12 passed in 0.02s ===\n", 0, NoFailures, "12/0/0/0"},
		{"pytest, all skipped", "1 skipped in 0.00s\n", 0, NoTests, "0/0/1/0"},
		{"pytest without tests", "no tests ran in 0.00s\n", 5, NoTests, "0/0/0/0"},
		{"jest fails", jest, 1, Failures, "2/1/1/0"},
		{"jest || true", jest, 0, Failures, "2/1/1/0"},
		{"vitest passes, in color", "\x1b[2m Test Files \x1b[22m \x1b[1m\x1b[32m1 passed\x1b[39m\x1b[22m (1)\n\x1b[2m      Tests \x1b[22m \x1b[1m\x1b[32m3 passed\x1b[39m\x1b[22m (3)\n", 0, NoFailures, "3/0/0/0"},
		{"node without tests", "ℹ tests 0\nℹ pass 0\nℹ fail 0\n", 0, NoTests, "0/0/0/0"},
		{"node passes", "ℹ tests 2\nℹ pass 2\nℹ fail 0\n", 0, NoFailures, "2/0/0/0"},
		{"go without tests", "?   \tex/notest\t[no test files]\nok  \tex\t0.082s [no tests to run]\n", 0, NoTests, "0/0/0/0"},
		{"go passes", "ok  \tex\t(cached)\n", 0, NoFailures, "1/0/0/0"},
		{"go fails", "--- FAIL: TestBad (0.00s)\nFAIL\nFAIL\tex\t0.376s\n", 1, Failures, "0/1/0/0"},
		{"go does not build", "# ex\n./a.go:3:1: syntax error\nFAIL\tex [build failed]\nFAIL\n", 1, NotStarted, "0/0/0/1"},
		{"no number", "all good\n", 0, NoTests, "0/0/0/0"},
		{"no program", "make: *** No rule to make target `test'.  Stop.\n", 2, Failures, "0/0/0/0"},
		{"an own runner that failed", "case 1 ok\ncase 2 FAILED\nmake: *** [test] Error 1\n", 2, Failures, "0/0/0/0"},
		{"npm finds no program", "sh: mocha: command not found\n", 127, NotStarted, "0/0/0/0"},
		{"unittest, an expected failure", "Ran 2 tests in 0.000s\n\nOK (expected failures=1)\n", 0, NoFailures, "1/0/1/0"},
		{"unittest, skipped and an expected failure", "Ran 3 tests in 0.000s\n\nOK (skipped=1, expected failures=1)\n", 0, NoFailures, "1/0/2/0"},
		{"unittest, an unexpected success", "Ran 2 tests in 0.000s\n\nFAILED (unexpected successes=1)\n", 1, Failures, "1/1/0/0"},
		{"go test -cover without a test", "ok  \tx/a\t0.301s\tcoverage: 0.0% of statements [no tests to run]\n", 0, NoTests, "0/0/0/0"},
		{"go test -cover", "ok  \tx/a\t0.301s\tcoverage: 7.0% of statements\n", 0, NoFailures, "1/0/0/0"},
		{"node, a file without a test", "✔ a.test.js (83.8ms)\nℹ tests 1\nℹ pass 1\nℹ fail 0\n", 0, NoTests, "0/0/0/0"},
		{"node, such a file beside a test, TAP", "# Subtest: t/a.mjs\nok 1 - t/a.mjs\n# Subtest: one\nok 2 - one\n# pass 2\n# fail 0\n", 0, NoFailures, "1/0/0/0"},
		{"passed with a bad exit code", "Tests:       2 passed, 2 total\n", 1, Failures, "2/0/0/0"},
		{"no tests in one project, passed in another", "NO TESTS RAN\nTests:       2 passed, 2 total\n", 1, Failures, "2/0/0/0"},
		{"patterns that nobody tested do not count", "  3 passing (5ms)\ntest result: ok. 5 passed; 0 failed; 0 ignored\n", 0, NoTests, "0/0/0/0"},
	} {
		got := textReport{}.Tally([]byte(c.out), false)
		if verdict := Verdict(got, c.code, false); verdict != c.want {
			t.Errorf("%s: %s, want %s", c.name, verdict, c.want)
		}
		if n := numbers(got); n != c.numbers {
			t.Errorf("%s: %s, want %s", c.name, n, c.numbers)
		}
	}
}

func numbers(t Tally) string {
	return fmt.Sprintf("%d/%d/%d/%d", t.Passed, t.Failed, t.Skipped, len(t.Broken))
}

// The owner names a command for a runner that the server does not know. Then the
// exit code counts, but a number still wins over it.
func TestTheOwnersCommandCountsByItsExitCode(t *testing.T) {
	for _, c := range []struct {
		out  string
		code int
		late bool
		want Result
	}{
		{"all good", 0, false, NoFailures},
		{"error[E0425]", 101, false, Failures},
		{"sh: cargo: command not found", 127, false, NotStarted},
		{"", 126, false, NotStarted},
		{"compiling", -1, true, Failures},
		{"Ran 0 tests in 0.000s\n\nOK\n", 0, false, NoTests},
		{"1 failed, 3 passed in 0.1s\n", 0, false, Failures},
	} {
		tally := textReport{}.Tally([]byte(c.out), c.late)
		tally.OwnersCommand = true
		if got := Verdict(tally, c.code, c.late); got != c.want {
			t.Errorf("%q with code %d: %s, want %s", c.out, c.code, got, c.want)
		}
	}
}

const (
	// Shortened copies of real reports.
	vitestSyntax = `{"numTotalTestSuites":1,"numFailedTestSuites":1,"numTotalTests":0,"success":false,"testResults":[{"assertionResults":[],"startTime":1798237252814,"endTime":1798237252814,"status":"failed","message":"Transform failed with 1 error:\n\n[PARSE_ERROR] Unexpected token","name":"/w/br/syntax.test.ts"}]}`
	pytestNone   = `<?xml version="1.0" encoding="utf-8"?><testsuites name="pytest tests"><testsuite name="pytest" errors="0" failures="0" skipped="0" tests="0" time="0.003" timestamp="2026-12-26T03:50:03.421790+00:00" hostname="h" /></testsuites>`
	pytestMixed  = `<?xml version="1.0" encoding="utf-8"?><testsuites name="pytest tests"><testsuite name="pytest" errors="0" failures="1" skipped="1" tests="3" time="0.018" hostname="the-name-of-the-mac"><testcase classname="test_p" name="test_ok" time="0.000" /><testcase classname="test_p" name="test_bad" time="0.000"><failure message="assert [1, 2] == [1, 3]">&gt;   def test_bad(): assert [1,2]==[1,3]
E   assert [1, 2] == [1, 3]</failure></testcase><testcase classname="test_p" name="test_s" time="0.000"><skipped type="pytest.skip" message="unconditional skip">/w/test_p.py:4: unconditional skip</skipped></testcase></testsuite></testsuites>`
	pytestBroken = `<testsuites name="pytest tests"><testsuite name="pytest" errors="1" tests="1"><testcase classname="" name="broken.test_br" time="0.000"><error message="collection failure">ImportError</error></testcase></testsuite></testsuites>`
	pytestSkip   = `<testsuites><testsuite tests="1" skipped="1"><testcase classname="o" name="s"><skipped message="x">y</skipped></testcase></testsuite></testsuites>`
	// Written by hand after the format of jest.
	jestMixed = `{"numFailedTests":1,"testResults":[{"assertionResults":[{"fullName":"g ok","status":"passed","failureMessages":[]}],"message":"","name":"/w/g.test.js","status":"passed"},{"assertionResults":[{"fullName":"ok","status":"passed","failureMessages":[]},{"fullName":"bad","status":"failed","failureMessages":["Error: expect(received).toBe(expected)\n    at Object.<anonymous> (/w/f.test.js:3:9)\n    at run (/w/node_modules/jest-circus/x.js:1:1)"]},{"fullName":"later","status":"pending","failureMessages":[]}],"message":"x","name":"/w/f.test.js","status":"failed"}]}`
	jestEmpty = `{"numTotalTests":0,"testResults":[{"assertionResults":[],"message":"  ● Test suite failed to run\n\n    Your test suite must contain at least one test.","name":"/w/br/empty.test.js","status":"failed"}]}`
	jestAfter = `{"testResults":[{"assertionResults":[{"fullName":"ok","status":"passed"}],"message":"Error in afterAll","name":"/w/a.test.js","status":"failed"}]}`
	jestHalf  = `{"testResults":[{"assertionResults":[{"fullName":"ok","status":"passed"}],"message":"","name":"/w/a.test.js","status":"passed"},{"assertionResults":[],"message":"Your test suite must contain at least one test.","name":"/w/b.test.js","status":"failed"}]}`

	goPass  = `{"Action":"run","Package":"a","Test":"T"}` + "\n" + `{"Action":"pass","Package":"a","Test":"T"}` + "\n" + `{"Action":"pass","Package":"a"}` + "\n"
	nodeEnd = `{"t":"end"}` + "\n"
	nodeOK  = `{"t":"dequeue","n":"ok","f":"/w/a.test.js","l":2,"d":0}` + "\n" + `{"t":"pass","n":"ok","f":"/w/a.test.js","l":2,"d":0,"k":"test"}` + "\n"
)

func TestVerdictOfReports(t *testing.T) {
	for _, c := range []struct {
		name, kind, report string
		code               int
		late               bool
		want               Result
		numbers            string
	}{
		{"vitest: syntax error", "jest", vitestSyntax, 1, false, NotStarted, "0/0/0/1"},
		{"jest: mixed", "jest", jestMixed, 1, false, Failures, "2/1/1/0"},
		{"jest: mixed, code 0", "jest", jestMixed, 0, false, Failures, "2/1/1/0"},
		{"jest: a file without tests", "jest", jestEmpty, 1, false, NoTests, "0/0/0/0"},
		{"jest: a file without tests beside a pass", "jest", jestHalf, 1, false, Failures, "1/0/0/0"},
		{"jest: an error after the tests", "jest", jestAfter, 1, false, Failures, "1/0/0/1"},
		{"jest: nothing related", "jest", `{"testResults":[]}`, 0, false, NoTests, "0/0/0/0"},
		{"jest: no report, code 0", "jest", "", 0, false, Unknown, "0/0/0/0"},
		{"jest: cut report, code 0", "jest", jestMixed[:200], 0, false, Unknown, "0/0/0/0"},
		{"jest: other JSON, code 0", "jest", `{}`, 0, false, Unknown, "0/0/0/0"},
		{"jest: no report, code 1", "jest", "", 1, false, NotStarted, "0/0/0/0"},
		{"unittest: passes", "unittest", `{"ok": 2, "skipped": 1, "failed": []}`, 0, false, NoFailures, "2/0/1/0"},
		{"unittest: does not load", "unittest", `{"ok": 0, "skipped": 0, "failed": [["unittest.loader._FailedTest.test_a", "SyntaxError"]]}`, 1, false, NotStarted, "0/0/0/1"},
		{"unittest: no test, Python 3.12", "unittest", `{"ok": 0, "skipped": 0, "failed": []}`, 5, false, NoTests, "0/0/0/0"},
		{"unittest: a test ends the process", "unittest", "", 0, false, Unknown, "0/0/0/0"},
		{"unittest: other JSON", "unittest", `{}`, 0, false, Unknown, "0/0/0/0"},
		{"jest: too late", "jest", "", -1, true, Failures, "0/0/0/0"},
		{"pytest: none", "junit", pytestNone, 5, false, NoTests, "0/0/0/0"},
		{"pytest: mixed", "junit", pytestMixed, 1, false, Failures, "1/1/1/0"},
		{"pytest: does not load", "junit", pytestBroken, 2, false, NotStarted, "0/0/0/1"},
		{"pytest: all skipped", "junit", pytestSkip, 0, false, NoTests, "0/0/1/0"},
		{"pytest: cut after a pass, code 0", "junit", pytestMixed[:300], 0, false, Failures, "1/0/0/0"},
		{"go: passes", "go", goPass, 0, false, NoFailures, "1/0/0/0"},
		{"go: passes with code 1", "go", goPass, 1, false, Failures, "1/0/0/0"},
		{"go: one builds, one does not", "go", goPass + `{"ImportPath":"b","Action":"build-output","Output":"b.go:1: bad\n"}` + "\n" + `{"ImportPath":"b","Action":"build-fail"}` + "\n" + `{"Action":"fail","Package":"b","FailedBuild":"b"}` + "\n", 1, false, Failures, "1/0/0/1"},
		{"go: a crash in TestMain beside a failure", "go", `{"Action":"fail","Package":"a","Test":"T"}` + "\n" + `{"Action":"fail","Package":"b"}` + "\n", 1, false, Failures, "0/1/0/1"},
		{"go: late, the first test hangs", "go", `{"Action":"run","Package":"a","Test":"T"}` + "\n" + `{"Action":"run","Package":"a","Test":"T/sub"}` + "\n" + `{"Action":"outp`, -1, true, Failures, "0/1/0/0"},
		{"go: late before a test", "go", "", -1, true, NotStarted, "0/0/0/0"},
		{"go: no test files", "go", `{"Action":"skip","Package":"a"}` + "\n", 0, false, NoTests, "0/0/0/0"},
		{"go: other text in the report", "go", goPass + "noise\n", 0, false, Failures, "1/0/0/0"},
		{"go: a cut line", "go", goPass + `{"Action":"pa`, 0, false, Failures, "1/0/0/0"},
		{"node: passes", "node", nodeOK + nodeEnd, 0, false, NoFailures, "1/0/0/0"},
		{"node: no last line, code 0", "node", nodeOK, 0, false, Failures, "1/0/0/0"},
		{"node: empty report, code 0", "node", "", 0, false, Unknown, "0/0/0/0"},
		{"node: the process ends while a test runs", "node", nodeOK + `{"t":"dequeue","n":"two","f":"/w/a.test.js","l":3,"d":0}` + "\n" + nodeEnd, 0, false, Unknown, "1/0/0/0"},
		{"node: the process ends with code 1 in the first test", "node", `{"t":"dequeue","n":"two","f":"/w/a.test.js","l":3,"d":0}` + "\n" + `{"t":"fail","n":"a.test.js","f":"/w/a.test.js","l":1,"d":0}` + "\n" + nodeEnd, 1, false, Failures, "0/0/0/1"},
		{"node: only such a test", "node", `{"t":"dequeue","n":"two","f":"/w/a.test.js","l":3,"d":0}` + "\n" + nodeEnd, 0, false, Unknown, "0/0/0/0"},
		{"node: a file without tests", "node", `{"t":"pass","n":"b.test.js","f":"/w/b.test.js","l":1,"k":"test"}` + "\n" + nodeEnd, 0, false, NoTests, "0/0/0/0"},
		{"node: late", "node", nodeOK + `{"t":"dequeue","n":"a.test.js","f":"/w/a.test.js","l":1,"d":0}` + "\n" + `{"t":"dequeue","n":"group","f":"/w/a.test.js","l":3,"d":0}` + "\n" + `{"t":"dequeue","n":"slow","f":"/w/a.test.js","l":4,"d":1}` + "\n", -1, true, Failures, "1/1/0/0"},
	} {
		r := newReader(c.kind)
		for raw := []byte(c.report); len(raw) > 0; { // As it comes through a pipe.
			n := min(len(raw), 7)
			_, _ = r.Write(raw[:n])
			raw = raw[n:]
		}
		got := r.Tally(nil, c.late)
		if verdict := Verdict(got, c.code, c.late); verdict != c.want {
			t.Errorf("%s: %s, want %s", c.name, verdict, c.want)
		}
		if n := numbers(got); n != c.numbers {
			t.Errorf("%s: %s, want %s", c.name, n, c.numbers)
		}
	}
}

func TestAReportHasLimits(t *testing.T) {
	long := `{"Action":"output","Package":"a","Test":"T","Output":"` + strings.Repeat("x", maxLine+1) + `"}` + "\n"
	r := newReader("go")
	_, _ = r.Write([]byte(goPass + long + goPass))
	if tally := r.Tally(nil, false); !tally.Unreadable || Verdict(tally, 0, false) == NoFailures {
		t.Fatalf("a line of 1 MB was dropped without a word: %+v", tally)
	}
	r = newReader("jest")
	_, _ = r.Write([]byte(`{"testResults":[`))
	for range maxReport >> 20 {
		_, _ = r.Write([]byte(strings.Repeat(" ", 1<<20)))
	}
	_, _ = r.Write([]byte(`]}`))
	if tally := r.Tally(nil, false); !tally.Unreadable {
		t.Fatal("a report over the limit counts")
	}
}

// The report comes from the sandbox. Tests that never end and names that never
// repeat must not fill the memory of the server.
func TestTheMemoryOfAReportHasALimit(t *testing.T) {
	long := strings.Repeat("x", 30_000)
	for name, line := range map[string]func(i int) (kind, line string){
		"go, output": func(i int) (string, string) {
			return "go", fmt.Sprintf(`{"Action":"output","Package":"p","Test":"t%d","Output":%q}`, i, long)
		},
		"go, names": func(i int) (string, string) {
			return "go", fmt.Sprintf(`{"Action":"run","Package":"p","Test":"t%d%s"}`, i, long)
		},
		"go, failures": func(i int) (string, string) {
			return "go", fmt.Sprintf(`{"Action":"build-fail","ImportPath":"t%d%s"}`, i, long)
		},
		"node, stderr":  func(i int) (string, string) { return "node", fmt.Sprintf(`{"t":"stderr","f":"t%d","m":%q}`, i, long) },
		"node, dequeue": func(i int) (string, string) { return "node", fmt.Sprintf(`{"t":"dequeue","n":"t%d%s"}`, i, long) },
	} {
		kind, _ := line(0)
		r := newReader(kind)
		var a, b runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&a)
		for i := range 2000 { // 60 MB
			_, text := line(i)
			_, _ = r.Write([]byte(text + "\n"))
		}
		runtime.GC()
		runtime.ReadMemStats(&b)
		if kept := (int64(b.HeapAlloc) - int64(a.HeapAlloc)) >> 20; kept > 40 {
			t.Errorf("%s: 60 MB of report keep %d MB", name, kept)
		}
		if tally := r.Tally(nil, false); Verdict(tally, 0, false) == NoFailures || !tally.Unreadable {
			t.Errorf("%s: the rest of the report was dropped without a word", name)
		}
	}
	// The texts of tests that have ended do not count.
	r := newReader("go")
	for i := range 1000 {
		fmt.Fprintf(r, `{"Action":"run","Package":"p","Test":"t%d"}`+"\n"+`{"Action":"output","Package":"p","Test":"t%d","Output":%q}`+"\n"+`{"Action":"pass","Package":"p","Test":"t%d"}`+"\n", i, i, long, i)
	}
	if tally := r.Tally(nil, false); tally.Unreadable || tally.Passed != 1000 {
		t.Errorf("a long report of good tests: %+v", tally)
	}
}

func text(kind, report string, code int, change func(*Outcome)) string {
	r := newReader(kind)
	_, _ = r.Write([]byte(report))
	o := Outcome{Code: code, Dir: "/w", Runner: "vitest", Scope: "tests related to 3 changed files (web)", TaskID: "x/task-3", Took: 3200 * time.Millisecond}
	o.Tally = r.Tally(nil, false)
	o.Result = Verdict(o.Tally, code, false)
	if change != nil {
		change(&o)
	}
	return o.Text()
}

func TestTextForGemini(t *testing.T) {
	want := `Check result: failures
1 of 3 tests failed, 1 skipped. vitest, tests related to 3 changed files (web).
1) f.test.js > bad
Error: expect(received).toBe(expected)
Full output: manage_task Action "output", TaskId "x/task-3".`
	if got := text("jest", jestMixed, 1, func(o *Outcome) { o.Output = []byte("x") }); got != want {
		t.Errorf("%s", got)
	}
	want = "Check result: no failures\n1 test passed, 3.2 s. go test, 2 of 24 packages. Others were not tested."
	if got := text("go", goPass, 0, func(o *Outcome) {
		o.Runner, o.Scope, o.Partial, o.Output = "go test", "2 of 24 packages", "Others were not tested.", []byte("x")
	}); got != want {
		t.Errorf("%s", got)
	}
	got := text("junit", pytestMixed, 1, nil)
	if strings.Contains(got, "the-name-of-the-mac") || !strings.Contains(got, "E   assert [1, 2] == [1, 3]") {
		t.Errorf("%s", got)
	}
	got = text("jest", "", 1, func(o *Outcome) { o.Output = []byte("vitest: not found\n") })
	if !strings.HasPrefix(got, "Check result: tests did not start\nvitest, tests related") || !strings.Contains(got, "vitest: not found") {
		t.Errorf("%s", got)
	}
	got = text("jest", "", -1, func(o *Outcome) { o.TimedOut, o.Result, o.Limit = true, Failures, 10*time.Minute })
	if !strings.Contains(got, "Stopped after 10 minutes. This runner reports only at the end, so it is not known which test hangs.") {
		t.Errorf("%s", got)
	}
}

func TestManyFailuresStayShort(t *testing.T) {
	var report strings.Builder
	for i := range 500 {
		out, _ := json.Marshal(fmt.Sprintf("start %d\n%send %d\n", i, strings.Repeat("some text of the test\n", 3000), i))
		fmt.Fprintf(&report, `{"Action":"output","Package":"a","Test":"T%d","Output":%s}`+"\n"+`{"Action":"fail","Package":"a","Test":"T%d"}`+"\n", i, out, i)
	}
	got := text("go", report.String(), 1, nil)
	if len(got) > maxFailuresText+3000 || !strings.Contains(got, "500 of 500 tests failed") || !strings.Contains(got, "T19") || strings.Count(got, "\nend ") < 5 {
		t.Errorf("%d bytes: %.300s ... %s", len(got), got, got[max(0, len(got)-300):])
	}
}

// The filter sees more text than the result shows, so half of a value cannot
// come through, and it never sees the server's own words.
func TestTheFilterSeesTheWholeTextOfAFailure(t *testing.T) {
	const secret = "s3cr3t-value"
	filter := func(b []byte, from, to int) string {
		if strings.Contains(string(b), "Check result") || strings.Contains(string(b), "Full output") {
			t.Errorf("the filter got a sentence of the server: %.80q", b)
		}
		// Like the filter of the server: it knows the whole value only.
		hidden := strings.ReplaceAll(string(b), secret, strings.Repeat("*", len(secret)))
		return hidden[from:to]
	}
	for shift := range 3 * len(secret) {
		// The value lies across the place where the kept text starts.
		body := strings.Repeat("a", 5000) + secret + strings.Repeat("b", keptText-len(secret)/2-shift) + "\n" + secret + "\n"
		out, _ := json.Marshal(body)
		report := `{"Action":"output","Package":"a","Test":"T","Output":` + string(out) + "}\n" + `{"Action":"fail","Package":"a","Test":"T"}` + "\n"
		got := text("go", report, 1, func(o *Outcome) { o.Hide, o.Output = filter, []byte(body) })
		for n := 4; n <= len(secret); n++ {
			if strings.Contains(got, secret[len(secret)-n:]) || strings.Contains(got, secret[:n]) {
				t.Fatalf("shift %d: a part of the value is shown", shift)
			}
		}
	}
}
