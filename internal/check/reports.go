package check

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	maxReport = 16 << 20 // A report that is read as a whole.
	maxLine   = 1 << 20  // One line of a report that is read line by line.
	// keptText is how much text of one test is kept. contextText of it is only
	// for the filter for secret values when the text was longer.
	keptText    = 16 << 10
	contextText = 8 << 10
	maxKept     = 50 // How many failures keep their text.
)

// Reader takes the report of one run and makes the numbers from it.
type Reader interface {
	io.Writer
	// Tally is called once, after the last Write. output is what the runner
	// printed besides its report.
	Tally(output []byte, timedOut bool) Tally
}

func newReader(kind string) Reader {
	switch kind {
	case "go":
		return &goReport{texts: map[string][]byte{}, running: map[string]bool{}, failed: map[string]bool{}}
	case "node":
		return &nodeReport{stderr: map[string][]byte{}, running: map[string]nodeEvent{}}
	case "jest":
		return &wholeReport{parse: readJest}
	case "junit":
		return &wholeReport{parse: readJUnit}
	case "unittest":
		return &wholeReport{parse: readUnittest}
	}
	return textReport{}
}

// lines gives complete lines to each. A line over maxLine is dropped.
type lines struct {
	bad  bool // A line was too long, or each did not understand it.
	rest []byte
	skip bool
	kept int // Bytes of all texts and names that the reader keeps.
}

// keep counts what a reader keeps. The report comes from the sandbox, and it must
// not fill the memory of the server. Above the limit the reader stops.
func (l *lines) keep(bytes int) bool {
	l.kept += bytes
	return l.kept <= maxReport
}

func (l *lines) write(p []byte, each func([]byte) bool) {
	for {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			if l.rest = append(l.rest, p...); len(l.rest) > maxLine {
				l.rest, l.skip, l.bad = nil, true, true
			}
			return
		}
		l.rest = append(l.rest, p[:i]...)
		if line := bytes.TrimSpace(l.rest); !l.skip && len(line) > 0 && (len(line) > maxLine || !each(line)) {
			l.bad = true
		}
		l.rest, l.skip, p = l.rest[:0], false, p[i+1:]
	}
}

// addText keeps the end of a text. It drops the start only now and then, because
// a test can print many thousand lines. A text that lost its start is longer than
// keptText, so that failure can see it.
func addText(text []byte, more string) []byte {
	if text = append(text, more...); len(text) > 2*keptText {
		text = append(text[:0], text[len(text)-keptText-1:]...)
	}
	return text
}

func (t *Tally) fail(where string, text []byte) {
	t.Failed++
	if len(t.Failures) < 2*maxKept {
		t.Failures = append(t.Failures, failure(where, text, len(t.Failures)))
	}
}

func (t *Tally) broken(where string, text []byte) {
	t.Broken = append(t.Broken, failure(where, text, len(t.Broken)))
}

func (t *Tally) ranFile(name string) {
	if t.Files == nil {
		t.Files = map[string]bool{}
	}
	t.Files[name] = true
}

func failure(where string, text []byte, before int) Failure {
	f := Failure{Where: where}
	if before >= maxKept {
		return f
	}
	if len(text) > keptText {
		text = text[len(text)-keptText:]
		f.Context = contextText
		if end := bytes.IndexByte(text[f.Context:], '\n') + 1; end > 0 && end < keptText/4 {
			f.Context += end
		}
	}
	f.Text = bytes.Clone(text)
	return f
}

const hangs = "This test did not end before the time limit."

// goReport reads "go test -json".
type goReport struct {
	lines
	t       Tally
	texts   map[string][]byte
	running map[string]bool // Tests that have started and not ended.
	failed  map[string]bool // Packages with a failed test.
}

func (g *goReport) Write(p []byte) (int, error) { g.write(p, g.line); return len(p), nil }

