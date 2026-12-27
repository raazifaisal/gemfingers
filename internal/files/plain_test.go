package files

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"gemfingers/internal/pathid"
)

var nextPart = regexp.MustCompile(`call read_file again with StartLine (\d+)(?: and ByteOffset (\d+))?`)

// All parts of a file, one after the other, are the file.
func TestPlainPartsMakeTheFile(t *testing.T) {
	root := pathid.Canonical(t.TempDir())
	path := filepath.Join(root, "a.txt")
	for name, content := range map[string]string{
		"one line":         "hello\n",
		"no line end":      "a\n\n1: b",
		"windows":          "a\r\nb\r\n\r\n",
		"all kinds":        "a\nb\r\nc\rd\n\r\n",
		"only a line end":  "\n",
		"many lines":       strings.Repeat("x\r\n", 2*MaxLines+3),
		"many bytes":       strings.Repeat(strings.Repeat("é", 300)+"\n", 200),
		"one long line":    strings.Repeat("7: é中", 12000),
		"long and shorter": "first\n" + strings.Repeat("中", 40000) + "\nlast\n" + strings.Repeat("y\n", 900),
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		var start, offset *int
		got, parts := "", 0
		for ; parts < 20; parts++ {
			text, plain, err := Read(root, path, start, nil, offset)
			if err != nil || plain == nil {
				t.Fatalf("%s: %v %v", name, plain, err)
			}
			got += *plain
			header, _, _ := strings.Cut(text, "\n")
			next := nextPart.FindStringSubmatch(header)
			if next == nil {
				break
			}
			start, offset = number(next[1]), number(next[2])
		}
		if got != content {
			t.Errorf("%s: %d parts give %d bytes, want %d", name, parts+1, len(got), len(content))
		}
	}
	if err := os.WriteFile(path, []byte("a\r\nb\r\nc"), 0o644); err != nil {
		t.Fatal(err)
	}
	for line, want := range map[int]string{2: "b\r\n", 3: "c", 4: ""} {
		if _, plain, err := Read(root, path, &line, &line, nil); err != nil || plain == nil || *plain != want {
			t.Errorf("line %d: %v", line, err)
		}
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if text, plain, _ := Read(root, path, nil, nil, nil); text != "File is empty" || plain == nil || *plain != "" {
		t.Errorf("an empty file: %q %v", text, plain)
	}
	if err := os.WriteFile(path, []byte{0, 1}, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, plain, _ := Read(root, path, nil, nil, nil); plain != nil {
		t.Errorf("a binary file has the text %q", *plain)
	}
}

func number(s string) *int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return nil
	}
	return &n
}
