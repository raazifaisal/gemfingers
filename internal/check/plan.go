package check

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/build"
	"io"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gemfingers/internal/checkpoint"
	"gemfingers/internal/rootfs"
)

const (
	maxManifest = 1 << 20
	maxSelected = 50 // With more changed files, all tests run.
)

// project is a part of the workspace that has its own tests.
type project struct{ dir, kind string }

const (
	kindGo     = "go"
	kindJS     = "js"
	kindPython = "python"
	kindMake   = "make"
	kindOwner  = "owner"
)

// manifests say where a project starts. The order counts in a folder with two.
var manifests = []struct {
	kind  string
	names []string
}{
	{kindGo, []string{"go.mod"}},
	{kindJS, []string{"package.json"}},
	{kindPython, []string{"pyproject.toml", "setup.py", "setup.cfg", "pytest.ini", "tox.ini", "requirements.txt", "Pipfile"}},
}

var (
	languages = map[string]string{
		".go": kindGo,
		".js": kindJS, ".mjs": kindJS, ".cjs": kindJS, ".jsx": kindJS, ".ts": kindJS, ".mts": kindJS, ".cts": kindJS, ".tsx": kindJS,
		".vue": kindJS, ".svelte": kindJS,
		".py": kindPython, ".pyi": kindPython,
	}
	// settings change what the tests do, so all of them run.
	settings = map[string]string{
		"go.mod": kindGo, "go.sum": kindGo, "go.work": kindGo, "go.work.sum": kindGo,
		"package.json": kindJS, "package-lock.json": kindJS, "pnpm-lock.yaml": kindJS, "yarn.lock": kindJS, ".babelrc": kindJS,
		"pyproject.toml": kindPython, "setup.py": kindPython, "setup.cfg": kindPython, "pytest.ini": kindPython, "tox.ini": kindPython,
		"requirements.txt": kindPython, "Pipfile": kindPython, "Pipfile.lock": kindPython, "uv.lock": kindPython, "poetry.lock": kindPython,
	}
	jsSetting = regexp.MustCompile(`^((vitest|vite|jest|babel)\.(config|setup|workspace)\..*|[tj]sconfig.*\.json)$`)
	testFile  = regexp.MustCompile(`(_test\.go|\.(test|spec)\.[a-z]+|^test([_A-Z0-9].*|s)?\.py|_test\.py|^conftest\.py)$`)
	// unittest takes only these names, and it does not run tests in the style of pytest.
	unittestName = regexp.MustCompile(`^test\w*\.py$`)
	pytestDef    = regexp.MustCompile(`(?m)^(?:async )?def test`)
	pytestClass  = regexp.MustCompile(`(?m)^class Test\w*(?:\(\))?:`)
	// documents never count as a change, or a new line in a README would make the
	// last result look old.
	documents = map[string]bool{
		".md": true, ".txt": true, ".rst": true, ".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".svg": true,
		".webp": true, ".pdf": true, ".log": true,
	}
	makeTest = regexp.MustCompile(`(?m)^test[ \t]*:([^=]|$)`)
)

func isSetting(name string) bool {
	base := path.Base(name)
	return settings[base] != "" || jsSetting.MatchString(base)
}

func isTest(name string) bool { return testFile.MatchString(path.Base(name)) }

func language(name string) string {
	if kind := settings[path.Base(name)]; kind != "" {
		return kind
	}
	return languages[path.Ext(name)]
}

// inTestdata is true for files that tests read and that are no project themselves.
func inTestdata(name string) bool { return slices.Contains(strings.Split(name, "/"), "testdata") }

func matters(name string) bool {
	return !documents[strings.ToLower(path.Ext(name))] || language(name) != "" || inTestdata(name)
}

func inside(name, dir string) bool { return dir == "." || strings.HasPrefix(name, dir+"/") }

