package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/runtime"
)

func callTool(t *testing.T, client *mcp.ClientSession, name string, args map[string]any) (text string, failed bool) {
	t.Helper()
	result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range result.Content {
		if part, ok := part.(*mcp.TextContent); ok {
			text += part.Text
		}
	}
	return text, result.IsError
}

func TestLookChangesNothingThroughAnyTool(t *testing.T) {
	rt, ws := protected(t)
	path := filepath.Join(ws, "a.txt")
	write(t, path, "one\n")
	client := connect(t, rt)
	if text, failed := callTool(t, client, "write_file", map[string]any{"Path": path, "Content": "two\n", "Overwrite": true}); failed {
		t.Fatal(text)
	}
	if err := rt.SetLevel(runtime.Look, 0); err != nil {
		t.Fatal(err)
	}
	refused := func(text string, failed bool) {
		t.Helper()
		if !failed || !strings.Contains(text, "the level is look") || !strings.Contains(text, "ask the owner") {
			t.Errorf("not refused, or without what the owner can do: %s", text)
		}
		if data, _ := os.ReadFile(path); string(data) != "two\n" {
			t.Fatalf("the file changed: %q", data)
		}
	}
	refused(callTool(t, client, "write_file", map[string]any{"Path": path, "Content": "x", "Overwrite": true}))
	refused(callTool(t, client, "edit_file", map[string]any{"Path": path, "Target": "two", "Replacement": "x"}))
	refused(callTool(t, client, "checkpoints", map[string]any{"Action": "restore", "Id": 1}))
	refused(callTool(t, client, "check", map[string]any{}))
	for name, args := range map[string]map[string]any{
		"read_file":         {"Path": path},
		"list_dir":          {"Path": ws},
		"grep_search":       {"Query": "two", "Path": ws},
		"find_by_name":      {"Pattern": "a*", "Path": ws},
		"checkpoints":       {"Action": "list"},
		"workspace_context": {},
		"manage_task":       {"Action": "list"},
	} {
		if text, failed := callTool(t, client, name, args); failed {
			t.Errorf("%s does not work in look: %s", name, text)
		}
	}
	// The owner is not Gemini: his own restore in the terminal works in each level.
	if _, err := Checkpoints(rt, CheckpointsIn{Action: "restore", ID: 1}, true); err != nil {
		t.Error(err)
	}
	if data, _ := os.ReadFile(path); string(data) != "one\n" {
		t.Errorf("the restore of the owner did not work: %q", data)
	}
}

// SetLevel returns when no change is under way any more, also not one that had
// passed the gate just before.
func TestNoFileToolWritesAfterTheStepToLook(t *testing.T) {
	rt, ws := protected(t)
	write(t, filepath.Join(ws, "a.txt"), "0\n")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var worked atomic.Int64
	for i := range 6 {
		wg.Go(func() {
			for n := 0; ; n++ {
				select {
				case <-stop:
					return
				default:
				}
				var err error
				switch path := filepath.Join(ws, fmt.Sprintf("f%d-%d.txt", i, n)); i % 3 {
				case 0:
					_, err = Dispatch(rt, "s", "write_file", map[string]any{"Path": path, "Content": "x"})
				case 1:
					_, err = Dispatch(rt, "s", "edit_file", map[string]any{"Path": filepath.Join(ws, "a.txt"), "Target": "0", "Replacement": "00"})
				default:
					_, err = Checkpoints(rt, CheckpointsIn{Action: "restore", ID: 1, DeleteNew: true}, false)
				}
				if err == nil {
					worked.Add(1)
				}
			}
		})
	}
	state := func() string {
		var out strings.Builder
		list, _ := os.ReadDir(ws)
		for _, item := range list {
			data, _ := os.ReadFile(filepath.Join(ws, item.Name()))
			fmt.Fprintf(&out, "%s %s\n", item.Name(), data)
		}
		return out.String()
	}
	for range 5 {
		done := worked.Load()
		time.Sleep(60 * time.Millisecond)
		if err := rt.SetLevel(runtime.Look, 0); err != nil {
			t.Fatal(err)
		}
		before := state()
		time.Sleep(60 * time.Millisecond)
		if after := state(); after != before {
			t.Fatalf("changed after the step\nbefore: %s\nafter: %s", before, after)
		}
		if err := rt.SetLevel(runtime.Build, 0); err != nil {
			t.Fatal(err)
		}
		if worked.Load() == done {
			t.Error("nothing happened between two steps, so this test proves nothing")
		}
	}
	close(stop)
	wg.Wait()
}
