// Package check runs the project's own tests for the files that changed. It finds
// the test runner, reads its report, and remembers what was tested, so that
// "the tests passed" never means "no test ran".
package check

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Result is one of exactly five answers.
type Result string

const (
	NoFailures Result = "no failures"
	Failures   Result = "failures"
	NotStarted Result = "tests did not start"
	NoTests    Result = "no tests found"
	// Unknown is for a run without a failure that proves nothing. The text says why.
	Unknown Result = "not known"
)

// Failure is one test that failed, or one file that did not load.
type Failure struct {
	Where string
	Text  []byte
	// Context is how much of the start of Text is only for the filter for secret
	// values: the text was longer, and nothing recognizes the rest of a cut value.
	Context int
}

// Tally is what a test runner reported.
type Tally struct {
	Passed, Failed, Skipped int
	Failures                []Failure       // The first ones of Failed.
	Broken                  []Failure       // Files or packages that could not be loaded or built.
	Unit                    string          // What the numbers count. Empty: tests.
	Unreadable              bool            // The report is missing, cut, or wrong.
	NoTestsCode             bool            // This runner uses an error code when it finds no test, and it found none.
	Blind                   bool            // There is no report yet, because this runner writes it only at the end.
	Uncounted               bool            // The output has no number of tests that we know.
	Unended                 []string        // Tests that started and did not end.
	Files                   map[string]bool // The files that ran, when the report names them.
	OwnersCommand           bool            // The owner named this command, so its exit code counts without a number.
}

// Verdict needs proof for a pass: exit code 0, a complete report, at least one
// test that passed, and nothing that failed or did not load.
func Verdict(t Tally, code int, timedOut bool) Result {
	if t.Uncounted && (t.OwnersCommand || code != 0) {
		switch {
		case timedOut:
			return Failures
		case code == 0:
			return NoFailures
		case code == 126 || code == 127: // The shell did not find the program, or may not run it.
			return NotStarted
		}
		return Failures
	}
	tests := t.Passed + t.Failed
	ran := tests > 0 || len(t.Unended) > 0 || timedOut && t.Blind
	bad := timedOut || t.Failed > 0 || len(t.Broken) > 0 || t.Unreadable || code != 0 && !(t.NoTestsCode && tests == 0)
	switch {
	case bad && ran:
		return Failures
	case bad && code == 0 && len(t.Broken) == 0, len(t.Unended) > 0: // There is no report, or not all of it.
		return Unknown
	case bad:
		return NotStarted
	case t.Passed > 0:
		return NoFailures
	}
	return NoTests
}

const (
	maxFailures     = 10
	maxFailureText  = 1200
	maxFailuresText = 8000
	maxOutputText   = 2000
	tellCache       = 20 << 20
)

// Outcome is everything that the text for Gemini needs.
type Outcome struct {
	Result   Result
	Tally    Tally
	Code     int
	TimedOut bool
	Limit    time.Duration
	Took     time.Duration
	Dir      string // The folder of the project. It is left out of names.
	Runner   string // Such as "vitest".
	Scope    string // What was run, such as "tests related to 3 changed files (web)".
	Partial  string // For a pass that did not run everything: what is not proven.
	Output   []byte
	Left     string
	TaskID   string
	Hint     string // Why it probably did not start.
	Reason   string // Why no test ran. It takes the place of the numbers.
	Doubt    string // Why a run without a failure is no pass.
	Missed   string // The changed files that no test saw.
	Changed  string // For a pass: which tests changed before it.
	Others   string // What this check did not cover.
	Wrote    int64  // How many bytes the tests added to their cache.
	Hide     func(b []byte, from, to int) string
}

