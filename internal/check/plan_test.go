package check

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/checkpoint"
)

// lab is a workspace whose tests do not really run.
type lab struct {
	t     *testing.T
	ws    string
	r     *Record
	setup Setup
}

func newLab(t *testing.T, files map[string]string) *lab {
	t.Helper()
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	l := &lab{t: t, ws: t.TempDir(), setup: Setup{Python: "/usr/bin/python3"}}
	for name, text := range files {
		l.put(name, text)
	}
	l.r = For(l.ws)
	l.save()
	l.r.Saved()
	return l
}

func (l *lab) put(name, text string) {
	l.t.Helper()
	target := filepath.Join(l.ws, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		l.t.Fatal(err)
	}
	if runtime.GOOS != "darwin" { // There the clock of the files has steps of some milliseconds.
		time.Sleep(20 * time.Millisecond)
	}
	if err := os.WriteFile(target, []byte(text), 0o644); err != nil {
		l.t.Fatal(err)
	}
}

func (l *lab) remove(name string) {
	l.t.Helper()
	if err := os.Remove(filepath.Join(l.ws, name)); err != nil {
		l.t.Fatal(err)
	}
}

func (l *lab) save() {
	l.t.Helper()
	if err := checkpoint.Open(l.ws).Save("test"); err != nil {
		l.t.Fatal(err)
	}
}

func (l *lab) next(all bool) (*Run, string) {
	l.t.Helper()
	x, text, err := l.r.Next(all, l.setup)
	if err != nil {
		l.t.Fatal(err)
	}
	return x, text
}

const goModule = "module x\n\ngo 1.25\n"

