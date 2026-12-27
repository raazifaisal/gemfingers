//go:build unix

package runtime

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"gemfingers/internal/config"
)

func show(b []byte, from, to int) string { return string(b[from:to]) }

func mustPage(t *testing.T, l *outLog, want OutputPage) string {
	t.Helper()
	text, err := l.page(want, show)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func numbered(l *outLog, from, to int) {
	var b bytes.Buffer
	for n := from; n <= to; n++ {
		fmt.Fprintf(&b, "line %d %s\n", n, strings.Repeat("y", 90))
		if b.Len() > 30_000 || n == to {
			l.write(b.Bytes())
			b.Reset()
		}
	}
}

// F: the middle of a long output can be read and searched after the command has
// ended, and the text that says so names the task.
func TestTheMiddleOfALongOutputCanBeReadLater(t *testing.T) {
	rt := newTestRuntime(t, 10_000)
	text := mustRunFor(t, rt, "seq 200001 250000", CommandOptions{WaitMs: 5000})
	if !strings.Contains(text, `manage_task Action "output", TaskId "s1/task-1"`) {
		t.Fatalf("the cut must say how to read the rest: %q", text[4000:4400])
	}
	s := rt.Session("s1")
	for _, c := range []struct {
		want OutputPage
		has  []string
		not  string
	}{
		{OutputPage{StartLine: 25000, EndLine: 25001}, []string{"\n25000: 225000\n25001: 225001"}, "25002"},
		{OutputPage{Query: "231415"}, []string{"\n31415: 231415"}, "231416"},
		{OutputPage{StartLine: 49_999}, []string{"49999: 249999\n50000: 250000"}, "more"},
		{OutputPage{}, []string{"50000 lines, 350000 bytes", "\n1: 200001\n", "400: 200400\n<49600 more; continue with StartLine 401>"}, "200401"},
		{OutputPage{Query: "nothing like this"}, []string{"No line contains this text."}, "1: "},
		{OutputPage{StartLine: 60_000}, []string{"There is no such line."}, "1: "},
	} {
		got, err := TaskOutput(rt, s, "s1/task-1", c.want)
		if err != nil {
			t.Fatal(err)
		}
		for _, has := range c.has {
			if !strings.Contains(got, has) {
				t.Errorf("%+v: no %q in %.200q", c.want, has, got)
			}
		}
		if strings.Contains(got, c.not) {
			t.Errorf("%+v shows %q: %.200q", c.want, c.not, got)
		}
	}
	for _, bad := range []OutputPage{{StartLine: 5, EndLine: 2}, {StartLine: -1}} {
		if _, err := TaskOutput(rt, s, "s1/task-1", bad); err == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
	// A short output is complete in the result, so nothing of it stays.
	if text := mustRunFor(t, rt, "echo short", CommandOptions{WaitMs: 5000}); strings.Contains(text, "manage_task") {
		t.Fatal(text)
	}
	if n := len(rt.outputs.logs); n != 1 {
		t.Fatalf("%d outputs are kept, want 1", n)
	}
}

func TestOnlyTheSameClientReadsAnOutput(t *testing.T) {
	rt := newTestRuntime(t, 10_000)
	mustRunFor(t, rt, "seq 100001 150000", CommandOptions{WaitMs: 5000})
	for _, id := range []string{"s1/task-1", "task-1"} {
		if text, err := TaskOutput(rt, rt.Session("s2"), id, OutputPage{}); err == nil {
			t.Fatalf("another client read %q", text[:50])
		}
	}
}

// 20 MB: the first 1 MB and the last 7 MB stay, and the line numbers are right on
// both sides of the gap.
func TestAGapKeepsTheLineNumbers(t *testing.T) {
	var s outStore
	l := s.open()
	const n = 200_000
	numbered(l, 1, n)
	if len(l.chunks) != maxChunks || s.used != maxChunks {
		t.Fatalf("%d chunks, %d used", len(l.chunks), s.used)
	}
	text := mustPage(t, l, OutputPage{Query: "0"})
	if !strings.Contains(text, "\n10: line 10 y") {
		t.Fatal(text[:300])
	}
	copied := l.copy()
	first, last := copied.parts[0], copied.parts[1]
	if len(first.text) < 1<<20-200 || len(last.text) < 7<<20-chunkBytes-200 {
		t.Fatalf("only %d and %d bytes are left", len(first.text), len(last.text))
	}
	for _, part := range copied.parts {
		if want := fmt.Sprintf("line %d ", part.first); !strings.HasPrefix(string(part.text), want) {
			t.Fatalf("part %d starts with %.40q", part.first, part.text)
		}
		if part.text[len(part.text)-1] != '\n' {
			t.Fatal("a part ends inside a line")
		}
	}
	end := bytes.Count(first.text, []byte{'\n'})
	text = mustPage(t, l, OutputPage{StartLine: end, EndLine: last.first})
	want := fmt.Sprintf("\n%d: line %d y", end, end)
	note := fmt.Sprintf("\n<lines %d to %d were not kept>\n%d: line %d y", end+1, last.first-1, last.first, last.first)
	if !strings.Contains(text, want) || !strings.Contains(text, note) {
		t.Fatalf("no %q or no %q in %q", want, note, text)
	}
	if text = mustPage(t, l, OutputPage{StartLine: n}); !strings.Contains(text, fmt.Sprintf("\n%d: line %d y", n, n)) {
		t.Fatal(text)
	}
}

// One line that is longer than everything that is kept.
func TestALineLongerThanTheMemory(t *testing.T) {
	var s outStore
	l := s.open()
	for range 10 {
		l.write(bytes.Repeat([]byte{'x'}, 1<<20))
	}
	l.write([]byte("\nlast\n"))
	text := mustPage(t, l, OutputPage{})
	if !strings.Contains(text, "2: last") || !strings.Contains(text, "2 lines, 10485766 bytes") || len(text) > 2000 {
		t.Fatalf("%.300q", text)
	}
}

func TestAllOutputsTogetherStayUnderTheLimit(t *testing.T) {
	var s outStore
	var logs []*outLog
	for i := range 10 {
		l := s.open()
		numbered(l, 1, 110_000) // 11 MB
		if i < 3 {
			l.end()
		}
		logs = append(logs, l)
		if s.used > totalChunks {
			t.Fatalf("%d chunks are used", s.used)
		}
	}
	held := 0
	for i, l := range logs {
		held += len(l.chunks)
		if l.gone != (i < 3) {
			t.Errorf("output %d: gone %v. The ended ones go first", i, l.gone)
		}
		if i >= 3 && len(l.chunks) < totalChunks/10 {
			t.Errorf("output %d has only %d chunks", i, len(l.chunks))
		}
		if i >= 3 { // Also an output that gave up memory for another one keeps right numbers.
			for _, part := range l.copy().parts {
				if want := fmt.Sprintf("line %d ", part.first); len(part.text) > 0 && !strings.HasPrefix(string(part.text), want) {
					t.Errorf("output %d: part %d starts with %.40q", i, part.first, part.text)
				}
			}
			if text := mustPage(t, l, OutputPage{StartLine: 110_000}); !strings.Contains(text, "110000: line 110000 y") {
				t.Errorf("output %d lost its end: %.200q", i, text)
			}
		}
	}
	if held != s.used {
		t.Fatalf("%d chunks are held, and the store counts %d", held, s.used)
	}
	if _, err := logs[0].page(OutputPage{}, show); err == nil || !strings.Contains(err.Error(), "not kept any more") {
		t.Fatal(err)
	}
	for _, l := range logs {
		l.drop()
	}
	if s.used != 0 || len(s.logs) != 0 {
		t.Fatalf("%d chunks and %d outputs are left", s.used, len(s.logs))
	}
}

func TestBinaryOutputIsNamedAndNotShown(t *testing.T) {
	random := make([]byte, 100_000)
	_, _ = rand.Read(random)
	for _, c := range []struct {
		name   string
		parts  [][]byte
		binary bool
	}{
		{"random bytes", [][]byte{random}, true},
		{"random bytes after one byte", [][]byte{{'a'}, random}, true},
		{"find -print0", [][]byte{[]byte("a.txt\x00b \xc3\xa9.txt\x00")}, false},
		{"a letter that comes in two parts", [][]byte{[]byte("a.txt\x00\xc3"), []byte("\xa9.txt\x00")}, false},
		{"two odd bytes before the text", [][]byte{{0, 0xFF}, []byte("\n\nREAL-ERROR line 12\n")}, false},
		{"two odd bytes alone", [][]byte{{0, 0xFF}}, true},
		{"a program with many zero bytes", [][]byte{{0xCF, 0xFA, 0xED, 0xFE}, make([]byte, 9000)}, true},
		{"old letters without a zero byte", [][]byte{{0xD6, 0xD0, 0xCE, 0xC4}}, false},
	} {
		var s outStore
		l := s.open()
		for _, part := range c.parts {
			l.write(part)
		}
		early := l.isBinary() // While it runs.
		l.end()
		if early != c.binary || l.binary != c.binary || c.binary && s.used != 0 {
			t.Errorf("%s: binary %v, %d chunks", c.name, l.binary, s.used)
		}
	}
	rt := newTestRuntime(t, 10_000)
	text := mustRunFor(t, rt, "head -c 50000 /dev/urandom", CommandOptions{WaitMs: 5000})
	if !strings.Contains(text, "Binary output, 50000 bytes. It is not shown.") || len(text) > 200 {
		t.Fatalf("%.200q", text)
	}
}

// Hide first, cut afterwards: neither a search nor a cut may show a secret value.
func TestTheFilterSeesTheTextBeforeItIsCutOrSearched(t *testing.T) {
	const secret = "BEGIN-abcdefghij-END"
	rt := newTestRuntime(t, 10_000)
	rt.SetHide(func(b []byte, from, to int) string {
		// The value is hidden when any part of it is in the part that is shown.
		var out strings.Builder
		for at := from; at < to; {
			start := bytes.Index(b[max(0, at-len(secret)+1):], []byte(secret))
			if start < 0 {
				out.Write(b[at:to])
				break
			}
			start += max(0, at-len(secret)+1)
			out.Write(b[at:min(max(at, start), to)])
			if start < to {
				out.WriteString("[HIDDEN]")
			}
			at = max(at, start+len(secret))
		}
		return out.String()
	})
	// The value lies across each of the two cuts of the result, 4000 bytes from both ends.
	script := fmt.Sprintf(`head -c 3990 /dev/zero | tr '\0' a; printf %s; head -c 40000 /dev/zero | tr '\0' b; printf %s; head -c 3990 /dev/zero | tr '\0' c`, secret, secret)
	text := mustRunFor(t, rt, script, CommandOptions{WaitMs: 5000})
	for _, part := range []string{"BEGIN", "abc", "hij", "END"} {
		if strings.Contains(strings.ReplaceAll(text, "TaskId", ""), part) {
			t.Errorf("the result shows %q of the secret value", part)
		}
	}
	for _, query := range []string{secret, "abcdef", "hij-END"} {
		got, err := TaskOutput(rt, rt.Session("s1"), "s1/task-1", OutputPage{Query: query})
		if err != nil || !strings.Contains(got, "No line contains this text.") {
			t.Errorf("a search for %q answers %.200q, %v", query, got, err)
		}
	}
	// And the output of a command that still runs.
	text = mustRunFor(t, rt, fmt.Sprintf(`printf %s; head -c 990 /dev/zero | tr '\0' c; sleep 30`, secret), CommandOptions{WaitMs: 500, Daemon: true})
	if strings.Contains(text, "END") || strings.Contains(text, "hij") {
		t.Errorf("the output of a running command shows a part of the secret value: %q", text)
	}
}

// Run with -race: one command prints, one is dropped, and one is read.
func TestOutputsAreSafeToShare(t *testing.T) {
	var s outStore
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for range 3 {
				l := s.open()
				var reader sync.WaitGroup
				reader.Go(func() {
					for range 5 {
						_, _ = l.page(OutputPage{Query: "777"}, show)
						l.first(10)
						l.isBinary()
					}
				})
				numbered(l, 1, 50_000)
				if i%2 == 0 {
					l.end()
				} else {
					l.drop()
				}
				reader.Wait()
			}
		})
	}
	wg.Wait()
	if s.used > totalChunks {
		t.Fatalf("%d chunks are used", s.used)
	}
}

// The owner's SSD: 30 MB of output and reading it write nothing.
func TestLongOutputWritesNothingToTheDisk(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	rt := newTestRuntime(t, 20_000)
	mustRunFor(t, rt, "true", CommandOptions{WaitMs: 5000}) // Makes the private folders.
	files := func() (out []string) {
		for _, dir := range []string{config.Dir(), rt.Workspace} {
			_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, _ error) error {
				if info, err := os.Lstat(path); err == nil && !entry.IsDir() {
					out = append(out, fmt.Sprint(path, info.Size(), info.ModTime().UnixNano()))
				}
				return nil
			})
		}
		return out
	}
	before := files()
	mustRunFor(t, rt, "head -c 30000000 /dev/zero | tr '\\0' '\\n'", CommandOptions{WaitMs: 10_000})
	if _, err := TaskOutput(rt, rt.Session("s1"), "s1/task-2", OutputPage{StartLine: 29_999_990}); err != nil {
		t.Fatal(err)
	}
	for _, file := range files() {
		if !slices.Contains(before, file) {
			t.Errorf("this file was written: %s", file)
		}
	}
}
