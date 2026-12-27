package web

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/runtime"
)

// usagePage opens the console with this call log and returns its section "Use of
// each tool": the text of each line and of each cell, with | between the cells.
func usagePage(t *testing.T, rt *runtime.Runtime) string {
	t.Helper()
	c := newConsole(t, rt, nil)
	c.signIn(password, nil)
	_, page := c.do(http.MethodGet, "/web", nil, nil)
	_, section, found := strings.Cut(page, "<h2>Use of each tool</h2>")
	section, _, end := strings.Cut(section, "<h2>Call log</h2>")
	if !found || !end {
		t.Fatalf("no section above the call log:\n%s", page)
	}
	section = regexp.MustCompile("</t[dh]><t[dh]>").ReplaceAllString(section, " | ")
	return strings.TrimSpace(regexp.MustCompile("(<[^>]*>)+").ReplaceAllString(section, "\n"))
}

// callLog writes a log. A row is its end in seconds after the start, the tool, ms, and bytes.
func callLog(t *testing.T, start time.Time, rows ...string) (*runtime.Runtime, string) {
	t.Helper()
	text := ""
	for _, row := range rows {
		var end, ms float64
		var tool string
		var bytes int
		if n, _ := fmt.Sscan(row, &end, &tool, &ms, &bytes); n != 4 {
			text += row + "\n"
			continue
		}
		at := start.Add(time.Duration(end * float64(time.Second))).Format("2006-01-02T15:04:05.000Z07:00")
		text += fmt.Sprintf(`{"ts":%q,"session":"s","tool":%q,"args":"{}","output":"\"ms\":1","isError":%t,"ms":%v,"bytes":%d}`+"\n", at, strings.TrimPrefix(tool, "!"), tool[0] == '!', ms, bytes)
	}
	log := filepath.Join(t.TempDir(), "audit.jsonl")
	if err := os.WriteFile(log, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := runtime.New(1000, t.TempDir())
	rt.SetAuditLog(log)
	return rt, log
}

func TestUseOfEachTool(t *testing.T) {
	start := time.Now().Add(-time.Hour).Truncate(time.Second)
	old := start.Add(-8 * 24 * time.Hour).Format(time.RFC3339)
	rt, log := callLog(t, start,
		// Step 1: a fast call during a slow one, and one 2 s after the end of the slow one.
		"1 read_file 500 2048",
		"10 run_command 10000 100",
		"12.2 !read_file 200 1024",
		// Step 2, 5 s later. The next call begins exactly 3 s after its end and belongs to it.
		"17.7 grep_search 500 3145728",
		"20.7 read_file 0 0",
		// Step 3: the owner was away for more than 2 minutes.
		"200 <b>fly</b> 250 60",
		"200.1 list_skills 50 40",
		// These do not count: too old, an inner call, a row of an old version, and broken lines.
		`{"ts":"`+old+`","session":"s","tool":"read_file","args":"{}","output":"","isError":false,"ms":5,"bytes":5}`,
		`{"ts":"`+start.Format(time.RFC3339)+`","session":"s","tool":"read_file","args":"{}","output":"","isError":false}`,
		`{"ts":"yesterday","tool":"read_file","ms":5,"bytes":5}`, `{"ts":"20`, `"ms":`, "", strings.Repeat("x", 100_000),
	)
	want := `Rows since ` + start.Format("2006-01-02") + `.
7 calls in about 3 steps. The server worked 11.0 s. Between the steps Gemini took about 5.0 s.
Tool | Calls | Failed | Time in total | Longest call | Size of the answers | Share of the size
grep_search | 1 | 0 | 500.0 ms | 500.0 ms | 3.0 MB | 99.9%
read_file | 3 | 1 | 700.0 ms | 500.0 ms | 3.0 KB | 0.1%
other names | 2 | 0 | 300.0 ms | 250.0 ms | 0.1 KB | 0.0%
run_command | 1 | 0 | 10.0 s | 10.0 s | 0.1 KB | 0.0%`
	lines := regexp.MustCompile(`\n+`)
	if got := lines.ReplaceAllString(usagePage(t, rt), "\n"); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	// The log was full, and a new one began: the rows of both count.
	if err := os.Rename(log, log+".1"); err != nil {
		t.Fatal(err)
	}
	rt.RecordClientCall("s", "read_file", "{}", "x", false, time.Second, 1024)
	if got := usagePage(t, rt); !strings.Contains(got, "8 calls in about 4 steps.") || !strings.Contains(got, "read_file | 4 | 1 | 1.7 s | 1.0 s | 4.0 KB") {
		t.Errorf("with two files:\n%s", got)
	}
}

func TestUseOfEachToolWithoutRows(t *testing.T) {
	off := runtime.New(1000, t.TempDir())
	if got := usagePage(t, off); got != "The call log is off, so nothing is counted." {
		t.Errorf("off: %s", got)
	}
	const none = "No measured call in the last 7 days."
	off.SetAuditLog(filepath.Join(t.TempDir(), "none.jsonl"))
	if got := usagePage(t, off); got != none {
		t.Errorf("no file: %s", got)
	}
	old, _ := callLog(t, time.Now(), `{"ts":"`+time.Now().Format(time.RFC3339)+`","session":"s","tool":"read_file","args":"{}","output":"x","isError":false}`)
	if got := usagePage(t, old); got != none {
		t.Errorf("the log of an old version: %s", got)
	}
}

// The client chooses the name of the tool.
func TestTheConsoleEscapesTheNameOfATool(t *testing.T) {
	rt, _ := callLog(t, time.Now())
	rt.RecordClientCall("s", "<script>alert(1)</script>", "{}", "unknown tool", true, time.Millisecond, 12)
	c := newConsole(t, rt, nil)
	c.signIn(password, nil)
	_, page := c.do(http.MethodGet, "/web", nil, nil)
	if strings.Contains(page, "<script") || !strings.Contains(page, "&lt;script&gt;alert(1)") || !strings.Contains(page, "<td>other names</td><td>1</td><td>1</td>") {
		t.Errorf("the page:\n%s", page)
	}
}

func TestOneCallIsNotOneCalls(t *testing.T) {
	start := time.Now().Add(-time.Hour)
	for want, rows := range map[string][]string{
		"1 call in about 1 step. ":   {"1 check 500 10"},
		"2 calls in about 1 step. ":  {"1 check 500 10", "2 check 500 10"},
		"2 calls in about 2 steps. ": {"1 check 500 10", "9 check 500 10"},
	} {
		if rt, _ := callLog(t, start, rows...); !strings.Contains(usagePage(t, rt), want) {
			t.Errorf("no %q in\n%s", want, usagePage(t, rt))
		}
	}
}