func relative(name, dir string) string {
	switch {
	case dir == ".":
		return name
	case name == dir:
		return "."
	}
	return strings.TrimPrefix(name, dir+"/")
}

// quote makes one word for the shell. The "./" in front keeps a name that starts
// with "-" from being an option.
func quote(name string) string {
	return "'" + strings.ReplaceAll("./"+name, "'", `'\''`) + "'"
}

// layout knows which tests belong to which file. It goes by the names in a
// checkpoint, so ignored and generated folders are never searched. It reads only
// manifests.
type layout struct {
	files  checkpoint.Files
	root   *os.Root
	owner  string // The command that the owner set.
	python string // The program for a project without its own.

	nearest map[project]project // By folder and kind. An empty project means none.
	scripts map[string]string   // The test script of each folder with a package.json.
	loose   *bool               // There are Python tests in a workspace without a manifest.
	made    *bool               // The Makefile at the top has a target "test".
	all     map[project]bool
}

func (l *layout) read(name string) []byte {
	raw, _ := rootfs.ReadFile(l.root, name, maxManifest)
	return raw
}

// exists looks at the disk, because node_modules and .venv are in no checkpoint.
func (l *layout) exists(name string) bool {
	_, err := l.root.Lstat(filepath.FromSlash(name))
	return err == nil
}

// projectOf finds the tests for a file: the nearest project in its own language,
// and for a file without a language, such as data, the nearest one of any kind.
// Tests in another language say nothing about a program.
func (l *layout) projectOf(name string) (p project, ok bool) {
	if l.owner != "" {
		return project{".", kindOwner}, true
	}
	if p = l.above(path.Dir(name), language(name)); p.kind == "" && l.hasMakefile() {
		p = project{".", kindMake}
	}
	return p, p.kind != ""
}

func (l *layout) above(dir, kind string) (p project) {
	key := project{dir, kind}
	if p, known := l.nearest[key]; known {
		return p
	}
	switch p = (project{dir, l.kindAt(dir, kind)}); {
	case p.kind != "":
	case dir != ".":
		p = l.above(path.Dir(dir), kind)
	case kind != kindGo && kind != kindJS && l.hasLooseTests():
		p = project{".", kindPython}
	default:
		p = project{}
	}
	l.nearest[key] = p
	return p
}

func (l *layout) kindAt(dir, kind string) string {
	if inTestdata(dir) {
		return ""
	}
	for _, m := range manifests {
		if kind != "" && kind != m.kind {
			continue
		}
		for _, name := range m.names {
			if l.files.Has(path.Join(dir, name)) && (m.kind != kindJS || l.script(dir) != "") {
				return m.kind
			}
		}
	}
	return ""
}

func (l *layout) hasLooseTests() bool {
	if l.loose == nil {
		found := false
		for name := range l.files.Names() {
			if path.Ext(name) == ".py" && isTest(name) && !inTestdata(name) {
				found = true
				break
			}
		}
		l.loose = &found
	}
	return *l.loose
}

func (l *layout) hasMakefile() bool {
	if l.made == nil {
		found := false
		for _, name := range []string{"GNUmakefile", "makefile", "Makefile"} { // The order of make.
			if l.files.Has(name) {
				found = makeTest.Match(l.read(name))
				break
			}
		}
		l.made = &found
	}
	return *l.made
}

type packageJSON struct {
	Scripts                       map[string]string
	Dependencies, DevDependencies map[string]any
}

func (l *layout) packageJSON(dir string) (p packageJSON) {
	_ = json.Unmarshal(l.read(path.Join(dir, "package.json")), &p)
	return p
}

// script is the test script of a package. "npm init" writes one that only fails.
func (l *layout) script(dir string) string {
	text, known := l.scripts[dir]
	if !known {
		if text = strings.TrimSpace(l.packageJSON(dir).Scripts["test"]); strings.Contains(text, "no test specified") {
			text = ""
		}
		l.scripts[dir] = text
	}
	return text
}