func (g *goReport) line(raw []byte) bool {
	if g.kept > maxReport {
		g.texts, g.running = nil, nil
		return false
	}
	var e struct{ Action, Package, Test, Output, ImportPath, FailedBuild string }
	if json.Unmarshal(raw, &e) != nil {
		return false
	}
	pkg := e.Package + e.ImportPath
	key := pkg + "\x00" + e.Test
	switch e.Action {
	case "output", "build-output":
		if !strings.HasPrefix(e.Output, "=== ") {
			old := g.texts[key]
			g.texts[key] = addText(old, e.Output)
			return g.keep(cap(g.texts[key]) - cap(old) + newKey(len(old) == 0, key))
		}
		return true
	case "run":
		g.running[key] = true
		return g.keep(newKey(true, key))
	case "pass", "skip", "fail", "build-fail":
	default:
		return true
	}
	text, where := g.texts[key], strings.TrimSpace(pkg+" "+e.Test)
	if text != nil {
		g.keep(-cap(text) - newKey(true, key))
	}
	if g.running[key] {
		g.keep(-newKey(true, key))
	}
	delete(g.texts, key)
	delete(g.running, key)
	if e.Action != "pass" && e.Action != "skip" && !g.keep(newKey(true, where)) { // The names of failures stay.
		return false
	}
	switch {
	case e.Action == "build-fail":
		g.t.broken(where, text)
	case e.Test == "" && e.Action == "fail" && e.FailedBuild == "" && !g.failed[pkg]: // For example a crash in TestMain.
		g.t.broken(where, text)
	case e.Test == "":
	case e.Action == "pass":
		g.t.Passed++
	case e.Action == "skip":
		g.t.Skipped++
	default:
		g.failed[pkg] = true
		g.t.fail(where, text)
	}
	return true
}

func (g *goReport) Tally(_ []byte, timedOut bool) Tally {
	g.t.Unreadable = g.bad || len(g.rest) > 0
	if timedOut {
		g.t.Unreadable = false // It was cut because we stopped it.
		for key := range g.running {
			pkg, test, _ := strings.Cut(key, "\x00")
			if !hasOther(g.running, key+"/") {
				g.t.fail(pkg+" "+test, append(slices.Clone(g.texts[key]), hangs...))
			}
		}
		slices.SortStableFunc(g.t.Failures, func(a, b Failure) int { return strings.Compare(a.Where, b.Where) })
	}
	return g.t
}

// newKey is about what a new entry in a map needs.
func newKey(is bool, key string) int {
	if !is {
		return 0
	}
	return len(key) + 100
}

