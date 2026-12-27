//go:build unix

package tools

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sys/unix"
)

// holdStore keeps the store of the checkpoints, as a slow checkpoint of another call.
func holdStore(t *testing.T) (release func()) {
	t.Helper()
	var name string
	err := filepath.WalkDir(filepath.Join(os.Getenv("GEMFINGERS_HOME"), "checkpoints"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == "lock" {
			name = path
		}
		return err
	})
	if err != nil || name == "" {
		t.Fatalf("no lock file: %v", err)
	}
	file, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	for start := time.Now(); unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil; time.Sleep(time.Millisecond) {
		if time.Since(start) > 5*time.Second {
			t.Fatal("the store is never free")
		}
	}
	return func() { _ = file.Close() }
}

// The line about the tests looks at the project, and it waits for the store. A call of
// Gemini on the web must end in time all the same, and then it has no line. The next
// call has it.
func TestTheLineDoesNotMakeACallLonger(t *testing.T) {
	const line = "Checks: not run since the last change (1 file)"
	rt, ws := protected(t)
	rt.SetWebApproval(true, "/web")
	rt.HoldMs = 1000
	write(t, filepath.Join(ws, "a.py"), "a = 1\n")
	write(t, filepath.Join(ws, "test_a.py"), "import unittest\n")
	session := connect(t, rt)
	call := func(tool string, args map[string]any) (string, time.Duration) {
		t.Helper()
		start := time.Now()
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		var texts []string
		for _, part := range result.Content {
			texts = append(texts, part.(*mcp.TextContent).Text)
		}
		return strings.Join(texts, "|"), time.Since(start)
	}
	command := func(text string) map[string]any {
		return map[string]any{"CommandLine": text, "toolSummary": "x", "WaitMsBeforeAsync": 5000}
	}
	call("run_command", command("true")) // The first checkpoint. What changes from now on needs a test.
	write(t, filepath.Join(ws, "a.py"), "a = 2\n")

	release := make(chan func(), 1)
	go func() {
		for start := time.Now(); time.Since(start) < 5*time.Second; time.Sleep(5 * time.Millisecond) {
			if len(rt.RunningTasks()) > 0 {
				break
			}
		}
		release <- holdStore(t)
	}()
	inTime := func(tool, text string, took time.Duration) {
		t.Helper()
		if strings.Contains(text, "Checks:") || !strings.Contains(text, "background task") && !strings.Contains(text, "still running") || took > 2200*time.Millisecond {
			t.Errorf("%s took %s: %q", tool, took, text)
		}
	}
	text, took := call("run_command", command("sleep 20"))
	inTime("run_command", text, took)
	free := <-release
	defer free()
	id := regexp.MustCompile(`\S+/task-\d+`).FindString(text)
	text, took = call("manage_task", map[string]any{"Action": "status", "TaskId": id})
	inTime("manage_task", text, took)

	free()
	if text, _ = call("manage_task", map[string]any{"Action": "list"}); !strings.Contains(text, line) {
		t.Errorf("the line did not come later: %q", text)
	}
	if text, _ = call("manage_task", map[string]any{"Action": "list"}); strings.Contains(text, line) {
		t.Errorf("the line came again: %q", text)
	}

	// On this computer nobody gives a limit, so the line comes when the store is free.
	rt.SetWebApproval(false, "")
	free = holdStore(t)
	time.AfterFunc(2500*time.Millisecond, free)
	if text, took = call("run_command", command("true")); !strings.Contains(text, "Checks:") || took < 2*time.Second {
		t.Errorf("took %s: %q", took, text)
	}
}
