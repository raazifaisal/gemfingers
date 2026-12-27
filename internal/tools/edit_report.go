package tools

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gemfingers/internal/rootfs"
	"gemfingers/internal/runtime"
	"gemfingers/internal/syntax"
)

const (
	maxEchoLines = 9 // More than these: the first 6 and the last 3.
	maxEchoLine  = 160
	maxErrors    = 5
)

// fileChange is a file before and after a file tool changed it, for what the
// result says about the change. The change itself is done, whatever this finds.
type fileChange struct {
	old, now []byte
	existed  bool // old is known.
	has      bool // now is known.
	wrote    bool
}

func (c *fileChange) before(rt *runtime.Runtime, path string) {
	c.old, c.existed = peek(rt, path)
	c.wrote = true
}

func (c *fileChange) after(rt *runtime.Runtime, path string) {
	if c.wrote { // The tool may have found that there is nothing to change.
		c.now, c.has = peek(rt, path)
	}
}

// peek reads a file that is small enough for a report.
func peek(rt *runtime.Runtime, path string) ([]byte, bool) {
	name, err := filepath.Rel(rt.Root(), path)
	if err != nil {
		return nil, false
	}
	root, err := os.OpenRoot(rt.Root())
	if err != nil {
		return nil, false
	}
	defer root.Close()
	raw, err := rootfs.ReadFile(root, name, runtime.MaxProbeInput)
	return raw, err == nil
}

// lines shows the changed lines with their numbers, so that Gemini sees where
// its edit is without reading the file again. A file with secrets is not shown.
func (c *fileChange) lines(rt *runtime.Runtime, path string) string {
	if !c.has || !c.existed || bytes.Equal(c.old, c.now) || secretValues(rt).Secret(path) {
		return ""
	}
	first, last := changedLines(c.old, c.now)
	// Hide first and cut afterwards. The lines look as read_file shows them: Gemini
	// takes the target of the next edit from here.
	all, _ := secretValues(rt).View(path, string(c.now)).Lines()
	if last < first { // Something was deleted here: show both sides of the place.
		first, last = last, first
	}
	first, last = max(1, first), min(last, len(all))
	if last < first {
		return "The file is empty now."
	}
	head := fmt.Sprintf("Now lines %d-%d:", first, last)
	if first == last {
		head = fmt.Sprintf("Now line %d:", first)
	}
	out := []string{head}
	for n := first; n <= last; n++ {
		if last-first >= maxEchoLines && n == first+6 {
			out = append(out, "...")
			n = last - 2
		}
		line := []rune(strings.ToValidUTF8(strings.TrimSuffix(all[n-1], "\r"), "\uFFFD"))
		if len(line) > maxEchoLine {
			line = append(line[:maxEchoLine], '…')
		}
		out = append(out, fmt.Sprintf("%d: %s", n, string(line)))
	}
	return strings.Join(out, "\n")
}

// changedLines returns the lines of now that are different, by the common start
// and end of both texts. When lines were only deleted, last is first-1.
func changedLines(old, now []byte) (first, last int) {
	a, b := bytes.Split(old, []byte{'\n'}), bytes.Split(now, []byte{'\n'})
	start := 0
	for start < min(len(a), len(b)) && bytes.Equal(a[start], b[start]) {
		start++
	}
	end := 0
	for end < min(len(a), len(b))-start && bytes.Equal(a[len(a)-1-end], b[len(b)-1-end]) {
		end++
	}
	return start + 1, len(b) - end
}

// syntax says whether the language allows the new text. An error does not undo
// the change: a larger change often needs several edits.
func (c *fileChange) syntax(rt *runtime.Runtime, path string) string {
	if !c.has {
		return ""
	}
	r := syntax.Check(rt, path, c.now)
	switch {
	case r.By == "":
		return ""
	case len(r.Errors) == 0:
		return "Syntax: OK"
	}
	var out []string
	for _, e := range r.Errors[:min(len(r.Errors), maxErrors)] {
		text := fmt.Sprintf("Syntax error (%s) in line %d", r.By, e.Line)
		if e.Column > 0 {
			text += fmt.Sprintf(", column %d", e.Column)
		}
		// The message of a parser can hold a piece of the file.
		if !secretValues(rt).Secret(path) {
			text += ": " + rt.HidePart([]byte(e.Text), 0, len(e.Text))
		}
		out = append(out, strings.TrimSuffix(text, ".")+".")
	}
	if more := len(r.Errors) - maxErrors; more > 0 {
		out = append(out, fmt.Sprintf("And %d more.", more))
	}
	end := "The edit was kept."
	if c.existed && len(syntax.Check(rt, path, c.old).Errors) > 0 {
		end += " The file had a syntax error before this edit too."
	}
	return strings.Join(out, "\n") + " " + end
}
