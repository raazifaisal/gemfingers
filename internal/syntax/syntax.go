// Package syntax finds syntax errors in a file that Gemini has just changed. It
// knows Go, JSON, Python, and JavaScript. It says nothing when it is not sure: a
// false error would make Gemini "repair" good code.
package syntax

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/parser"
	"go/scanner"
	"go/token"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Error is one place that the language does not allow. Column 0 is not known.
type Error struct {
	Line, Column int
	Text         string
}

// Result is empty when the file was not checked. That is not the same as valid.
type Result struct {
	By     string // Such as "Python 3.14".
	Errors []Error
}

// Runner starts the programs that know Python and JavaScript. See runtime.Probe.
type Runner interface {
	Probe(argv []string, input []byte) (output string, code int, ok bool)
	NewestPython() string
	FindProgram(name string) string
}

// Check goes by the name of the file.
func Check(run Runner, path string, text []byte) Result {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".go":
		return checkGo(text)
	case ".json":
		return checkJSON(path, text)
	case ".py", ".pyi":
		return checkPython(run, text)
	case ".js":
		return checkJS(run, text, "commonjs", "module")
	case ".cjs":
		return checkJS(run, text, "commonjs")
	case ".mjs":
		return checkJS(run, text, "module")
	}
	return Result{}
}

func checkGo(text []byte) Result {
	r := Result{By: "Go"}
	_, err := parser.ParseFile(token.NewFileSet(), "", text, parser.AllErrors|parser.SkipObjectResolution)
	var list scanner.ErrorList
	if errors.As(err, &list) {
		for _, e := range list {
			r.Errors = append(r.Errors, Error{e.Pos.Line, e.Pos.Column, e.Msg})
		}
	} else if err != nil {
		return Result{}
	}
	return r
}

// checkJSON leaves out files that may have comments although their name says JSON.
func checkJSON(path string, text []byte) Result {
	slashed := filepath.ToSlash(path)
	base := strings.ToLower(filepath.Base(path))
	if strings.HasPrefix(base, "tsconfig") || strings.HasPrefix(base, "jsconfig") || strings.Contains(slashed, "/.vscode/") || strings.Contains(slashed, "/.devcontainer/") {
		return Result{}
	}
	text = bytes.TrimPrefix(text, []byte("\uFEFF"))
	r := Result{By: "JSON"}
	var raw json.RawMessage
	var bad *json.SyntaxError
	if err := json.Unmarshal(text, &raw); err == nil {
		return r
	} else if !errors.As(err, &bad) {
		return Result{}
	}
	at := min(max(0, int(bad.Offset)-1), len(text))
	if at < len(text) && text[at] == '/' { // A comment.
		return Result{}
	}
	before := text[:at]
	// Many tools allow a comma after the last value, and the name does not say so.
	// The files of the package managers never may have one.
	strict := base == "package.json" || base == "package-lock.json" || base == "composer.json"
	if at < len(text) && (text[at] == '}' || text[at] == ']') && bytes.HasSuffix(bytes.TrimSpace(before), []byte(",")) && !strict {
		return Result{}
	}
	r.Errors = []Error{{1 + bytes.Count(before, []byte{'\n'}), at - bytes.LastIndexByte(before, '\n'), bad.Error()}}
	return r
}

// pythonHelper only compiles its input. It never runs it. The last line proves
// that the look was complete.
const pythonHelper = `import sys,warnings
warnings.simplefilter('ignore')
print('%d.%d'%sys.version_info[:2])
try:compile(sys.stdin.buffer.read(),'file','exec',dont_inherit=True)
except SyntaxError as e:print(e.lineno or 1,e.offset or 0,str(e.msg).replace('\n',' '),sep='\t')
print('end')`

var pythonAnswer = regexp.MustCompile(`(?m)^(3\.\d+)\n(?:(\d+)\t(-?\d+)\t(.*)\n)?end\n\z`)

func checkPython(run Runner, text []byte) Result {
	python := run.NewestPython()
	if python == "" {
		return Result{}
	}
	// -I and -S: no module of the project, of the owner, or of a package is loaded.
	out, code, ok := run.Probe([]string{python, "-I", "-S", "-B", "-c", pythonHelper}, text)
	answer := pythonAnswer.FindStringSubmatch(out)
	if !ok || code != 0 || answer == nil {
		return Result{}
	}
	r := Result{By: "Python " + answer[1]}
	if answer[2] != "" {
		line, _ := strconv.Atoi(answer[2])
		column, _ := strconv.Atoi(answer[3])
		r.Errors = []Error{{line, max(0, column), answer[4]}}
	}
	return r
}

var (
	jsPlace = regexp.MustCompile(`(?m)^\[stdin\]:(\d+)$`)
	jsError = regexp.MustCompile(`(?m)^SyntaxError: (.*)$`)
	// jsModule is what CommonJS says about every import and export, also a wrong one.
	jsModule = regexp.MustCompile(`^(Cannot use import statement outside a module|Unexpected token 'export')$`)
)

// checkJS reports an error only when the text is wrong in each of kinds, because
// the name .js says nothing about the kind.
func checkJS(run Runner, text []byte, kinds ...string) Result {
	node := run.FindProgram("node")
	if node == "" || bytes.Contains(text, []byte("@flow")) {
		return Result{}
	}
	r := Result{By: "Node"}
	worst := Error{}
	for _, kind := range kinds {
		out, code, ok := run.Probe([]string{node, "--input-type=" + kind, "--check", "-"}, text)
		if !ok {
			return Result{}
		}
		if code == 0 {
			return r
		}
		place, message := jsPlace.FindStringSubmatch(out), jsError.FindStringSubmatch(out)
		if place == nil || message == nil {
			return Result{}
		}
		line, _ := strconv.Atoi(place[1])
		if message[1] == "Unexpected token '<'" || decorator(text, line) && message[1] == "Invalid or unexpected token" {
			return Result{} // JSX, or a decorator. A build step makes JavaScript of them.
		}
		// The kind that got further is probably the right one.
		if line > worst.Line || line == worst.Line && jsModule.MatchString(worst.Text) {
			worst = Error{Line: line, Text: message[1]}
		}
	}
	r.Errors = []Error{worst}
	return r
}

func decorator(text []byte, line int) bool {
	lines := bytes.SplitN(text, []byte{'\n'}, line+1)
	return line <= len(lines) && bytes.ContainsRune(lines[line-1], '@')
}