// projects lists every project that has a file in the workspace.
func (l *layout) projects() map[project]bool {
	if l.all == nil {
		l.all = map[project]bool{}
		for name := range l.files.Names() {
			if matters(name) {
				if p, ok := l.projectOf(name); ok {
					l.all[p] = true
				}
			}
		}
	}
	return l.all
}

// Plan is one run of the tests of one project.
type Plan struct {
	Command string // Empty when no test can belong to the changed files.
	Label   string // Such as "vitest (web)".
	project
	files   []string // The changed files that a pass covers.
	missed  []string // The changed files that no test of this run can see.
	tests   []string // The changed test files, when the report names the files that ran.
	all     bool
	reader  string
	outcome Outcome // What is known before the run.
}

func (l *layout) plan(p project, files []string, all bool) Plan {
	x := Plan{project: p, files: files, all: all || len(files) == 0 || len(files) > maxSelected || slices.ContainsFunc(files, isSetting)}
	switch p.kind {
	case kindGo:
		l.planGo(&x)
	case kindJS:
		l.planJS(&x)
	case kindPython:
		l.planPython(&x)
	case kindMake:
		x.all, x.outcome.Runner, x.Command = true, "make test", "make test"
	case kindOwner:
		x.all, x.outcome.Runner, x.Command = true, "The owner's check-command", l.owner
	}
	if x.all && x.outcome.Scope == "" && p.kind != kindOwner {
		x.outcome.Scope = "all tests"
	}
	x.Label = x.outcome.Runner
	if p.dir != "." {
		x.Label += " (" + p.dir + ")"
		x.outcome.Scope += " (" + p.dir + ")"
		if x.Command != "" {
			x.Command = "cd " + quote(p.dir) + " && " + x.Command
		}
	}
	return x
}

func (x Plan) quoted() string {
	var words []string
	for _, name := range x.files {
		words = append(words, quote(relative(name, x.dir)))
	}
	return strings.Join(words, " ")
}

// miss moves the changed files that no test of this run can see out of files.
func (x *Plan) miss(unseen func(name string) bool) {
	files := x.files
	x.files = nil
	for _, name := range files {
		if unseen(name) {
			x.missed = append(x.missed, name)
		} else {
			x.files = append(x.files, name)
		}
	}
}

// goTest takes no old result from the cache of go: go does not notice a changed
// file that only a program reads which the test starts.
const goTest = "go test -json -count=1 "

// planGo tests the packages with changed files. A file that no package holds,
// such as a .yaml or one in testdata, belongs to the nearest folder above it with
// Go files. "go test" ends with an error for a folder without them.
func (l *layout) planGo(x *Plan) {
	x.outcome.Runner, x.reader = "go test", "go"
	folders, tested := l.goFolders(x.project)
	selected := map[string]bool{}
	x.miss(func(name string) bool { // For another system, or behind a build tag.
		return path.Ext(name) == ".go" && l.files.Has(name) && !inTestdata(name) && !l.builds(name)
	})
	bare := map[string]bool{} // Files in packages without tests.
	for _, name := range x.files {
		if path.Ext(name) == ".go" && !l.files.Has(name) && !folders[path.Dir(name)] && !inTestdata(name) {
			x.all = true // A package is gone, and those that use it are not known.
		}
		for dir := path.Dir(name); ; dir = path.Dir(dir) {
			if folders[dir] {
				selected[quote(relative(dir, x.dir))] = true
				bare[name] = !tested[dir]
				break
			}
			if dir == x.dir || dir == "." {
				break
			}
		}
	}
	if x.all = x.all || len(selected) == len(folders); x.all {
		x.outcome.Scope = "all " + Tally{Unit: "package"}.count(len(folders))
		x.Command = goTest + "./... 1>&3"
		return
	}
	x.miss(func(name string) bool { return bare[name] }) // With all packages, the tests of another one can use them.
	x.outcome.Scope = fmt.Sprintf("%d of %d packages: those with changes", len(selected), len(folders))
	x.outcome.Partial = "Packages that use them were not tested; All true tests everything."
	if len(selected) > 0 {
		x.Command = goTest + strings.Join(slices.Sorted(maps.Keys(selected)), " ") + " 1>&3"
	}
}