func TestWhichTestsRun(t *testing.T) {
	module := map[string]string{
		"go.mod": goModule, "pkg/a.go": "package pkg", "pkg/testdata/in.golden": "x", "pkg/testdata/m/go.mod": goModule,
		"pkg/testdata/m/m.go": "package m", "other/b.go": "package other", "third/c.go": "package third", "deploy/k8s.yaml": "a: 1", "vendor/v/v.go": "package v",
		"scripts/gen.go": "//go:build ignore\n\npackage main", "README.md": "x", "sub/go.mod": goModule, "sub/in/c.go": "package in",
		"sub/top.go": "package sub", "tool.py": "x = 1",
	}
	web := func(script string, more ...string) map[string]string {
		files := map[string]string{"package.json": `{"scripts":{"test":"` + script + `"}}`, "src/f.ts": "1", "src/g.ts": "1", "src/it's.ts": "1", "a.txt": "1"}
		for i := 0; i < len(more); i += 2 {
			files[more[i]] = more[i+1]
		}
		return files
	}
	const (
		ci   = `CI=true PATH="$PWD/node_modules/.bin:$PATH" `
		vend = " --coverage.enabled=false --reporter=json --outputFile=/dev/fd/3"
		jend = " --json --outputFile=/dev/fd/3 --passWithNoTests --coverage=false"
		npm  = "CI=true npm_config_logs_max=0 npm test"
		py   = "PYTHONDONTWRITEBYTECODE=1 '/usr/bin/python3' "
		unit = "-c '" + unittestRunner + "'"
	)
	for _, c := range []struct {
		name    string
		files   map[string]string
		changed string // With "-" in front: deleted. With "+": all tests.
		label   string
		command string // Empty: nothing can run.
	}{
		{"a package", module, "pkg/a.go", "go test", "go test -json -count=1 './pkg' 1>&3"},
		{"a file without a package does not count", module, "pkg/a.go deploy/k8s.yaml", "go test", "go test -json -count=1 './pkg' 1>&3"},
		{"only such a file", module, "deploy/k8s.yaml", "", ""},
		{"testdata belongs to the package", module, "pkg/testdata/in.golden", "go test", "go test -json -count=1 './pkg' 1>&3"},
		{"also with a module in it", module, "pkg/testdata/m/m.go", "go test", "go test -json -count=1 './pkg' 1>&3"},
		{"no file that this system builds", module, "scripts/gen.go", "", ""},
		{"two packages", module, "pkg/a.go other/b.go", "go test", "go test -json -count=1 './other' './pkg' 1>&3"},
		{"a deleted file", module, "-pkg/a.go other/b.go", "go test", "go test -json -count=1 ./... 1>&3"},
		{"go.mod", module, "go.mod", "go test", "go test -json -count=1 ./... 1>&3"},
		{"all", module, "+pkg/a.go", "go test", "go test -json -count=1 ./... 1>&3"},
		{"a module inside", module, "sub/in/c.go", "go test (sub)", "cd './sub' && go test -json -count=1 './in' 1>&3"},
		{"the folder of the module itself", module, "sub/top.go", "go test (sub)", "cd './sub' && go test -json -count=1 './.' 1>&3"},
		{"a script in another language", module, "tool.py", "", ""},
		{"vendor", module, "vendor/v/v.go", "", ""},

		{"vitest", web("vitest"), "src/f.ts", "vitest", ci + "vitest related --run" + vend + " './src/f.ts'"},
		{"vitest run with options", web("NODE_ENV=test vitest run --config a.ts"), "src/f.ts", "vitest", ci + "NODE_ENV=test vitest related --run --config a.ts" + vend + " './src/f.ts'"},
		{"a name with a quote", web("vitest run"), "src/it's.ts", "vitest", ci + `vitest related --run` + vend + ` './src/it'\''s.ts'`},
		{"a deleted file, vitest", web("vitest"), "-src/f.ts src/g.ts", "vitest", ci + "vitest run" + vend},
		{"a setting", web("vitest", "vitest.config.ts", "1"), "vitest.config.ts", "vitest", ci + "vitest run" + vend},
		{"the script chooses the files", web("vitest run src"), "src/f.ts", "vitest", ci + "vitest run src" + vend},
		{"own reporter", web("vitest --reporter=dot"), "src/f.ts", "npm test", npm},
		{"another command of vitest", web("vitest bench"), "src/f.ts", "npm test", npm},
		{"jest", web("jest --ci"), "src/f.ts src/g.ts", "jest", ci + "jest --ci" + jend + " --findRelatedTests './src/f.ts' './src/g.ts'"},
		{"jest, all", web("jest"), "+src/f.ts", "jest", ci + "jest" + jend},
		{"jest that watches", web("jest --watch"), "src/f.ts", "npm test", npm},
		{"two commands", web("tsc && jest"), "src/f.ts", "npm test", npm},
		{"a hidden exit code", web("jest || true"), "src/f.ts", "npm test", npm},
		{"mocha", web("mocha"), "src/f.ts", "npm test", npm},
		{"node without --test", web("node test.js"), "src/f.ts", "npm test", npm},
		{"pnpm", web("mocha", "pnpm-lock.yaml", "x"), "src/f.ts", "pnpm test", "CI=true npm_config_logs_max=0 pnpm test"},
		{"yarn", web("mocha", "yarn.lock", "x"), "src/f.ts", "yarn test", "CI=true npm_config_logs_max=0 yarn test"},
		{"a step before the tests", map[string]string{"package.json": `{"scripts":{"test":"jest","pretest":"tsc"}}`, "f.js": "1"}, "f.js", "npm test", npm},
		{"the script of npm init", web(`echo \"Error: no test specified\" && exit 1`), "src/f.ts", "", ""},
		{"a package without tests, the root has them", web("vitest", "packages/a/package.json", "{}", "packages/a/x.ts", "1"), "packages/a/x.ts", "vitest", ci + "vitest related --run" + vend + " './packages/a/x.ts'"},
		{"a package with tests", web("vitest", "packages/a/package.json", `{"scripts":{"test":"jest"}}`, "packages/a/x.ts", "1"), "packages/a/x.ts", "jest (packages/a)",
			"cd './packages/a' && CI=true PATH=\"$PWD/node_modules/.bin:$PWD/../node_modules/.bin:$PWD/../../node_modules/.bin:$PATH\" jest" + jend + " --findRelatedTests './x.ts'"},

		{"unittest without a manifest", map[string]string{"calc.py": "1", "test_calc.py": "1"}, "calc.py", "unittest", py + unit},
		{"unittest in a folder", map[string]string{"setup.py": "1", "calc.py": "1", "tests/test_calc.py": "1"}, "calc.py", "unittest", py + unit + " discover -s tests"},
		{"unittest in a package", map[string]string{"setup.py": "1", "calc.py": "1", "tests/test_calc.py": "1", "tests/__init__.py": ""}, "calc.py", "unittest", py + unit},
		{"pytest by its settings", map[string]string{"pyproject.toml": "[tool.pytest.ini_options]", "calc.py": "1"}, "calc.py", "pytest", py + "-m pytest -q --junitxml=/dev/fd/3"},
		{"pytest in setup.cfg", map[string]string{"setup.cfg": "[tool:pytest]\ntestpaths = tests\n", "calc.py": "1"}, "calc.py", "pytest", py + "-m pytest -q --junitxml=/dev/fd/3"},
		{"pytest in tox.ini", map[string]string{"tox.ini": "[pytest]\n", "calc.py": "1"}, "calc.py", "pytest", py + "-m pytest -q --junitxml=/dev/fd/3"},
		{"pytest by conftest", map[string]string{"api/requirements.txt": "x", "api/tests/conftest.py": "1", "api/a.py": "1"}, "api/a.py", "pytest (api)", "cd './api' && " + py + "-m pytest -q --junitxml=/dev/fd/3"},
		{"pytest in .venv", map[string]string{"a.py": "1", "test_a.py": "1", ".venv/bin/python": "", ".venv/lib/python3.14/site-packages/pytest/__init__.py": ""}, "a.py", "pytest", "PYTHONDONTWRITEBYTECODE=1 '.venv/bin/python' -m pytest -q --junitxml=/dev/fd/3"},
		{".venv above", map[string]string{"api/setup.py": "1", "api/a.py": "1", ".venv/bin/python": ""}, "api/a.py", "unittest (api)", "cd './api' && PYTHONDONTWRITEBYTECODE=1 '../.venv/bin/python' " + unit},

		{"make", map[string]string{"Makefile": "all:\n\ntest: all\n\t./run\n", "a.c": "1"}, "a.c", "make test", "make test"},
		{"a variable is no target", map[string]string{"Makefile": "test := 1\n", "a.c": "1"}, "a.c", "", ""},
		{"no setup", map[string]string{"p.js": "1", "test.py.txt": "1"}, "p.js", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newLab(t, c.files)
			all := false
			for _, name := range strings.Fields(c.changed) {
				rest, plus := strings.CutPrefix(name, "+")
				all = all || plus
				if gone, ok := strings.CutPrefix(rest, "-"); ok {
					l.remove(gone)
				} else {
					l.put(rest, c.files[rest]+"\n") // A new line changes the content and not its meaning.
				}
			}
			x, text := l.next(all)
			if x == nil {
				if c.command != "" || !strings.HasPrefix(text, "Check result: no tests found\n") {
					t.Fatalf("nothing to run: %s", text)
				}
				return
			}
			if x.Command != c.command || x.Label != c.label {
				t.Fatalf("%s: %s\nwant %s: %s", x.Label, x.Command, c.label, c.command)
			}
		})
	}
}

