package codemode

import (
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

func TestValidateBlocksImportsAndPrivateNames(t *testing.T) {
	for _, code := range []string{
		"import os\nreturn os.name",
		"return __import__('os').name",
		"return tools.read_file.__closure__",
		"return tools._runtime",
		"return (1).__class__",
	} {
		if err := Validate(code); err == nil {
			t.Fatalf("expected rejection for %q", code)
		}
	}
	if err := Validate("return json.loads(json.dumps({'ok': True}))"); err != nil {
		t.Fatal(err)
	}
}

func TestExecJSONRoundTrip(t *testing.T) {
	got, err := Exec("return json.loads(json.dumps({'ok': True}))", func(string, map[string]any) (map[string]any, error) {
		t.Fatal("no tool call expected")
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	obj, ok := got.(map[string]any)
	if !ok || obj["ok"] != true {
		t.Fatalf("got %#v", got)
	}
}

func TestFStringConversionMatchesCPython310(t *testing.T) {
	// ubuntu-22.04's python3 is 3.10. It rejects whitespace between a conversion
	// flag and the closing brace: f'{ "ab" !r }' is "f-string: expecting '}'".
	// Python 3.12 accepts that form. CI runs the parity test on 3.10.
	for _, code := range []string{
		`return f'{ "ab" !r }'`,
		`return f'{x!r }'`,
		`return f'{x !r }'`,
	} {
		if _, err := execRepr(code); err == nil || !strings.Contains(err.Error(), "f-string: expecting '}'") {
			t.Fatalf("%q: got %v", code, err)
		}
	}
	got, err := execRepr(`return f'{"ab"!r}'`)
	if err != nil || got != `"'ab'"` {
		t.Fatalf("tight conversion: %v %q", err, got)
	}
	got, err = execRepr(`return f'{1!=2}'`)
	if err != nil || got != "'True'" {
		t.Fatalf("!= inside f-string: %v %q", err, got)
	}
}

func TestPrintSendsALogLine(t *testing.T) {
	var lines []string
	got, err := ExecLogged("print('hi', 1)\nreturn 2\n", func(string, map[string]any) (map[string]any, error) {
		t.Fatal("no tool call expected")
		return nil, nil
	}, func(line string) { lines = append(lines, line) })
	if err != nil {
		t.Fatal(err)
	}
	if got != 2 || len(lines) != 1 || lines[0] != "hi 1" {
		t.Fatalf("got %#v logs %#v", got, lines)
	}
}

func TestExecAwaitsTools(t *testing.T) {
	for _, call := range []string{"{'Path': '/tmp/a'}", "Path='/tmp/a'"} {
		got, err := Exec("found = await tools.read_file("+call+")\nreturn found['text']\n", func(name string, args map[string]any) (map[string]any, error) {
			if name != "read_file" || len(args) != 1 || args["Path"] != "/tmp/a" {
				t.Fatalf("call %s %#v", name, args)
			}
			return map[string]any{"text": "hello", "isError": false}, nil
		})
		if err != nil || got != "hello" {
			t.Fatalf("%s: got %#v, %v", call, got, err)
		}
	}
}

// TestUnsupportedPythonIsRefused lists what execute does not have. Each use must
// end in an error that names it, never in a wrong result.
func TestUnsupportedPythonIsRefused(t *testing.T) {
	for code, want := range map[string]string{
		"class A:\n    pass\nreturn A()":                       "class",
		"with open('a') as f:\n    pass":                       "with",
		"match 1:\n    case 1:\n        return 2":              "match",
		"def f():\n    yield 1\nreturn list(f())":              "yield",
		"xs = [1]\ndel xs[0]\nreturn xs":                       "del",
		"if (n := 5) > 3:\n    return n":                       ":=",
		"@f\ndef g():\n    pass":                               "decorator",
		"def f(*args):\n    return args\nreturn f(1)":          "*",
		"def f(**kw):\n    return kw\nreturn f(a=1)":           "*",
		"xs = [1, 2]\nreturn max(*xs)":                         "starred",
		"return {**{'a': 1}}":                                  "**",
		"a, *b = [1, 2, 3]\nreturn b":                          "*",
		"return b'abc'":                                        "bytes",
		"return '\\N{BULLET}'":                                 "\\N",
		"return 3j":                                            "3j",
		"import os":                                            "import",
		"x = {}\nx.a = 1":                                      "attribute",
		"async for x in y:\n    pass":                          "async for",
		"async with x:\n    pass":                              "async with",
		"return [x async for x in y]":                          "async",
		"return range(10)[2:5]":                                "range",
		"return open('/etc/passwd').read()":                    "open",
		"return eval('1')":                                     "eval",
		"return hash('a')":                                     "hash",
		"return bytes(3)":                                      "bytes",
		"return complex(1, 2)":                                 "complex",
		"return re.compile('a b', re.X)":                       "X",
		"return re.sub('(?P<a>x)(?(a)y|z)', '', 'xy')":         "position",
		"return (-8) ** 0.5":                                   "complex",
		"return '{0.__class__}'.format(1)":                     "__class__",
		"return '{0.real}'.format(1)":                          "real",
		"return f'{1:{(1).__class__}}'":                        "__class__",
		"return f'{(1).__class__}'":                            "__class__",
		"return math.sqrt(2)":                                  "math",
		"return 1 << 100000000":                                "bits",
		"return 2 ** 100000000":                                "bits",
		"return (2 ** 1000000) ** 2":                           "bits",
		"n = 3\nwhile True:\n    n = n * n":                    "bits",
		"return int('9' * 400000)":                             "bits",
		"return 10 ** -400000000 + 10 ** 400000000":            "bits",
		"return '%s %s' % (1,)":                                "not enough arguments",
		"return enumerate([1], first=3)":                       "first",
		"return sorted([1], revers=True)":                      "revers",
		"return json.dumps({}, indnt=1)":                       "indnt",
		"return ''.split(',', max_split=1)":                    "max_split",
		"return tools.read_file({'Path': '/a'}, Path='/b')":    "not both",
		"return tools.read_file('/a')":                         "must be a dict",
		"return await tools.read_file({'Path': float('nan')})": "JSON",
		"return float('inf')":                                  "JSON",
		"return {1, 2}":                                        "JSON",
		"return lambda: 1":                                     "JSON",
	} {
		got, err := Exec(code, func(string, map[string]any) (map[string]any, error) {
			return map[string]any{"text": "called", "isError": false}, nil
		})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: want an error with %q, got %v, %v", code, want, got, err)
		}
	}
}

func TestErrorsNameTheTypeAndTheLine(t *testing.T) {
	for code, want := range map[string]string{
		"x = 1\ny = {}\nreturn y['a']":                      "KeyError: 'a' (line 3)",
		"def f():\n    return 1 + 'a'\n\nx = 1\nreturn f()": "TypeError: unsupported operand type(s) for +: 'int' and 'str' (line 2)",
		"x = 1\nraise ValueError('no ' + str(x))":           "ValueError: no 1 (line 2)",
		"x = [1,\n  2]\nreturn x[5]":                        "IndexError: list index out of range (line 3)",
		"n = 0\ndef f():\n    n += 1\nf()":                  "UnboundLocalError: variable 'n' is used before it has a value; a function that changes an outer variable needs nonlocal n (line 3)",
		"return undefined_name":                             "NameError: name 'undefined_name' is not defined (line 1)",
	} {
		if _, err := Exec(code, nil); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%q: want %q, got %v", code, want, err)
		}
	}
}

func TestPrintAndForgottenAwait(t *testing.T) {
	var lines []string
	called := 0
	_, err := ExecLogged("print('a', 'b', sep='-', end='!')\nprint()\nprint(1.0, None, [1, 'x'])\ntools.write_file({'Path': '/a'})\n",
		func(string, map[string]any) (map[string]any, error) { called++; return nil, nil },
		func(line string) { lines = append(lines, line) })
	if err != nil || called != 0 {
		t.Fatal(err, called)
	}
	text := strings.Join(lines, "\n")
	if !strings.HasPrefix(text, "a-b!\n") || !strings.Contains(text, "1.0 None [1, 'x']") {
		t.Errorf("print: %q", lines)
	}
	if last := lines[len(lines)-1]; !strings.Contains(last, "await") || !strings.Contains(last, "write_file") {
		t.Errorf("no warning about the call that never ran: %q", lines)
	}
}

// nestedFStrings puts depth f-strings into each other.
func nestedFStrings(depth int) string {
	return strings.Repeat(`f"{`, depth) + "1" + strings.Repeat(`}"`, depth)
}

func TestNestedFStringsHaveALimit(t *testing.T) {
	if got, err := Exec("return "+nestedFStrings(8), nil); err != nil || got != "1" {
		t.Errorf("8 f-strings in each other: %v %v", got, err)
	}
	if err := Validate(nestedFStrings(9)); err == nil || !strings.Contains(err.Error(), "f-string expression is too deeply nested") {
		t.Errorf("9 f-strings in each other: %v", err)
	}
}

// The server checks the code itself, and a stack overflow there ends the whole
// server. So no code of the largest size may need a deep stack.
func TestCodeCannotOverflowTheStackOfTheServer(t *testing.T) {
	const size = 3_000_000
	defer debug.SetMaxStack(debug.SetMaxStack(16 << 20))
	defer debug.SetMemoryLimit(debug.SetMemoryLimit(150 << 20)) // Only to be kind to the computer.
	blocks := &strings.Builder{}
	for i := 0; blocks.Len() < size; i++ {
		blocks.WriteString(strings.Repeat(" ", i) + "if a:\n")
	}
	for _, shape := range []struct{ head, unit, tail string }{
		{"", `f"{`, ""},
		{"", `f"{f'{`, ""},
		{"", `rf'''{`, ""},
		{"", `f"{a:{`, ""},
		{"", `f"{a:{f"{b:{`, ""},
		{`f"`, "{a:", ""},
		{`f"`, "{a:{b}}", `"`},
		{`f"`, "{a}", `"`},
		{`f"{`, "(", `}"`},
		{`f"{ `, "{", `}"`},
		{`f"{`, "a + ", `a}"`},
		{`f"{`, "'' ", `}"`},
		{"", "(", ""},
		{"", "[", ""},
		{"", "{", ""},
		{"", "()", ""},
		{"", "f(", ""},
		{"", "a[", ""},
		{"", "a.", ""},
		{"", "a + ", ""},
		{"", "a ** ", ""},
		{"", "a < ", ""},
		{"", "a and ", ""},
		{"", "not ", ""},
		{"", "-", ""},
		{"", "lambda: ", ""},
		{"", "a if a else ", ""},
		{"", "'' ", ""},
		{"", "from ", ""},
		{"", "\\\n", ""},
		{"if a:\n b\n", "elif a:\n b\n", ""},
		{"", blocks.String(), ""},
	} {
		code := shape.head + strings.Repeat(shape.unit, max(1, size/len(shape.unit))) + shape.tail
		start := time.Now()
		err := Validate(code) // An error is fine, the end of this process is not.
		t.Logf("%.2f s for %.12q: %v", time.Since(start).Seconds(), shape.head+shape.unit, err)
	}
}
