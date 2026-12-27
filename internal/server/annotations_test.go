package server

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/runtime"
)

// Y-1: a label says what the tool really does. YOLO mode must not change one.
func TestAnnotationsAreHonestWithAndWithoutYolo(t *testing.T) {
	type hints struct{ readOnly, destructive, idempotent, openWorld bool }
	read := hints{readOnly: true, idempotent: true}
	want := map[string]hints{
		"read_file": read, "list_dir": read, "grep_search": read, "find_by_name": read, "code_outline": read, "git_history": read,
		"workspace_context": read,
		"write_file":        {destructive: true},
		"edit_file":         {destructive: true},
		"run_command":       {destructive: true, openWorld: true},
		"check":             {destructive: true, openWorld: true}, // tests run code of the project
		"manage_task":       {destructive: true, openWorld: true}, // send_input can drive an open shell
		"execute":           {destructive: true, openWorld: true},
		"manage_plan":       {destructive: true, idempotent: true},
		"checkpoints":       {destructive: true, idempotent: true}, // restore replaces files
		"role":              {destructive: true},                   // use can stop commands
	}
	for _, yolo := range []bool{false, true} {
		rt := runtime.New(1000, t.TempDir())
		rt.SetYolo(yolo)
		listed := listTools(t, rt)
		if len(listed) != len(want) {
			t.Errorf("yolo=%v: %d tools, want %d", yolo, len(listed), len(want))
		}
		for _, tool := range listed {
			ann := tool.Annotations
			if ann == nil || ann.DestructiveHint == nil || ann.OpenWorldHint == nil {
				t.Fatalf("yolo=%v: %s has incomplete annotations", yolo, tool.Name)
			}
			got := hints{ann.ReadOnlyHint, *ann.DestructiveHint, ann.IdempotentHint, *ann.OpenWorldHint}
			if got != want[tool.Name] {
				t.Errorf("yolo=%v: %s is labelled %+v, want %+v", yolo, tool.Name, got, want[tool.Name])
			}
		}
	}
}

// Every conversation carries this list, so each character costs all the time.
func TestTheToolListStaysShort(t *testing.T) {
	raw, err := json.Marshal(listTools(t, runtime.New(1000, t.TempDir())))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d characters", len(raw))
	if len(raw) >= 14_774 { // Its size before git_history and role came.
		t.Errorf("the list of tools has %d characters", len(raw))
	}
}

func listTools(t *testing.T, rt *runtime.Runtime) []*mcp.Tool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	go func() { _ = New(rt, true, "", 0).Run(ctx, serverTransport) }()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "labels", Version: "0"}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	return listed.Tools
}
