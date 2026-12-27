package syntax

import (
	"fmt"
	"strings"
	"testing"
)

// none has no program for Python and JavaScript.
type none struct{}

func (none) Probe([]string, []byte) (string, int, bool) { return "", 0, false }
func (none) NewestPython() string                       { return "" }
func (none) FindProgram(string) string                  { return "" }

type example struct {
	path, text string
	want       string // "line:column text", "ok", or "" for not checked.
}

func (c example) test(t *testing.T, run Runner) {
	t.Helper()
	got, r := "", Check(run, c.path, []byte(c.text))
	if r.By != "" {
		got = "ok"
		if len(r.Errors) > 0 {
			got = fmt.Sprintf("%d:%d %s", r.Errors[0].Line, r.Errors[0].Column, r.Errors[0].Text)
		}
	}
	if got != c.want {
		t.Errorf("%s %q: %q, want %q", c.path, c.text, got, c.want)
	}
}

func TestGoAndJSON(t *testing.T) {
	for _, c := range []example{
		{"/w/a.go", "package a\n\nfunc f() int { return 1 }\n", "ok"},
		{"/w/a.go", "package a\n\nfunc f() int {\n\treturn (1\n}\n", "4:11 expected ')', found newline"},
		{"/w/a.go", "package a\n\nvar x = y + z\n", "ok"}, // Unknown names are no syntax errors.
		{"/w/a.go", "", "1:1 expected ';', found 'EOF'"},
		{"/w/a.json", `{"a": [1, 2]}`, "ok"},
		{"/w/a.json", "\uFEFF{}", "ok"},
		{"/w/a.json", "{\n  \"a\": 1,,\n}\n", "2:10 invalid character ',' looking for beginning of object key string"},
		{"/w/a.json", "{\n  \"a\": 1", "2:8 unexpected end of JSON input"},
		{"/w/config/base.json", "{\n  \"a\": {\n    \"b\": [1, 2,],\n  },\n}\n", ""}, // For example a file that tsconfig.json extends.
		{"/w/a.json", "{\"a\": [,]}", "1:8 invalid character ',' looking for beginning of value"},
		{"/w/package.json", "{\n  \"a\": 1,\n}\n", "3:1 invalid character '}' looking for beginning of object key string"},
		{"/w/a.json", "{\n  // why\n  \"a\": 1\n}", ""},
		{"/w/tsconfig.build.json", "{\"a\": 1,}", ""},
		{"/w/.vscode/settings.json", "{\"a\": 1,}", ""},
		{"/w/a.yaml", "a: [", ""}, {"/w/a.tsx", "const a = (", ""}, {"/w/a.ts", "const a = (", ""}, {"/w/a.sh", "if", ""}, {"/w/README", "(", ""},
		{"/w/a.py", "def f(", ""}, {"/w/a.js", "f(", ""}, // Without a program nobody knows.
	} {
		c.test(t, none{})
	}
	if r := Check(none{}, "a.go", []byte("package a\n"+strings.Repeat("func (\n", 9))); len(r.Errors) < 5 {
		t.Errorf("all errors are wanted: %+v", r)
	}
}
