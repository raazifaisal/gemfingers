//go:build unix

package trust

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestNamedPipesDoNotStopTheServer(t *testing.T) {
	ws := t.TempDir()
	put(t, ws, ".agents/x", "")
	for _, name := range []string{"AGENTS.md", ".agents/skills"} {
		if err := syscall.Mkfifo(filepath.Join(ws, name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan Set, 1)
	go func() { done <- Read(ws) }()
	select {
	case set := <-done:
		if len(set.Files) != 0 {
			t.Fatalf("files %v", set.Files)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the server waits for a writer")
	}
}
