//go:build unix

package codemode

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	goruntime "runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// maxPeak leaves room for the program itself and for what a script allocates
// between two looks of the watchdog. The race detector uses several times more.
var maxPeak = func() int {
	info, _ := debug.ReadBuildInfo()
	for _, s := range info.Settings {
		if s.Key == "-race" && s.Value == "true" {
			return 10 * workerMemory
		}
	}
	return 3 * workerMemory
}()

// runWorker runs code in a real worker process, which has the limits.
func runWorker(t *testing.T, code string) (workerMessage, int) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, workerFlag)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := time.AfterFunc(60*time.Second, func() { cmd.Process.Kill() })
	defer stop.Stop()
	if err := json.NewEncoder(stdin).Encode(map[string]any{"type": "run", "code": code}); err != nil {
		t.Fatal(err)
	}
	var last workerMessage
	lines := bufio.NewScanner(stdout)
	lines.Buffer(nil, 10<<20)
	for lines.Scan() {
		last = workerMessage{}
		if err := json.Unmarshal(lines.Bytes(), &last); err != nil {
			t.Fatal(err)
		}
	}
	stdin.Close()
	_ = cmd.Wait()
	if stderr.Len() > 0 {
		t.Fatalf("the worker crashed:\n%.600s", stderr.String())
	}
	peak := int(cmd.ProcessState.SysUsage().(*syscall.Rusage).Maxrss)
	if goruntime.GOOS != "darwin" {
		peak <<= 10
	}
	return last, peak
}

func TestScriptMemoryIsLimited(t *testing.T) {
	for name, code := range map[string]string{
		"one string":        "return len('x' * 2**31)",
		"bytes in a list":   "xs = []\nwhile True:\n    xs.append('x' * 1000000 + str(len(xs)))",
		"small items":       "xs = []\nwhile True:\n    xs.append(len(xs))",
		"doubled string":    "s = 'ab'\nwhile True:\n    s += s",
		"doubled list":      "xs = [1]\nwhile True:\n    xs = xs + xs",
		"extended list":     "xs = [1]\nwhile True:\n    xs.extend(xs)",
		"list of a range":   "return len(list(range(10**9)))",
		"sorted range":      "return len(sorted(range(10**9)))",
		"set":               "return len(set(range(10**9)))",
		"dict":              "return len({i: i for i in range(10**9)})",
		"comprehension":     "return len([i for i in range(10**9)])",
		"generator to join": "return len(','.join(str(i) for i in range(10**9)))",
		"nested lists":      "xs = []\nwhile True:\n    xs = [xs, xs[:]]",
		"format width":      "return len(f'{1:2000000000}')",
		"percent width":     "return len('%2000000000d' % 1)",
		"rjust":             "return len('x'.rjust(2 * 10**9))",
		"replace":           "return len(('a' * 10**6).replace('a', 'b' * 10**4))",
		"join":              "return len(('b' * 10**6).join('a' * 10**4))",
		"re.sub":            "return len(re.sub('a', 'b' * 10**4, 'a' * 10**6))",
		"split":             "return len(('a ' * 10**7 * 5).split())",
		"findall":           "return len(re.findall('a', 'a' * 10**7 * 8))",
		"expandtabs":        "return len(('\\t' * 10**6).expandtabs(10**4))",
		"json":              "x = ['a' * 10**6] * 5000\nreturn len(json.dumps(x))",
		"repr":              "x = ['a' * 10**6] * 5000\nreturn len(repr(x))",
		"result":            "return ['a' * 10**6] * 5000",
		"print":             "print(['a' * 10**6] * 5000)",
		"big ints":          "xs = []\nn = 1 << 1000000\nwhile True:\n    xs.append(n + len(xs))",
		"slice assignment":  "xs = [1]\nwhile True:\n    xs[:0] = xs",
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			end, peak := runWorker(t, code)
			t.Logf("peak %d MB, %.1f s: %s%s", peak>>20, time.Since(start).Seconds(), end.Error, end.Result)
			if end.Type != "error" || !strings.Contains(end.Error, "MemoryError") {
				t.Errorf("want a MemoryError, got %.200q %.200q", end.Error, end.Result)
			}
			if peak > maxPeak {
				t.Errorf("the script held %d MB", peak>>20)
			}
		})
	}
}

func TestScriptCanCatchMemoryErrorButNotTheLimit(t *testing.T) {
	end, peak := runWorker(t, `
xs = []
refused = 0
for i in range(60):
    try:
        xs.append('x' * 10**7 + str(i))
    except MemoryError:
        refused += 1
return refused`)
	if end.Type != "done" || string(end.Result) < "45" || peak > maxPeak {
		t.Errorf("got %s %s, peak %d MB", end.Result, end.Error, peak>>20)
	}
	end, _ = runWorker(t, `
xs = []
while True:
    try:
        while True:
            xs.append(len(xs))
    except Exception:
        pass`)
	if !strings.Contains(end.Error, "was stopped") {
		t.Errorf("got %+v", end)
	}
}

