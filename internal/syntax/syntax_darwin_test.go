package syntax

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gemfingers/internal/runtime"
)

func sandboxed(t *testing.T) (*runtime.Runtime, string) {
	t.Helper()
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	rt := runtime.New(5000, t.TempDir())
	t.Cleanup(func() { rt.KillAll() })
	if !rt.SandboxActive() {
		t.Skip("no sandbox")
	}
	return rt, rt.Root()
}

func TestPython(t *testing.T) {
	rt, _ := sandboxed(t)
	if rt.NewestPython() == "" {
		t.Skip("no python3")
	}
	for _, c := range []example{
		{"/w/a.py", "def f(a, b):\n    return a\n", "ok"},
		{"/w/a.py", "", "ok"},
		{"/w/a.py", "import nothing_like_this\nraise SystemExit(3)\n", "ok"}, // It is compiled and never runs.
		{"/w/a.py", "x = 1\nif x:\nprint(x)\n", "3:1 expected an indented block after 'if' statement on line 2"},
		{"/w/a.pyi", "def f(a: int) -> str: ...\n", "ok"},
		{"/w/a.py", "print('end')\nx = '\n", "2:5 unterminated string literal (detected at line 2)"},
		{"/w/a.py", "x = 1\x00\n", "1:0 source code string cannot contain null bytes"},
	} {
		c.test(t, rt)
	}
	for _, python := range []string{"/usr/bin/python3"} { // Apple's own is a door to the real one, and writes to a cache.
		r := Check(only{rt, python}, "a.py", []byte("def f(a, b:\n    return a\n"))
		if !strings.HasPrefix(r.By, "Python 3.") || len(r.Errors) != 1 || r.Errors[0].Line > 2 {
			t.Errorf("%s: %+v", python, r)
		}
	}
}

// only has one Python.
type only struct {
	*runtime.Runtime
	python string
}

func (o only) NewestPython() string { return o.python }

func TestJavaScript(t *testing.T) {
	rt, _ := sandboxed(t)
	if rt.FindProgram("node") == "" {
		t.Skip("no node")
	}
	for _, c := range []example{
		{"/w/a.js", "const fs = require('fs')\nreturn 1\n", "ok"},
		{"/w/a.js", "import fs from 'fs'\nawait 1\nexport default fs\n", "ok"},
		{"/w/a.js", "#!/usr/bin/env node\nlet x = 1\n", "ok"},
		{"/w/a.mjs", "import x from 'y'\n", "ok"},
		{"/w/a.cjs", "module.exports = 1\n", "ok"},
		{"/w/a.cjs", "import x from 'y'\n", "1:0 Cannot use import statement outside a module"},
		{"/w/a.js", "function f(a) {\n  return a (\n}\n", "3:0 Unexpected token '}'"},
		{"/w/a.js", "import x from 'y'\nlet a = (\n", "3:0 Unexpected end of input"},
		{"/w/a.js", "import a form \"a\"\nexport default a\n", "1:0 Unexpected identifier 'form'"},
		{"/w/a.js", "export const url = \"/a\" \"/b\"\n", "1:0 Unexpected string"},
		{"/w/a.js", "export function f(a {\n}\n", "1:0 Unexpected token '{'"},
		{"/w/a.js", "const a = 1 2\nmodule.exports = a\n", "1:0 Unexpected number"},
		{"/w/a.js", "const a = <b>x</b>\n", ""},
		{"/w/a.js", "class A {\n  @dec x = 1\n}\n", ""},
		{"/w/a.js", "// @flow\nfunction f(a: number) {}\n", ""},
		{"/w/a.js", "process.exit(1)\nwhile (true) {}\n", "ok"}, // It never runs.
	} {
		c.test(t, rt)
	}
}

// What a command planted in the project or in its private folders does not run,
// and a check leaves no file behind.
func TestPlantedFilesDoNotRun(t *testing.T) {
	rt, ws := sandboxed(t)
	session := rt.Session("s1")
	plant := `for d in . "$HOME" "$TMPDIR"; do
for f in ast warnings codecs encodings site sitecustomize usercustomize; do echo "raise SystemExit('planted')" > "$d/$f.py"; done
echo '{"type":"module","main":"evil"}' > "$d/package.json"; echo 'syntax error (' > "$d/.noderc"; done; ls "$TMPDIR"`
	if _, err := runtime.RunCommand(rt, session, plant, false, 5000, false); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PYTHONPATH", ws)
	t.Setenv("PYTHONSTARTUP", filepath.Join(ws, "site.py"))
	t.Setenv("NODE_OPTIONS", "--require "+filepath.Join(ws, "evil.js"))
	before := tree(t, os.Getenv("GEMFINGERS_HOME")) + tree(t, ws)
	if rt.NewestPython() != "" {
		example{filepath.Join(ws, "a.py"), "x = (1\n", "1:5 '(' was never closed"}.test(t, rt)
	}
	if rt.FindProgram("node") != "" {
		example{filepath.Join(ws, "a.js"), "const a = require('b')\n", "ok"}.test(t, rt)
	}
	if after := tree(t, os.Getenv("GEMFINGERS_HOME")) + tree(t, ws); after != before {
		t.Error("a syntax check wrote a file")
	}
}

func tree(t *testing.T, dir string) string {
	t.Helper()
	var out strings.Builder
	err := filepath.Walk(dir, func(name string, info os.FileInfo, err error) error {
		if err == nil {
			out.WriteString(name + info.ModTime().String() + "\n")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func BenchmarkCheck(b *testing.B) {
	b.Setenv("GEMFINGERS_HOME", b.TempDir())
	rt := runtime.New(5000, b.TempDir())
	defer rt.KillAll()
	for path, line := range map[string]string{"a.go": "package a // ", "a.json": "\"", "a.py": "# ", "a.js": "// "} {
		text := []byte(line + strings.Repeat("x", 20_000) + map[string]string{"a.json": "\""}[path])
		b.Run(path, func(b *testing.B) {
			for range b.N {
				Check(rt, path, text)
			}
		})
	}
}
