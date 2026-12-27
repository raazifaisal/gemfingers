package checkpoint

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// go test ./internal/checkpoint -run '^$' -bench . -benchtime 20x
func BenchmarkSave10000Files(b *testing.B) {
	b.Setenv("GEMFINGERS_HOME", b.TempDir())
	ws := b.TempDir()
	for i := range 10_000 {
		dir := filepath.Join(ws, fmt.Sprint("pkg", i/100))
		if i%100 == 0 {
			if err := os.Mkdir(dir, 0o755); err != nil {
				b.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%d.go", i)), fmt.Append(nil, "package p // ", i), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	save := func(b *testing.B, s *Store) {
		if err := s.Save("bench"); err != nil {
			b.Fatal(err)
		}
	}
	b.Run("first", func(b *testing.B) {
		for range b.N {
			b.StopTimer()
			b.Setenv("GEMFINGERS_HOME", b.TempDir())
			b.StartTimer()
			save(b, Open(ws))
		}
	})
	s := Open(ws)
	save(b, s)
	b.Run("unchanged", func(b *testing.B) {
		for range b.N {
			save(b, s)
		}
	})
	b.Run("one file changed", func(b *testing.B) {
		for i := range b.N {
			if err := os.WriteFile(filepath.Join(ws, "pkg0", "f0.go"), fmt.Append(nil, "changed ", b.N, i), 0o644); err != nil {
				b.Fatal(err)
			}
			save(b, s)
		}
	})
	b.Run("after a restart", func(b *testing.B) {
		for range b.N {
			openMu.Lock()
			clear(opened)
			openMu.Unlock()
			save(b, Open(ws))
		}
	})
}

// go test ./internal/checkpoint -run '^$' -bench GitAdd -benchtime 40x
func BenchmarkSaveAfterGitAdd(b *testing.B) {
	b.Setenv("GEMFINGERS_HOME", b.TempDir())
	ws := b.TempDir()
	git := func(args ...string) {
		b.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = ws
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t", "GIT_CONFIG_GLOBAL="+os.DevNull)
		if out, err := cmd.CombinedOutput(); err != nil {
			b.Fatal(string(out))
		}
	}
	for i := range 3000 {
		if err := os.WriteFile(filepath.Join(ws, fmt.Sprint(i)), fmt.Append(nil, i), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	git("init", "-q")
	git("config", "maintenance.auto", "false")
	git("add", ".")
	git("commit", "-qm", "one")
	s := Open(ws)
	if err := s.Save("first"); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := range b.N {
		b.StopTimer()
		if err := os.WriteFile(filepath.Join(ws, "0"), fmt.Append(nil, "changed ", b.N, i), 0o644); err != nil {
			b.Fatal(err)
		}
		git("add", ".")
		b.StartTimer()
		if err := s.Save("git add"); err != nil {
			b.Fatal(err)
		}
	}
}
