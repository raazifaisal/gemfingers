package search

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gemfingers/internal/pathid"
)

func TestSearchSkipsVendorDirectories(t *testing.T) {
	root := pathid.Canonical(t.TempDir())
	if err := os.Mkdir(filepath.Join(root, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "src", "app.py"), []byte("needle = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "node_modules", "app.py"), []byte("needle = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	listing, err := ListDir(root, root, anyPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(listing, "src/") {
		t.Fatalf("listing: %s", listing)
	}
	found, err := GrepSearch(root, root, "needle", false, false, anyPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(found, filepath.Join("src", "app.py")) || strings.Contains(found, "node_modules") {
		t.Fatalf("grep: %s", found)
	}
	names, err := FindByName(root, "*.py", anyPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(names, filepath.Join("src", "app.py")) || strings.Contains(names, "node_modules") {
		t.Fatalf("find: %s", names)
	}
}

func TestGrepRejectsABadPattern(t *testing.T) {
	root := pathid.Canonical(t.TempDir())
	if err := os.WriteFile(filepath.Join(root, "small.txt"), []byte("needle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := GrepSearch(root, root, "[unclosed", false, true, anyPath); err == nil {
		t.Fatal("invalid regex should fail")
	}
	if _, err := GrepSearch(root, root, "", false, false, anyPath); err == nil {
		t.Fatal("empty query should fail")
	}
}

// anyPath allows everything and spells it the way the disk does.
func anyPath(path string) (string, error) { return pathid.Canonical(path), nil }

func TestGrepSaysWhatItDidNotSearch(t *testing.T) {
	root := pathid.Canonical(t.TempDir())
	large, binary := filepath.Join(root, "app.log"), filepath.Join(root, "a.bin")
	for path, text := range map[string]string{
		large: "needle\n", binary: "needle\x00\n", filepath.Join(root, "b.bin"): "\x00", filepath.Join(root, "a.txt"): "needle\n",
	} {
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Truncate(large, maxGrepFileBytes+1); err != nil {
		t.Fatal(err)
	}
	for query, head := range map[string]string{"needle": "1 matches\n", "absent": "No matches\n"} {
		text, err := GrepSearch(root, root, query, false, false, anyPath)
		if err != nil || !strings.HasPrefix(text, head) || !strings.Contains(text, "Not searched: 1 file larger than 10 MB, 2 binary files.") {
			t.Errorf("%s: %q %v", query, text, err)
		}
	}
	for path, want := range map[string]string{large: "larger than 10 MB", binary: "binary"} {
		if text, err := GrepSearch(root, path, "needle", false, false, anyPath); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %q %v", path, text, err)
		}
	}
	if text, err := GrepSearch(root, filepath.Join(root, "a.txt"), "absent", false, false, anyPath); err != nil || text != "No matches" {
		t.Errorf("a file that was searched: %q %v", text, err)
	}
}