// Text is the result as Gemini reads it. Only the parts that come from the tests
// go through the filter for secret values, not the server's own sentences.
func (o Outcome) Text() string {
	if o.Reason != "" {
		return "Check result: " + string(o.Result) + "\n" + joinLines(o.Reason, o.Missed, o.Others)
	}
	lines := []string{"Check result: " + string(o.Result), o.summary()}
	showOutput := false
	switch o.Result {
	case Failures, NotStarted:
		shown := o.failures()
		lines = append(lines, shown...)
		showOutput = !slices.ContainsFunc(append(o.Tally.Broken[:len(o.Tally.Broken):len(o.Tally.Broken)], o.Tally.Failures...),
			func(f Failure) bool { return len(f.Text) > 0 })
		if o.Hint != "" {
			lines = append(lines, o.Hint)
		}
	case NoTests, Unknown:
		showOutput = o.Tally.Uncounted || o.Tally.Unreadable
		if o.Doubt != "" {
			lines = append(lines, o.Doubt)
		}
	case NoFailures:
		if o.Changed != "" {
			lines = append(lines, o.Changed)
		}
	}
	if len(o.Tally.Unended) > 0 {
		names := strings.ReplaceAll(list(o.Tally.Unended, 5), o.Dir+"/", "")
		lines = append(lines, "These tests started and never ended. Probably the code ended the process: "+o.hide([]byte(names), 0)+".")
	}
	if o.Missed != "" {
		lines = append(lines, o.Missed)
	}
	if showOutput {
		if text := o.outputEnd(); text != "" {
			lines = append(lines, "The end of the output:", text)
		}
	}
	if o.Left != "" {
		lines = append(lines, "The tests left programs running, and they were stopped: "+o.hide([]byte(o.Left), 0))
	}
	if o.Wrote >= tellCache {
		lines = append(lines, fmt.Sprintf("The tests wrote %d MB of cache to the disk.", o.Wrote>>20))
	}
	if o.Others != "" {
		lines = append(lines, o.Others)
	}
	if len(o.Output) > 0 && o.Result != NoFailures {
		lines = append(lines, fmt.Sprintf("Full output: manage_task Action \"output\", TaskId \"%s\".", o.TaskID))
	}
	return strings.Join(lines, "\n")
}

func joinLines(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(part string) bool { return part == "" }), "\n")
}

func (o Outcome) summary() string {
	t := o.Tally
	about := o.Runner
	if o.Scope != "" {
		about += ", " + o.Scope
	}
	skipped := ""
	if t.Skipped > 0 {
		skipped = fmt.Sprintf(", %d skipped", t.Skipped)
	}
	if o.TimedOut {
		text := fmt.Sprintf("Stopped after %s. ", minutes(o.Limit))
		switch {
		case t.Blind:
			return text + "This runner reports only at the end, so it is not known which test hangs. " + about + "."
		case t.Uncounted:
			return text + about + "."
		}
		return text + fmt.Sprintf("%s had passed. %s.", t.count(t.Passed), about)
	}
	switch o.Result {
	case NoFailures, Unknown:
		if t.Unreadable {
			return fmt.Sprintf("%s ended with code %d, but the report of the test runner is missing or not complete.", about, o.Code)
		}
		if t.Uncounted {
			return fmt.Sprintf("The owner's command ended with code 0. It printed no number of tests that the server knows, so it is not known how many ran. %s.", about)
		}
		text := fmt.Sprintf("%s passed%s, %.1f s. %s.", t.count(t.Passed), skipped, o.Took.Seconds(), about)
		if o.Partial != "" {
			text += " " + o.Partial
		}
		return text
	case NoTests:
		switch {
		case t.Uncounted:
			return fmt.Sprintf("The command ended with code %d but printed no number of tests. %s.", o.Code, about)
		case t.Skipped > 0:
			return fmt.Sprintf("All %s are skipped. %s.", t.count(t.Skipped), about)
		}
		return fmt.Sprintf("The test runner found no test. %s.", about)
	case NotStarted:
		if t.Unreadable {
			return fmt.Sprintf("%s ended with code %d and without a complete report of a test.", about, o.Code)
		}
		return fmt.Sprintf("%s ended with code %d before a test ran.", about, o.Code)
	}
	switch {
	case t.Uncounted && t.OwnersCommand:
		return fmt.Sprintf("The command ended with code %d. %s.", o.Code, about)
	case t.Uncounted:
		return fmt.Sprintf("The command ended with code %d and printed no number of tests that the server knows, so it is not known whether a test ran. %s.", o.Code, about)
	case t.Failed > 0:
		return fmt.Sprintf("%d of %s failed%s. %s.", t.Failed, t.count(t.Passed+t.Failed), skipped, about)
	case len(t.Broken) > 0:
		return fmt.Sprintf("%d of the test files or packages did not load or build. %s passed%s. %s.", len(t.Broken), t.count(t.Passed), skipped, about)
	case t.Unreadable:
		return fmt.Sprintf("%s passed, but the report of the test runner is not complete, so this is no pass. It ended with code %d. %s.", t.count(t.Passed), o.Code, about)
	}
	return fmt.Sprintf("%s passed%s, but the test runner ended with code %d. %s.", t.count(t.Passed), skipped, o.Code, about)
}