// builds reports whether go uses a file on this system.
func (l *layout) builds(name string) bool {
	about := build.Default
	about.CgoEnabled = true // Of the owner's compiler, not of this program.
	about.OpenFile = func(name string) (io.ReadCloser, error) { return rootfs.Open(l.root, filepath.ToSlash(name)) }
	ok, err := about.MatchFile(path.Dir(name), path.Base(name))
	return ok || err != nil
}

// goFolders lists the folders that "./..." names and that hold a file for this
// system, and which of them hold a test. "go test" ends with an error, which is no
// failed test, for a folder whose files are all for other systems or have
// "//go:build ignore".
func (l *layout) goFolders(p project) (folders, tested map[string]bool) {
	folders, tested = map[string]bool{}, map[string]bool{}
	for name := range l.files.Names() {
		dir, test := path.Dir(name), strings.HasSuffix(name, "_test.go")
		if path.Ext(name) != ".go" || folders[dir] && (!test || tested[dir]) || !inside(name, p.dir) || l.above(dir, kindGo) != p {
			continue
		}
		hidden := slices.ContainsFunc(strings.Split(relative(dir, p.dir), "/"), func(part string) bool {
			return part == "testdata" || part == "vendor" || part[0] == '_' || part[0] == '.' && part != "."
		})
		if hidden {
			continue
		}
		if l.builds(name) {
			folders[dir] = true
			tested[dir] = tested[dir] || test
		}
	}
	return folders, tested
}

// simpleScript is one command that starts a runner directly. Then the server
// calls the runner itself, because npm does not pass the pipe for the report on.
var simpleScript = regexp.MustCompile(`^((?:[A-Za-z_][A-Za-z0-9_]*=[^\s"']*\s+)*)(vitest|jest|node)((?:\s.*)?)$`)

func (l *layout) planJS(x *Plan) {
	about, script := l.packageJSON(x.dir), l.script(x.dir)
	manager := l.manager(x.dir)
	if len(about.Dependencies)+len(about.DevDependencies) > 0 && l.upwards(x.dir, "node_modules") == "" {
		x.outcome.Hint = "node_modules is missing. Install the packages first: " + map[string]string{
			"npm": "npm ci", "pnpm": "pnpm install --frozen-lockfile", "yarn": "yarn install --frozen-lockfile"}[manager] + "."
	}
	// The runner does not know a deleted file, and jest says nothing about it.
	gone := slices.ContainsFunc(x.files, func(name string) bool { return !l.files.Has(name) })
	parts := simpleScript.FindStringSubmatch(script)
	if parts != nil && !strings.ContainsAny(script, "&|;<>$()`#\\\n\r") && about.Scripts["pretest"]+about.Scripts["posttest"] == "" {
		words := strings.Fields(parts[3])
		if l.callRunner(x, parts[2], words, gone) {
			for _, name := range x.files {
				if isTest(name) && language(name) == language("a.js") && !inTestdata(name) && l.files.Has(name) {
					x.tests = append(x.tests, name)
				}
			}
			x.Command = "CI=true PATH=\"" + strings.Join(binFolders(x.dir), ":") + ":$PATH\" " + parts[1] + x.Command
			return
		}
	}
	x.all, x.outcome.Runner, x.Command = true, manager+" test", "CI=true npm_config_logs_max=0 "+manager+" test"
}

