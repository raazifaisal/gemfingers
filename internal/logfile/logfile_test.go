package logfile

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestFileKeepsOneBackupAndItsLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "x.log")
	f := &File{Path: path, Max: 1000}
	defer f.Close()
	line := bytes.Repeat([]byte("a"), 99)
	for range 100 {
		if _, err := f.Write(append(line, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{path, path + ".1"} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > 1000 || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %d bytes, mode %o", name, info.Size(), info.Mode().Perm())
		}
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 2 {
		t.Fatalf("want one file and one backup, got %v", entries)
	}
}

func TestFileDropsAnOversizedOldLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.log")
	if err := os.WriteFile(path, make([]byte, 5000), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &File{Path: path, Max: 1000}
	defer f.Close()
	if _, err := f.Write([]byte("new\n")); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) != "new\n" {
		t.Fatalf("log holds %d bytes", len(data))
	}
	if _, err := os.Stat(path + ".1"); !os.IsNotExist(err) {
		t.Fatal("the oversized log was kept as the backup")
	}
}
