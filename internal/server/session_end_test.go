package server

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/runtime"
)

// Gemini opens a new session for each batch of calls. A command must stay
// reachable from the next session, and only for the same OAuth client.
func TestNextSessionReachesTheCommand(t *testing.T) {
	token, other := twoApps(t)
	root := t.TempDir()
	rt := runtime.New(1000, root)
	defer rt.KillAll()
	ts := httptest.NewServer(HandlerWith(rt, Options{
		Connect: "public", PublicBase: "https://space.example", ListenHost: "127.0.0.1",
		ListenPort: 7676, OwnerToken: "owner-password-ok", Workspace: root,
	}))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	call := func(token, tool string, args map[string]any) string {
		session := connectMCP(t, ctx, ts.URL+"/mcp", token)
		defer session.Close()
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return textOf(res)
	}
	call(token, "run_command", map[string]any{"CommandLine": "sleep 30", "IsDaemon": true, "WaitMsBeforeAsync": 500, "toolSummary": "wait"})
	list := call(token, "manage_task", map[string]any{"Action": "list"})
	id, _, _ := strings.Cut(list, " ")
	if !strings.HasSuffix(id, "/task-1") {
		t.Fatalf("the next session does not see the command: %q", list)
	}
	if text := call(other, "manage_task", map[string]any{"Action": "kill", "TaskId": id}); !strings.Contains(text, "was not found") {
		t.Fatalf("another client reached the command: %q", text)
	}
	if text := call(token, "manage_task", map[string]any{"Action": "kill", "TaskId": id}); text != "Killed "+id {
		t.Fatalf("kill from another session: %q", text)
	}
}

// A claim must not block other sessions after its own session has ended.
func TestClaimEndsWithTheHTTPSession(t *testing.T) {
	root := t.TempDir()
	ts := httptest.NewServer(Handler(runtime.New(1000, root), "127.0.0.1", 7676))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	path := filepath.Join(root, "a.txt")
	first := connectMCP(t, ctx, ts.URL+"/mcp", "")
	mustTool(t, ctx, first, "write_file", map[string]any{"Path": path, "Content": "a"})
	second := connectMCP(t, ctx, ts.URL+"/mcp", "")
	write := &mcp.CallToolParams{Name: "write_file", Arguments: map[string]any{"Path": path, "Content": "b", "Overwrite": true}}
	if res, err := second.CallTool(ctx, write); err != nil || !res.IsError {
		t.Fatalf("the claim must hold while its session is open: %v %v", res, err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(3 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		res, err := second.CallTool(ctx, write)
		if err != nil {
			t.Fatal(err)
		}
		if !res.IsError {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("the claim is still there: %s", textOf(res))
		}
	}
}