// callRunner makes the command for a runner whose report the server can read. It
// is false when the script does something else with the runner.
func (l *layout) callRunner(x *Plan, runner string, words []string, gone bool) bool {
	other := func(flags ...string) bool {
		return slices.ContainsFunc(words, func(word string) bool {
			name, _, _ := strings.Cut(word, "=")
			return slices.Contains(flags, name)
		})
	}
	x.outcome.Runner = runner
	switch runner {
	case "node":
		at := slices.Index(words, "--test")
		if at < 0 || other("--test-reporter", "--test-reporter-destination", "--watch") {
			return false
		}
		x.all, x.reader, x.outcome.Runner = true, "node", "node --test"
		words = slices.Insert(words, at+1, "--test-reporter='data:text/javascript,"+url.PathEscape(nodeReporter)+"'")
		x.Command = "node " + strings.Join(words, " ")
		return true
	case "vitest":
		if len(words) > 0 && slices.Contains([]string{"watch", "dev", "related", "bench", "typecheck", "list", "init"}, words[0]) ||
			other("--reporter", "--outputFile", "--watch", "-w", "--ui") {
			return false
		}
		if len(words) > 0 && words[0] == "run" {
			words = words[1:]
		}
		words = slices.DeleteFunc(words, func(word string) bool { return word == "--run" })
	case "jest":
		if other("--json", "--outputFile", "--reporters", "--watch", "--watchAll", "--findRelatedTests") {
			return false
		}
	}
	x.reader = "jest"
	x.all = x.all || gone || namesTests(words)
	flags := ""
	if len(words) > 0 {
		flags = " " + strings.Join(words, " ")
	}
	switch {
	case runner == "vitest" && x.all:
		x.Command = "vitest run" + flags + " --coverage.enabled=false --reporter=json --outputFile=/dev/fd/3"
	case runner == "vitest":
		x.Command = "vitest related --run" + flags + " --coverage.enabled=false --reporter=json --outputFile=/dev/fd/3 " + x.quoted()
	default:
		x.Command = "jest" + flags + " --json --outputFile=/dev/fd/3 --passWithNoTests --coverage=false"
		if !x.all {
			x.Command += " --findRelatedTests " + x.quoted()
		}
	}
	if !x.all {
		x.outcome.Scope = "tests related to " + Tally{Unit: "changed file"}.count(len(x.files))
		x.outcome.Partial = "The runner does not say when no test uses one of them; All true tests everything."
	}
	return true
}

// namesTests reports whether the script itself chooses test files. Then its
// choice stays. A word after an option without "=" can be the value of it.
func namesTests(words []string) bool {
	for i, word := range words {
		if !strings.HasPrefix(word, "-") && (i == 0 || !strings.HasPrefix(words[i-1], "-") || strings.Contains(words[i-1], "=")) {
			return true
		}
	}
	return false
}

// binFolders are the places where npm looks for the programs of packages.
func binFolders(dir string) []string {
	folders := []string{"$PWD/node_modules/.bin"}
	for up := "$PWD/.."; dir != "."; dir, up = path.Dir(dir), up+"/.." {
		folders = append(folders, up+"/node_modules/.bin")
	}
	return folders
}

func (l *layout) manager(dir string) string {
	for ; ; dir = path.Dir(dir) {
		switch {
		case l.files.Has(path.Join(dir, "package-lock.json")):
			return "npm"
		case l.files.Has(path.Join(dir, "pnpm-lock.yaml")):
			return "pnpm"
		case l.files.Has(path.Join(dir, "yarn.lock")):
			return "yarn"
		case dir == ".":
			return "npm"
		}
	}
}

// upwards finds name in dir or in a folder above it.
func (l *layout) upwards(dir, name string) string {
	for ; ; dir = path.Dir(dir) {
		if found := path.Join(dir, name); l.exists(found) {
			return found
		}
		if dir == "." {
			return ""
		}
	}
}

