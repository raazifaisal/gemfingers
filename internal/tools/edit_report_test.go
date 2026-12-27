package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/runtime"
)

func edited(t *testing.T, rt *runtime.Runtime, path, target, replacement string, all bool) string {
	t.Helper()
	text, err := EditFile(rt, "s1", EditFileIn{Path: path, Target: target, Replacement: replacement, ReplaceAll: all})
	if err != nil {
		t.Fatal(err)
	}
	head, rest, _ := strings.Cut(text, "\n")
	if !strings.HasPrefix(head, "Replaced ") {
		t.Fatal(text)
	}
	return rest
}

func TestAnEditShowsItsLinesAndItsErrors(t *testing.T) {
	rt, ws := protected(t)
	path := filepath.Join(ws, "a.go")
	write(t, path, "package a\n\nfunc f() int {\n\treturn 1\n}\n")
	for i, c := range []struct{ target, replacement, want string }{
		{"return 1", "return 2", "Now line 4:\n4: \treturn 2\nSyntax: OK"},
		{"return 2", "x := 3\n\treturn (x", "Now lines 4-5:\n4: \tx := 3\n5: \treturn (x\nSyntax error (Go) in line 5, column 11: expected ')', found newline. The edit was kept."},
		{"x := 3", "x := 4", "Now line 4:\n4: \tx := 4\nSyntax error (Go) in line 5, column 11: expected ')', found newline. The edit was kept. The file had a syntax error before this edit too."},
		{"return (x", "return x", "Now line 5:\n5: \treturn x\nSyntax: OK"},
		{"\tx := 4\n", "", "Now lines 3-4:\n3: func f() int {\n4: \treturn x\nSyntax: OK"},
	} {
		if got := edited(t, rt, path, c.target, c.replacement, false); got != c.want {
			t.Errorf("%d: %q\nwant %q", i, got, c.want)
		}
	}
	if raw, _ := os.ReadFile(path); string(raw) != "package a\n\nfunc f() int {\n\treturn x\n}\n" {
		t.Errorf("%s", raw)
	}

	text, err := WriteFile(rt, "s1", WriteFileIn{Path: filepath.Join(ws, "b.json"), Content: "{\"a\": 1,,}"})
	if err != nil || !strings.Contains(text, "Wrote ") || !strings.Contains(text, "\nSyntax error (JSON) in line 1, column 9: ") || strings.Contains(text, "Now line") {
		t.Errorf("%q %v", text, err)
	}
	text, err = WriteFile(rt, "s1", WriteFileIn{Path: filepath.Join(ws, "b.json"), Content: "{\"a\": 1,,}", Overwrite: true})
	if err != nil || !strings.HasPrefix(text, "No change") || strings.Contains(text, "yntax") {
		t.Errorf("%q %v", text, err)
	}
	// A script gets the same text.
	text, err = Dispatch(rt, "s1", "write_file", map[string]any{"Path": filepath.Join(ws, "c.go"), "Content": "package"})
	if err != nil || !strings.Contains(text, "Syntax error (Go) in line 1") {
		t.Errorf("%q %v", text, err)
	}
	if err := os.WriteFile(filepath.Join(ws, "large.json"), append([]byte(strings.Repeat(" ", runtime.MaxProbeInput)), '{'), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := edited(t, rt, filepath.Join(ws, "large.json"), "{", "[", false); got != "" {
		t.Errorf("a large file: %.80q", got)
	}
}

func TestTheEchoStaysShort(t *testing.T) {
	rt, ws := protected(t)
	path := filepath.Join(ws, "a.txt")
	write(t, path, "one\ntwo\nthree\n")
	var long []string
	for i := range 40 {
		long = append(long, fmt.Sprint("line ", i))
	}
	got := edited(t, rt, path, "two", strings.Join(long, "\n"), false)
	if got != "Now lines 2-41:\n2: line 0\n3: line 1\n4: line 2\n5: line 3\n6: line 4\n7: line 5\n...\n39: line 37\n40: line 38\n41: line 39" {
		t.Errorf("%s", got)
	}
	got = edited(t, rt, path, "three", strings.Repeat("ä", 500), false)
	if got != "Now line 42:\n42: "+strings.Repeat("ä", 160)+"…" {
		t.Errorf("%s", got)
	}
	if got = edited(t, rt, path, "line 1\n", "x\n", false); got != "Now line 3:\n3: x" {
		t.Errorf("%s", got)
	}
	write(t, path, "a\r\nb\r\n")
	if got = edited(t, rt, path, "b", "c", false); got != "Now line 2:\n2: c" {
		t.Errorf("%q", got)
	}
	if got = edited(t, rt, path, "a\nc\n", "", false); got != "The file is empty now." {
		t.Errorf("%q", got)
	}
}

// The filter for secret values sees the whole file before anything is cut, and
// a file that holds secrets shows neither its lines nor the words of a parser.
func TestAnEditShowsNoSecret(t *testing.T) {
	rt, ws := protected(t)
	write(t, filepath.Join(ws, ".env.local"), "X_TOKEN=hunter2hunter2hunter2\nAWS_REGION=eu-west-1\n")
	for range 1000 { // The server looks for new secret files only now and then.
		if secretValues(rt).Refresh(); secretValues(rt).Hide("AWS_REGION=eu-west-1") != "AWS_REGION=eu-west-1" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	path := filepath.Join(ws, "a.go")
	write(t, path, "package a\n\nvar x = \"hunter2hunter2hunter2\"\n")
	got := edited(t, rt, path, "var x = ", "var x = "+strings.Repeat(" ", 140), false)
	if strings.Contains(got, "hunter2") || !strings.Contains(got, "[HIDDEN") {
		t.Errorf("%s", got)
	}
	if got = edited(t, rt, path, "\"[HIDDEN:X_TOKEN]\"", "1 [HIDDEN:X_TOKEN]", false); strings.Contains(got, "hunter2") || !strings.Contains(got, "Syntax error (Go) in line 3") {
		t.Errorf("%s", got)
	}
	// The next edit takes its target from here, so the line looks as in read_file.
	path = filepath.Join(ws, "compose.yml")
	write(t, path, "a: 1\nAWS_REGION: eu-west-1\n")
	if got = edited(t, rt, path, "a: 1", "a: 2\nX_TOKEN: x", false); !strings.Contains(got, "2: X_TOKEN: x") {
		t.Errorf("%s", got)
	}
	if got = edited(t, rt, path, "AWS_REGION: ", "AWS_REGION:  ", false); !strings.Contains(got, "3: AWS_REGION:  eu-west-1") {
		t.Errorf("%s", got)
	}
	for _, c := range []struct{ name, text, want string }{
		{".env", "# 1\nA=x\n", ""},
		{"secrets.json", "{\"a\": 1}", "Syntax error (JSON) in line 1, column 7. The edit was kept."},
	} {
		path := filepath.Join(ws, c.name)
		write(t, path, c.text)
		if got := edited(t, rt, path, "1", "q7", false); got != c.want {
			t.Errorf("%s: %q", c.name, got)
		}
	}
}