func TestEndlessRecursionIsAnError(t *testing.T) {
	deep := strings.Repeat("(", 5000) + "1" + strings.Repeat(")", 5000)
	inLists := strings.Repeat("[", 150) + "f(n + 1)" + strings.Repeat("]", 150)
	inNots := strings.Repeat("not ", 150) + "f(n + 1)"
	for code, want := range map[string]string{
		"def f(n):\n    return f(n + 1)\nreturn f(0)":                                                     "RecursionError",
		"async def f(n):\n    return await f(n + 1)\nreturn await f(0)":                                   "RecursionError",
		"f = lambda n: g(n)\ng = lambda n: f(n)\nreturn f(0)":                                             "RecursionError",
		"def f(x):\n    return sorted([1, 2], key=f)\nreturn f(0)":                                        "RecursionError",
		"def f(s):\n    return re.sub('a', f, 'a')\nreturn f(0)":                                          "RecursionError",
		"def f():\n    return [f() for _ in [1]]\nreturn f()":                                             "RecursionError",
		"def f():\n    return f'{f()}'\nreturn f()":                                                       "RecursionError",
		"def f(x):\n    return json.dumps({1, 2}, default=f)\nreturn f(0)":                                "RecursionError",
		"def f():\n    yes = 1\n    try:\n        return f()\n    finally:\n        yes += 1\nreturn f()": "RecursionError",
		"x = []\nfor _ in range(100000):\n    x = [x]\nreturn repr(x)":                                    "RecursionError",
		"x = []\nfor _ in range(100000):\n    x = [x]\nreturn x":                                          "RecursionError",
		"x = []\ny = []\nfor _ in range(100000):\n    x = [x]\n    y = [y]\nreturn x == y":                "RecursionError",
		"x = []\ny = []\nfor _ in range(100000):\n    x = [x]\n    y = [y]\nreturn x < y":                 "RecursionError",
		"x = ()\nfor _ in range(100000):\n    x = (x,)\nreturn hash_of[x]\n":                              "NameError",
		"x = ()\nfor _ in range(100000):\n    x = (x,)\nreturn {x: 1}\n":                                  "RecursionError",
		"return json.loads('[' * 100000 + ']' * 100000)":                                                  "RecursionError",
		"x = []\nx.append(x)\nreturn json.dumps(x)":                                                       "ValueError",
		"x = []\nx.append(x)\nreturn x":                                                                   "ValueError",
		"def f(n):\n    return " + inLists + "\nreturn f(0)":                                              "Error: ",
		"def f(n):\n    return " + inNots + "\nreturn f(0)":                                               "Error: ",
		"return " + deep: "nested",
		"return " + strings.Repeat("-", 9000) + "1":                                                 "nested",
		"return " + strings.Repeat("not ", 9000) + "1":                                              "nested",
		"return " + strings.Repeat("[", 9000):                                                       "nested",
		"return " + strings.Repeat("1 + ", 9000) + "1":                                              "",
		"return " + strings.Repeat("2 ** ", 9000) + "1":                                             "OverflowError",
		"return " + strings.Repeat("lambda: ", 9000) + "1":                                          "nested",
		"x = 1\nreturn x" + strings.Repeat(".a", 9000):                                              "AttributeError",
		"return 1" + strings.Repeat(" if 1 else 2", 9000):                                           "nested",
		"return re.search('" + strings.Repeat("(", 100000) + strings.Repeat(")", 100000) + "', '')": "nested",
		"return re.match('(a|b)*c', 'ab' * 20000)":                                                  "",
		"return re.match('(?:a?)*?b', 'a' * 20000)":                                                 "",
	} {
		start := time.Now()
		end, peak := runWorker(t, code)
		t.Logf("%.1f s, peak %d MB: %.60q", time.Since(start).Seconds(), peak>>20, code)
		if want == "" && end.Type != "done" || !strings.Contains(end.Error, want) {
			t.Errorf("%.80q: want %q, got %s %.300q", code, want, end.Type, end.Error)
		}
		if peak > maxPeak {
			t.Errorf("%.80q held %d MB", code, peak>>20)
		}
	}
}

func TestScriptCanCatchRecursionError(t *testing.T) {
	end, _ := runWorker(t, `
def depth(n):
    try:
        return depth(n + 1)
    except RecursionError:
        return n
return depth(1)`)
	if end.Type != "done" || string(end.Result) != "1000" {
		t.Errorf("got %+v", end)
	}
}

// TestAllScriptsTogetherAreLimited runs as many greedy scripts at once as the
// server allows.
func TestAllScriptsTogetherAreLimited(t *testing.T) {
	var total atomic.Int64
	t.Run("at once", func(t *testing.T) {
		for i, code := range []string{
			"xs = [1]\nwhile True:\n    xs = xs + xs",
			"return len(re.findall('a', 'a' * 10**7 * 8))",
			"xs = []\nwhile True:\n    xs = [xs, xs[:]]",
			"return len({i: i for i in range(10**9)})",
			"xs = []\nwhile True:\n    xs.append('x' * 1000000 + str(len(xs)))",
			"x = ['a' * 10**6] * 5000\nreturn len(json.dumps(x))",
		} {
			t.Run(strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()
				end, peak := runWorker(t, code)
				total.Add(int64(peak))
				if !strings.Contains(end.Error, "MemoryError") || peak > maxPeak {
					t.Errorf("%.60q: peak %d MB, %.100q", code, peak>>20, end.Error)
				}
			})
		}
	})
	t.Logf("the %d peaks add up to %d MB; the limit is %d MB", maxRunning, total.Load()>>20, maxTotalMemory>>20)
}
