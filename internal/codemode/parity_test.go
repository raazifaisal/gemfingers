package codemode

import (
	"os"
	"strings"
	"testing"
)

// TestParityWithPython compares the interpreter with answers from real Python.
// testdata/parity.py says how to add a snippet.
func TestParityWithPython(t *testing.T) {
	raw, err := os.ReadFile("testdata/parity.txt")
	if err != nil {
		t.Fatal(err)
	}
	blocks := strings.Split(strings.TrimSpace(string(raw)), "\n\n")
	if len(blocks) < 400 {
		t.Fatalf("only %d snippets", len(blocks))
	}
	failed := 0
	for _, block := range blocks {
		code, want, ok := strings.Cut(block, "\n#=> ")
		if !ok {
			t.Fatalf("no answer for:\n%s", block)
		}
		got, err := execRepr(code)
		if exc, ok := err.(*pyExc); ok {
			got = "!" + exc.typ
		} else if err != nil {
			got = "!SyntaxError"
		}
		if got != want {
			failed++
			t.Errorf("%s\n  want %s\n  got  %s (%v)", code, want, got, err)
		}
	}
	t.Logf("%d of %d snippets differ from Python", failed, len(blocks))
}
