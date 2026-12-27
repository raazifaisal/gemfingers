package files

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"gemfingers/internal/pathid"
)

func noHook() error { return nil }

func TestWriteReadEditRoundTrip(t *testing.T) {
	dir := pathid.Canonical(t.TempDir())
	path := filepath.Join(dir, "note.txt")
	if _, err := WriteFile(dir, path, "alpha\n", false, false, noHook); err != nil {
		t.Fatal(err)
	}
	text, err := ReadFile(dir, path, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "alpha") {
		t.Fatalf("read: %s", text)
	}
	if _, err := EditFile(dir, path, "alpha", "beta", false, noHook); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "beta\n" {
		t.Fatalf("edited: %q", got)
	}
}

func TestWriteRefusesExistingUntilOverwrite(t *testing.T) {
	dir := pathid.Canonical(t.TempDir())
	path := filepath.Join(dir, "note.txt")
	if _, err := WriteFile(dir, path, "one", false, false, noHook); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteFile(dir, path, "two", false, false, noHook); err == nil {
		t.Fatal("expected overwrite refusal")
	}
	if _, err := WriteFile(dir, path, "two", true, false, noHook); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "two" {
		t.Fatalf("got %q err %v", got, err)
	}
}

func TestAbsoluteRejectsRelative(t *testing.T) {
	if _, err := Absolute("note.txt"); err == nil {
		t.Fatal("relative path should fail")
	}
}