func (t Tally) count(n int) string {
	unit := t.Unit
	if unit == "" {
		unit = "test"
	}
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

func minutes(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%.0f seconds", d.Seconds())
	}
	return fmt.Sprintf("%.0f minutes", d.Minutes())
}

// failures lists what did not load first, because it often explains the rest.
func (o Outcome) failures() []string {
	var lines, names []string
	size := 0
	for i, f := range append(o.Tally.Broken[:len(o.Tally.Broken):len(o.Tally.Broken)], o.Tally.Failures...) {
		name := clip(o.hide([]byte(strings.TrimPrefix(f.Where, o.Dir+"/")), 0), 300)
		if i >= maxFailures || size > maxFailuresText {
			if names = append(names, name); len(names) > 20 {
				break
			}
			continue
		}
		text := name
		if body := middleCut(withoutNoise(o.hide(f.Text, f.Context)), maxFailureText); body != "" {
			text += "\n" + body
		}
		lines = append(lines, fmt.Sprintf("%d) %s", len(lines)+1, text))
		size += len(text)
	}
	if more := len(o.Tally.Broken) + max(o.Tally.Failed, len(o.Tally.Failures)) - len(lines); more > 0 && len(names) > 0 {
		lines = append(lines, fmt.Sprintf("and %d more: %s", more, clip(strings.Join(names, ", "), 1000)))
	}
	return lines
}

func (o Outcome) outputEnd() string {
	text := strings.TrimSpace(o.hide(o.Output, 0))
	if len(text) <= maxOutputText {
		return text
	}
	text = text[len(text)-maxOutputText:]
	if cut := strings.IndexByte(text, '\n') + 1; cut > 0 && cut < len(text)/2 {
		return text[cut:]
	}
	return "..." + strings.ToValidUTF8(text, "")
}

// hide returns the text after byte from without secret values.
func (o Outcome) hide(b []byte, from int) string {
	if o.Hide == nil {
		return strings.ToValidUTF8(string(b[from:]), "\uFFFD")
	}
	return strings.ToValidUTF8(o.Hide(b, from, len(b)), "\uFFFD")
}

var (
	colors = regexp.MustCompile("\x1b\\[[0-9;]*[A-Za-z]")
	// noise is a line of a stack that shows code of the runner and not of the project.
	noise = regexp.MustCompile(`(?m)^\s+at .*(?:node_modules|node:|<anonymous>).*\n?`)
)

func withoutNoise(text string) string {
	return strings.Trim(noise.ReplaceAllString(colors.ReplaceAllString(text, "")+"\n", ""), "\r\n")
}

// middleCut keeps both ends: some runners print the reason first, others last.
func middleCut(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return strings.ToValidUTF8(text[:limit/2], "") + "\n...\n" + strings.ToValidUTF8(text[len(text)-limit/2:], "")
}

func clip(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit] + "..."
}
