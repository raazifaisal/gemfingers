package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/runtime"
)

// A bug in one tool must not end the server: every running command and the
// connection of Gemini would go with it.
func TestABugInAToolDoesNotEndTheServer(t *testing.T) {
	rt := runtime.New(20_000, t.TempDir())
	defer rt.KillAll()
	log := filepath.Join(t.TempDir(), "audit.jsonl")
	rt.SetAuditLog(log)
	server := New(rt, true, "", 0)
	mcp.AddTool(server, &mcp.Tool{Name: "broken"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		var list []int
		return nil, nil, map[int]error{list[3]: nil}[0]
	})
	ctx := context.Background()
	here, there := mcp.NewInMemoryTransports()
	if _, err := server.Connect(ctx, there, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, here, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "broken"})
	if err != nil || !res.IsError || !strings.Contains(textOf(res), "broken stopped because of a bug") {
		t.Fatalf("answer %+v, error %v", res, err)
	}
	// The call log has the call, as a failed one.
	raw, err := os.ReadFile(log)
	if row := string(raw); err != nil || strings.Count(row, "\n") != 1 || !strings.Contains(row, `"tool":"broken"`) || !strings.Contains(row, `"isError":true,"ms":`) {
		t.Errorf("the log: %s %v", raw, err)
	}
	mustTool(t, ctx, session, "list_dir", map[string]any{"Path": rt.Root()})
}