// planPython always runs all tests. A guess by the name of a file would give a
// pass that never touched the change.
func (l *layout) planPython(x *Plan) {
	x.all = true
	python, venv := l.python, ""
	if python == "" {
		python = "python3"
	}
	for _, name := range []string{".venv", "venv"} {
		if venv = l.upwards(x.dir, name+"/bin/python"); venv != "" {
			if from, err := filepath.Rel(x.dir, venv); err == nil {
				python = filepath.ToSlash(from)
			}
			venv = path.Dir(path.Dir(venv))
			break
		}
	}
	// Without the last variable, Python can take the compiled file of an edit
	// that was made in the same second.
	start := "PYTHONDONTWRITEBYTECODE=1 '" + strings.ReplaceAll(python, "'", `'\''`) + "' "
	if l.usesPytest(x.dir, venv) {
		x.outcome.Runner, x.reader = "pytest", "junit"
		x.Command = start + "-m pytest -q --junitxml=/dev/fd/3"
		return
	}
	x.outcome.Runner, x.reader, x.Command = "unittest", "unittest", start+"-c '"+unittestRunner+"'"
	folder := l.testFolder(x.dir)
	if folder != "" {
		x.Command += " discover -s " + folder
	}
	if lost := l.unfound(x.project, path.Join(x.dir, folder)); len(lost) > 0 {
		x.outcome.Scope = "all tests that it finds"
		x.outcome.Doubt = "These test files did not run: " + list(lost, 5) + ". unittest looks only into folders with an __init__.py, only at names such as test_x.py, and only at classes of unittest.TestCase. The owner can name another command: gemfingers config set check-command=\"make test\""
		x.miss(func(name string) bool { return slices.Contains(lost, name) })
	}
}

// unfound names the test files that unittest does not run from the folder start.
func (l *layout) unfound(p project, start string) (names []string) {
	for name := range l.files.Names() {
		if path.Ext(name) != ".py" || !isTest(name) || inTestdata(name) || !inside(name, p.dir) {
			continue
		}
		if of, _ := l.projectOf(name); of != p {
			continue
		}
		found := inside(name, start) && unittestName.MatchString(path.Base(name))
		for dir := path.Dir(name); found && dir != start; dir = path.Dir(dir) {
			found = l.files.Has(path.Join(dir, "__init__.py"))
		}
		text := l.read(name)
		if !found || pytestDef.Match(text) || pytestClass.Match(text) && !bytes.Contains(text, []byte("TestCase")) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func (l *layout) usesPytest(dir, venv string) bool {
	if venv != "" {
		if lib, err := rootfs.Open(l.root, path.Join(venv, "lib")); err == nil {
			defer lib.Close()
			versions, _ := lib.Readdirnames(-1)
			for _, version := range versions {
				if l.exists(path.Join(venv, "lib", version, "site-packages/pytest")) {
					return true
				}
			}
		}
	}
	if l.files.Has(path.Join(dir, "pytest.ini")) {
		return true
	}
	for name, section := range map[string]string{"pyproject.toml": "[tool.pytest", "setup.cfg": "[tool:pytest]", "tox.ini": "[pytest]"} {
		if bytes.Contains(l.read(path.Join(dir, name)), []byte(section)) {
			return true
		}
	}
	for name := range l.files.Names() {
		if path.Base(name) == "conftest.py" && inside(name, dir) {
			return true
		}
	}
	return false
}

// testFolder names the folder that unittest must be told, because without an
// __init__.py it does not look into it.
func (l *layout) testFolder(dir string) string {
	found := ""
	for name := range l.files.Names() {
		base := path.Base(name)
		if !strings.HasPrefix(base, "test") || path.Ext(base) != ".py" || !inside(name, dir) {
			continue
		}
		switch folder := relative(path.Dir(name), dir); folder {
		case ".":
			return ""
		case "tests", "test":
			if !l.files.Has(path.Join(dir, folder, "__init__.py")) {
				found = max(found, folder)
			}
		}
	}
	return found
}