func TestTheScriptOfNodeGetsOurReporter(t *testing.T) {
	l := newLab(t, map[string]string{"package.json": `{"scripts":{"test":"node --test --test-concurrency=1 \"t/*.js\""}}`, "a.js": "1"})
	l.put("a.js", "2")
	x, _ := l.next(false)
	command, reporter, ok := strings.Cut(x.Command, " --test-reporter='data:text/javascript,")
	encoded, rest, _ := strings.Cut(reporter, "' ")
	if !ok || !strings.HasSuffix(command, "node --test") || rest != `--test-concurrency=1 "t/*.js"` || !x.all || strings.ContainsAny(encoded, " '\"`") {
		t.Fatalf("%s", x.Command)
	}
}

// The name of a file is text, whatever it looks like.
func TestAFileNameIsOneWordForTheShell(t *testing.T) {
	for _, name := range []string{"a b.js", "a'$(touch pwned).js", "-rf", "`id`;.js", "a\nb.js", `\'.js`} {
		out, err := exec.Command("/bin/sh", "-c", "printf %s "+quote(name)).Output()
		if err != nil || string(out) != "./"+name {
			t.Errorf("%q became %q, %v", name, out, err)
		}
	}
}

func TestTheOwnersCommandRunsForEveryFile(t *testing.T) {
	l := newLab(t, map[string]string{"go.mod": goModule, "a.go": "package a", "deploy/k8s.yaml": "1"})
	l.setup.Owner = "cd web && ./run-tests"
	l.put("deploy/k8s.yaml", "2")
	x, _ := l.next(false)
	if x.Command != l.setup.Owner || !x.all || !slices.Equal(x.files, []string{"deploy/k8s.yaml"}) {
		t.Fatalf("%q %v", x.Command, x.files)
	}
	checkpoint.Open(l.ws).SetOff(true) // Then there is no list of files, and his command is all that can run.
	defer checkpoint.Open(l.ws).SetOff(false)
	if x, _ = l.next(false); x.Command != l.setup.Owner {
		t.Fatalf("%q", x.Command)
	}
	if err := x.Begin("x/task-1"); err != nil {
		t.Fatal(err)
	}
	if text := x.Finish(End{Output: []byte("fine")}, nil); !strings.HasPrefix(text, "Check result: no failures\n") {
		t.Fatal(text)
	}
	if x, _ = l.next(false); x == nil {
		t.Fatal("without a list of files, nobody knows that nothing changed")
	}
	l.setup.Owner = ""
	if _, _, err := l.r.Next(false, l.setup); err == nil || !strings.Contains(err.Error(), "run_command") {
		t.Fatal(err)
	}
}

func TestMissingPackagesAreNamed(t *testing.T) {
	l := newLab(t, map[string]string{"web/package.json": `{"scripts":{"test":"vitest"},"devDependencies":{"vitest":"4"}}`, "web/a.ts": "1", "pnpm-lock.yaml": "x"})
	l.put("web/a.ts", "2")
	x, _ := l.next(false)
	_ = x.Begin("x/task-1")
	text := x.Finish(End{Code: 127, Output: []byte("sh: vitest: command not found")}, nil)
	if !strings.Contains(text, "tests did not start") || !strings.Contains(text, "pnpm install --frozen-lockfile") || !strings.Contains(text, "command not found") {
		t.Fatal(text)
	}
	l.put("node_modules/vitest/package.json", "{}")
	if x, _ = l.next(false); x.outcome.Hint != "" {
		t.Fatal(x.outcome.Hint)
	}
}