func TestReadTruncatesOnUTF8Boundary(t *testing.T) {
	dir := pathid.Canonical(t.TempDir())
	path := filepath.Join(dir, "cjk.txt")
	if err := os.WriteFile(path, []byte("a"+strings.Repeat("中", 16000)), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := ReadFile(dir, path, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Truncated") {
		t.Fatalf("expected truncation: %s", out[:80])
	}
	if strings.Contains(out, "\uFFFD") {
		t.Fatal("truncation split a character")
	}
}

func TestEditPreservesBOMAndRejectsInvalidUTF8(t *testing.T) {
	dir := pathid.Canonical(t.TempDir())
	bomPath := filepath.Join(dir, "bom.txt")
	if err := os.WriteFile(bomPath, append([]byte{0xef, 0xbb, 0xbf}, []byte("hello\r\nworld\r\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := EditFile(dir, bomPath, "hello", "hi", false, noHook); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(bomPath)
	if err != nil {
		t.Fatal(err)
	}
	want := append([]byte{0xef, 0xbb, 0xbf}, []byte("hi\r\nworld\r\n")...)
	if string(got) != string(want) {
		t.Fatalf("bom file: %q", got)
	}
	bad := filepath.Join(dir, "bad.bin")
	original := []byte{0xff, 0xfe, 'h', 'e', 'l', 'l', 'o'}
	if err := os.WriteFile(bad, original, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := EditFile(dir, bad, "hello", "hi", false, noHook); err == nil {
		t.Fatal("invalid utf-8 should be refused")
	}
	got, err = os.ReadFile(bad)
	if err != nil || string(got) != string(original) {
		t.Fatalf("file changed: %q", got)
	}
}

func TestReadImageMagic(t *testing.T) {
	dir := pathid.Canonical(t.TempDir())
	png := filepath.Join(dir, "dot.png")
	data := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	if err := os.WriteFile(png, data, 0o644); err != nil {
		t.Fatal(err)
	}
	mime, got, ok, err := ReadImage(dir, png)
	if err != nil || !ok || mime != "image/png" || string(got) != string(data) {
		t.Fatalf("png: mime %s ok %v err %v", mime, ok, err)
	}
	text := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(text, []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := ReadImage(dir, text); err != nil || ok {
		t.Fatalf("text file looked like an image: %v %v", ok, err)
	}
}

func TestReadFileByteOffsetPagination(t *testing.T) {
	dir := pathid.Canonical(t.TempDir())
	path := filepath.Join(dir, "long-single-line.txt")
	content := strings.Repeat("abc中🚀", 8000) // > 80 KB in one line, multi-byte UTF-8
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	offsetRe := regexp.MustCompile(`ByteOffset (\d+)`)
	var rebuilt strings.Builder
	var nextOffset *int
	chunks := 0
	for {
		out, err := ReadFile(dir, path, nil, nil, nextOffset)
		if err != nil {
			t.Fatal(err)
		}
		if !utf8.ValidString(out) || strings.Contains(out, "\uFFFD") {
			t.Fatalf("chunk %d invalid utf8", chunks)
		}
		nl := strings.IndexByte(out, '\n')
		if nl < 0 {
			t.Fatalf("missing header newline: %q", out)
		}
		header := out[:nl]
		rebuilt.WriteString(out[nl+1:])
		chunks++
		if chunks > 10 {
			t.Fatalf("too many chunks (%d), header=%q", chunks, header)
		}
		m := offsetRe.FindStringSubmatch(header)
		if m == nil {
			break
		}
		n, err := strconv.Atoi(m[1])
		if err != nil {
			t.Fatal(err)
		}
		nextOffset = &n
	}
	if chunks < 2 {
		t.Fatalf("expected >= 2 chunks, got %d", chunks)
	}
	if rebuilt.String() != "1: "+content {
		t.Fatalf("reconstructed mismatch: got len %d, want len %d", rebuilt.Len(), len("1: "+content))
	}

	manyLines := filepath.Join(dir, "many-lines.txt")
	var lb strings.Builder
	for i := 1; i <= 805; i++ {
		fmt.Fprintf(&lb, "line-%d\n", i)
	}
	if err := os.WriteFile(manyLines, []byte(lb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	outLines, err := ReadFile(dir, manyLines, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outLines, "StartLine 801") {
		t.Fatalf("expected StartLine 801 hint in header: %s", strings.SplitN(outLines, "\n", 2)[0])
	}
}

// readAsTold reads a file in parts and follows only the headers. It returns the
// joined text and checks that each header names the lines that are shown.
func readAsTold(t *testing.T, dir, path string) string {
	t.Helper()
	number := func(text, pattern string) *int {
		m := regexp.MustCompile(pattern).FindStringSubmatch(text)
		if m == nil {
			return nil
		}
		n, _ := strconv.Atoi(m[1])
		return &n
	}
	var all strings.Builder
	var start, offset *int
	for range 20 {
		out, err := ReadFile(dir, path, start, nil, offset)
		if err != nil {
			t.Fatal(err)
		}
		header, body, _ := strings.Cut(out, "\n")
		if len(body) > MaxBytes {
			t.Errorf("%d bytes in one reply", len(body))
		}
		if start != nil && offset == nil {
			all.WriteByte('\n')
		}
		all.WriteString(body)
		last := number(all.String()[strings.LastIndexByte(all.String(), '\n')+1:], `^(\d+): `)
		if named := number(header, `^Lines \d+-(\d+) of`); named == nil || last == nil || *named != *last {
			t.Fatalf("the last line shown is not the one in the header: %s", header)
		}
		start, offset = number(header, `StartLine (\d+)`), number(header, `ByteOffset (\d+)`)
		if start == nil && offset == nil {
			return all.String()
		}
	}
	t.Fatal("no end after 20 replies")
	return ""
}

func TestReadingAsTheHeaderSaysSkipsNothing(t *testing.T) {
	dir := pathid.Canonical(t.TempDir())
	path := filepath.Join(dir, "long.txt")
	line := func(size int) string { return strings.Repeat("x", size) }
	usual := slices.Repeat([]string{line(77)}, 1000)
	withLong := slices.Concat(usual[:4], []string{strings.Repeat("ab中🚀", 12_000)}, usual)
	// "1: " and the text are exactly as long as a reply, so the cut is at a line end.
	exact := slices.Concat([]string{line(MaxBytes - 3)}, usual)
	for name, lines := range map[string][]string{"many lines": usual, "a long line": withLong, "a full reply": exact} {
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var want strings.Builder
		for i, text := range lines {
			fmt.Fprintf(&want, "\n%d: %s", i+1, text)
		}
		if got := readAsTold(t, dir, path); got != want.String()[1:] {
			t.Errorf("%s: got %d bytes, want %d", name, len(got), want.Len()-1)
		}
	}
	// A reply that began inside a line must not send the old ByteOffset along.
	if err := os.WriteFile(path, []byte(strings.Join(exact, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	start, offset := 1, MaxBytes-10
	out, err := ReadFile(dir, path, &start, nil, &offset)
	if header, _, _ := strings.Cut(out, "\n"); err != nil || !strings.Contains(header, "without ByteOffset") {
		t.Errorf("%s %v", header, err)
	}
}

func TestLineEndsOutsideTheChangeStay(t *testing.T) {
	dir := pathid.Canonical(t.TempDir())
	path := filepath.Join(dir, "a.txt")
	edit := func(target, replacement string, all bool) func() (string, error) {
		return func() (string, error) { return EditFile(dir, path, target, replacement, all, noHook) }
	}
	add := func(text string) func() (string, error) {
		return func() (string, error) { return WriteFile(dir, path, text, false, true, noHook) }
	}
	for name, c := range map[string]struct {
		before string
		change func() (string, error)
		after  string
	}{
		"one CRLF in a script":      {"#!/bin/sh\necho one\necho two\r\necho three\necho four\n", edit("echo two\necho three", "echo 2\necho 3", false), "#!/bin/sh\necho one\necho 2\necho 3\necho four\n"},
		"one LF in a CRLF file":     {"a\r\nb\r\nc\nd\r\n", edit("a\nb\n", "x\ny\n", false), "x\ny\nc\nd\r\n"},
		"more lines in a CRLF file": {"a\r\nb\r\nc\r\n", edit("b", "b1\nb2", false), "a\r\nb1\r\nb2\r\nc\r\n"},
		"several lines, CRLF":       {"a\r\nb\r\nc\r\n", edit("a\nb\n", "x\n", false), "x\r\nc\r\n"},
		"a line break first, CRLF":  {"a\r\nb\r\nc\r\n", edit("\nb", "\nx", false), "a\r\nx\r\nc\r\n"},
		"remove a line, CRLF":       {"a\r\nb\r\nc\r\n", edit("\nb", "", false), "a\r\nc\r\n"},
		"CRLF from Gemini, CRLF":    {"a\r\nb\r\n", edit("a\r\nb", "x\r\ny", false), "x\r\ny\r\n"},
		"CRLF from Gemini, LF":      {"a\nb\n", edit("a\r\nb", "x\r\ny", false), "x\ny\n"},
		"every place":               {"a\r\nb a\r\nb\nc\r\n", edit("a\nb", "é", true), "é é\nc\r\n"},
		"places that look alike":    {"a\nb\r\na\r\nb\n", edit("a\nb", "x", true), "x\r\nx\n"},
		"remove a line, mixed":      {"a\nb\r\nc", edit("\nc", "", false), "a\nb"},
		"CRLF from Gemini, mixed":   {"a\r\nb\na\nb\n", edit("a\r\nb", "x\r\ny", false), "x\r\ny\na\nb\n"},
		"text after CR CR LF":       {"é\r\r\na\r\nb\n", edit("a\nb", "x", false), "é\r\r\nx\n"},
		"append to CRLF":            {"a\r\nb\r\n", add("c\nd\n"), "a\r\nb\r\nc\r\nd\r\n"},
		"append to an open line":    {"a\r\nb", add("c\r\nd"), "a\r\nb\r\nc\r\nd"},
		"append to a mixed file":    {"a\r\nb\n", add("c\n"), "a\r\nb\nc\n"},
		"append to LF":              {"a\nb\n", add("c\n"), "a\nb\nc\n"},
		"append to one line":        {"a", add("c\n"), "a\nc\n"},
	} {
		if err := os.WriteFile(path, []byte(c.before), 0o644); err != nil {
			t.Fatal(err)
		}
		text, err := c.change()
		got, _ := os.ReadFile(path)
		if err != nil || string(got) != c.after {
			t.Errorf("%s: got %q, want %q (%v)", name, got, c.after, err)
		}
		if size := fmt.Sprintf("(%d bytes)", len(got)); strings.HasPrefix(name, "append") && !strings.Contains(text, size) {
			t.Errorf("%s: the reply names the wrong size: %s", name, text)
		}
	}
	// Gemini does not see which of the two places has CRLF.
	if err := os.WriteFile(path, []byte("a\r\nb\na\nb\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if text, err := edit("a\nb", "x", false)(); err == nil || !strings.Contains(err.Error(), "matched 2 times") {
		t.Errorf("two places that look alike: %q %v", text, err)
	}
}