func hasOther(running map[string]bool, prefix string) bool {
	for key := range running {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// nodeReporter makes "node --test" write one JSON object for each event, and a
// last line that proves that the report is complete. It writes to file 3 itself:
// what a preloaded file prints goes to the same place as the text of a reporter.
const nodeReporter = `import{writeSync}from'node:fs';const w=o=>{for(let b=Buffer.from(JSON.stringify(o)+'\n'),n=0;n<b.length;)try{n+=writeSync(3,b,n)}catch(e){if(e.code!='EAGAIN')throw e}};export default async function*(s){for await(const{type:t,data:d}of s)if(/^test:(dequeue|pass|fail|stderr)$/.test(t)){const e=d.details?.error;w({t:t.slice(5),n:d.name,f:d.file,l:d.line,d:d.nesting,k:d.details?.type,s:d.skip!==undefined||d.todo!==undefined,m:t=='test:stderr'?d.message:e&&String(e.cause?.stack??e.cause??e.message)})}w({t:'end'})}`

type nodeEvent struct {
	T, N, F, K, M string
	L, D          int
	S             bool
}

type nodeReport struct {
	lines
	t       Tally
	ended   bool
	stderr  map[string][]byte // By the name of the file.
	running map[string]nodeEvent
}

func (r *nodeReport) Write(p []byte) (int, error) { r.write(p, r.line); return len(p), nil }

// isFile is true for the entry that node makes for each file. A file without a
// test, and one that calls process.exit(0), count as one passed test there.
func (e nodeEvent) isFile() bool { return e.F != "" && (e.N == e.F || strings.HasSuffix(e.F, "/"+e.N)) }

func (e nodeEvent) where() string { return fmt.Sprintf("%s:%d %s", e.F, e.L, e.N) }

func (r *nodeReport) line(raw []byte) bool {
	if r.kept > maxReport {
		r.stderr, r.running = nil, nil
		return false
	}
	var e nodeEvent
	if json.Unmarshal(raw, &e) != nil {
		return false
	}
	key := fmt.Sprint(e.F, "\x00", e.L, "\x00", e.D, "\x00", e.N)
	if e.F != "" && e.T != "stderr" && !r.t.Files[e.F] {
		r.t.ranFile(e.F)
		if !r.keep(newKey(true, e.F)) {
			return false
		}
	}
	switch e.T {
	case "end":
		r.ended = true
		return true
	case "stderr":
		name := path.Base(e.F)
		old := r.stderr[name]
		r.stderr[name] = addText(old, e.M)
		return r.keep(cap(r.stderr[name]) - cap(old) + newKey(len(old) == 0, name))
	case "dequeue":
		r.running[key] = e
		return r.keep(newKey(true, key))
	}
	if _, was := r.running[key]; was {
		r.keep(-newKey(true, key))
	}
	delete(r.running, key)
	if e.T == "fail" && !r.keep(newKey(true, e.N)) {
		return false
	}
	switch {
	case e.isFile() && e.T == "fail":
		r.t.broken(e.N, r.stderr[path.Base(e.F)])
	case e.isFile(), e.K == "suite":
	case e.S:
		r.t.Skipped++
	case e.T == "pass":
		r.t.Passed++
	default:
		r.t.fail(e.where(), []byte(e.M))
	}
	return true
}

func (r *nodeReport) Tally(_ []byte, timedOut bool) Tally {
	r.t.Unreadable = r.bad || !r.ended && !timedOut
	if !timedOut {
		for _, e := range r.running {
			if !e.isFile() {
				r.t.Unended = append(r.t.Unended, e.where())
			}
		}
		slices.Sort(r.t.Unended)
	} else {
		var hanging []Failure
		for _, e := range r.running {
			inner := false
			for _, other := range r.running {
				inner = inner || other.F == e.F && (e.isFile() && !other.isFile() || !e.isFile() && !other.isFile() && other.D > e.D)
			}
			if !inner {
				hanging = append(hanging, Failure{Where: e.where(), Text: []byte(hangs)})
			}
		}
		slices.SortFunc(hanging, func(a, b Failure) int { return strings.Compare(a.Where, b.Where) })
		r.t.Failed += len(hanging)
		r.t.Failures = append(r.t.Failures, hanging...)
	}
	return r.t
}

// wholeReport keeps a report that can only be read as a whole.
type wholeReport struct {
	bytes.Buffer
	over  bool
	parse func([]byte) Tally
}

func (w *wholeReport) Write(p []byte) (int, error) {
	if w.over = w.over || w.Len()+len(p) > maxReport; w.over {
		return len(p), nil
	}
	return w.Buffer.Write(p)
}

func (w *wholeReport) Tally([]byte, bool) Tally {
	switch {
	case w.over:
		return Tally{Unreadable: true}
	case w.Len() == 0:
		return Tally{Blind: true, Unreadable: true}
	}
	return w.parse(w.Bytes())
}

// readJest reads the JSON of jest. vitest writes the same format.
func readJest(raw []byte) (t Tally) {
	var r struct {
		TestResults []struct {
			Name, Message, Status string
			AssertionResults      []struct {
				FullName, Status string
				FailureMessages  []string
			}
		}
	}
	if json.Unmarshal(raw, &r) != nil || r.TestResults == nil {
		return Tally{Unreadable: true}
	}
	for _, file := range r.TestResults {
		t.ranFile(file.Name)
		failed := t.Failed
		for _, a := range file.AssertionResults {
			switch a.Status {
			case "passed":
				t.Passed++
			case "failed":
				t.fail(file.Name+" > "+a.FullName, []byte(strings.Join(a.FailureMessages, "\n")))
			default:
				t.Skipped++
			}
		}
		empty := strings.Contains(file.Message, "must contain at least one test") || strings.Contains(file.Message, "No test suite found")
		switch {
		case len(file.AssertionResults) == 0 && empty:
			t.NoTestsCode = true
		case len(file.AssertionResults) == 0 && file.Status != "passed" && file.Status != "skipped",
			file.Status == "failed" && t.Failed == failed: // For example an error in afterAll.
			t.broken(file.Name, []byte(file.Message))
		}
	}
	return t
}

// readJUnit reads the report of pytest. It never uses the attribute hostname,
// which holds the name of the owner's computer.
func readJUnit(raw []byte) (t Tally) {
	type text struct {
		Message string `xml:"message,attr"`
		Body    string `xml:",chardata"`
	}
	type testcase struct {
		Class   string `xml:"classname,attr"`
		Name    string `xml:"name,attr"`
		Failure *text  `xml:"failure"`
		Error   *text  `xml:"error"`
		Skipped *text  `xml:"skipped"`
	}
	words := func(e *text) []byte {
		if strings.TrimSpace(e.Body) == "" {
			return []byte(e.Message)
		}
		return []byte(e.Body)
	}
	d := xml.NewDecoder(bytes.NewReader(raw))
	for {
		token, err := d.Token()
		if err != nil { // io.EOF only when every element was closed.
			t.Unreadable = err != io.EOF
			t.NoTestsCode = err == io.EOF && t.Passed+t.Failed+t.Skipped+len(t.Broken) == 0
			return t
		}
		start, ok := token.(xml.StartElement)
		if !ok || start.Name.Local != "testcase" {
			continue
		}
		var c testcase
		if d.DecodeElement(&c, &start) != nil {
			t.Unreadable = true
			return t
		}
		where := strings.TrimPrefix(c.Class+"."+c.Name, ".")
		switch {
		case c.Failure != nil:
			t.fail(where, words(c.Failure))
		case c.Error != nil && c.Class == "": // A file that could not be loaded.
			t.broken(where, words(c.Error))
		case c.Error != nil:
			t.fail(where, words(c.Error))
		case c.Skipped != nil:
			t.Skipped++
		default:
			t.Passed++
		}
	}
}

// unittestRunner is "python -m unittest" with a report at its end. The numbers that
// unittest prints cannot be trusted: it counts a skipped class as a test, and a
// test can print the numbers of a run of its own. It has no single quote.
const unittestRunner = `import json,os,sys,unittest
class R(unittest.TextTestResult):
 ok=0
 def addSuccess(s,t):super().addSuccess(t);s.ok+=1
class T(unittest.TextTestRunner):
 resultclass=R
 def run(s,t):
  r=super().run(t)
  bad=[(t.id(),e[-20000:])for t,e in r.failures+r.errors]+[(t.id(),"It passed, but it is marked as a test that fails.")for t in r.unexpectedSuccesses]
  os.set_blocking(3,True)
  with open(3,"w",closefd=False)as f:json.dump({"ok":r.ok,"skipped":len(r.skipped)+len(r.expectedFailures),"failed":bad},f)
  return r
sys.path[0]=os.getcwd()
unittest.main(module=None,testRunner=T)`

func readUnittest(raw []byte) (t Tally) {
	var r struct {
		OK      *int
		Skipped int
		Failed  [][2]string // The name and the text.
	}
	if json.Unmarshal(raw, &r) != nil || r.OK == nil {
		return Tally{Unreadable: true}
	}
	t.Passed, t.Skipped = *r.OK, r.Skipped
	for _, f := range r.Failed {
		if name, broken := strings.CutPrefix(f[0], "unittest.loader._FailedTest."); broken {
			t.broken(name, []byte(f[1]))
		} else {
			t.fail(f[0], []byte(f[1]))
		}
	}
	t.NoTestsCode = t.Passed+t.Failed+len(t.Broken) == 0
	return t
}

// textReport is for a command that we did not make: the numbers come from the
// lines that known runners print at their end.
type textReport struct{}

func (textReport) Write(p []byte) (int, error) { return len(p), nil }

func (textReport) Tally(output []byte, timedOut bool) Tally {
	t := counts(output)
	t.Blind = timedOut
	return t
}

// Only patterns that were tested with real output of the runner.
var (
	passCounts = []*regexp.Regexp{
		regexp.MustCompile(`(?m)^\s*Tests:? .*?(\d+) passed`),                     // jest, vitest
		regexp.MustCompile(`(?m)^[= ]*(?:\d+ \w+, )*(\d+) passed\b.* in [\d.]+s`), // pytest
		regexp.MustCompile(`(?m)^(?:ℹ|#) pass (\d+)`),                             // node --test
	}
	failCounts = []*regexp.Regexp{
		regexp.MustCompile(`(?m)^\s*Tests:? .*?(\d+) failed`),
		regexp.MustCompile(`(?m)^[= ]*(?:\d+ \w+, )*(\d+) failed\b.* in [\d.]+s`),
		regexp.MustCompile(`(?m)^[= ]*(?:\d+ \w+, )*(\d+) errors?\b.* in [\d.]+s`),
		regexp.MustCompile(`(?m)^(?:ℹ|#) fail (\d+)`),
	}
	skipCounts = []*regexp.Regexp{
		regexp.MustCompile(`(?m)^\s*Tests:? .*?(\d+) (?:skipped|todo)`),
		regexp.MustCompile(`(?m)^[= ]*(?:\d+ \w+, )*(\d+) skipped\b.* in [\d.]+s`),
		regexp.MustCompile(`(?m)^(?:ℹ|#) skipped (\d+)`),
	}
	unittestRan    = regexp.MustCompile(`(?m)^Ran (\d+) tests? in [\d.]+s`)
	unittestEnd    = regexp.MustCompile(`(?m)^(?:OK|FAILED) \((.*)\)\s*$`)
	unittestPart   = regexp.MustCompile(`(?:^|, )(failures|errors|unexpected successes|skipped|expected failures)=(\d+)`)
	unittestBroken = regexp.MustCompile(`(?m)^ERROR: .*unittest\.loader\._FailedTest.*$`)
	goPassed       = regexp.MustCompile(`(?m)^ok  \t\S+\t(?:\(cached\)|[\d.]+s).*$`)
	goFailed       = regexp.MustCompile(`(?m)^FAIL\t\S+\t[\d.]+s$`)
	goBroken       = regexp.MustCompile(`(?m)^FAIL\t\S+ \[(?:build|setup) failed\]$`)
	// nodeFile is the entry that node makes for each file. See isFile.
	nodeFile = regexp.MustCompile(`(?m)^(?:✔|ok \d+ -) \S+\.[cm]?[jt]sx?(?: \([\d.]+ms\))?\s*$`)
	noTests  = regexp.MustCompile(`(?m)^(?:NO TESTS RAN|[= ]*no tests ran in .*|No tests? (?:files )?found, exiting with code 1|\?   \t\S+\t\[no test files\])`)
)

func sum(text []byte, list []*regexp.Regexp) (n int, found bool) {
	for _, re := range list {
		for _, m := range re.FindAllSubmatch(text, -1) {
			k, _ := strconv.Atoi(string(m[1]))
			n, found = n+k, true
		}
	}
	return n, found
}

func counts(out []byte) (t Tally) {
	out = colors.ReplaceAll(out, nil)
	var passed, failed, skipped bool
	t.Passed, passed = sum(out, passCounts)
	if n, node := sum(out, passCounts[2:]); node {
		t.Passed -= min(n, len(nodeFile.FindAll(out, -1)))
	}
	t.Failed, failed = sum(out, failCounts)
	t.Skipped, skipped = sum(out, skipCounts)
	known := passed || failed || skipped
	if ran, ok := sum(out, []*regexp.Regexp{unittestRan}); ok {
		known = true
		bad, left := 0, 0
		for _, end := range unittestEnd.FindAllSubmatch(out, -1) {
			for _, part := range unittestPart.FindAllSubmatch(end[1], -1) {
				n, _ := strconv.Atoi(string(part[2]))
				switch string(part[1]) {
				case "skipped", "expected failures":
					left += n
				default:
					bad += n
				}
			}
		}
		files := unittestBroken.FindAll(out, -1) // Each one counts as a test with an error.
		for _, line := range files {
			t.broken(string(line), nil)
		}
		t.Passed += max(0, ran-left-bad)
		t.Failed += max(0, bad-len(files))
		t.Skipped += left
	}
	// The text of "go test" counts packages.
	packages := 0
	for _, m := range goPassed.FindAllSubmatch(out, -1) {
		if known = true; !bytes.Contains(m[0], []byte("[no tests to run]")) {
			packages++
		}
	}
	bad := len(goFailed.FindAll(out, -1))
	for _, line := range goBroken.FindAll(out, -1) {
		t.broken(string(line), nil)
	}
	if packages+bad+len(t.Broken) > 0 {
		known = true
	}
	if packages+bad > 0 && t.Passed+t.Failed == 0 {
		t.Unit = "package"
	}
	t.Passed += packages
	t.Failed += bad
	t.NoTestsCode = noTests.Match(out)
	t.Uncounted = !known && !t.NoTestsCode
	return t
}
