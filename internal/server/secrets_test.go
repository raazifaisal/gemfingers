package server

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/runtime"
	"gemfingers/internal/tools"
)

// Gemini comes in over HTTP. The filter in front of the library covers that way
// too, also for errors of the library itself.
func TestHTTPShowsNoSecretValue(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	const value = "aB3xK9mQ2wE7rT5yU8iO1pL4sD6f"
	root := t.TempDir()
	env := filepath.Join(root, ".env")
	if err := os.WriteFile(env, []byte("PAYMENT_LINK="+value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := runtime.New(2000, root)
	tools.Protect(rt)
	ts := httptest.NewServer(Handler(rt, "127.0.0.1", 7676))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: ts.URL + "/mcp", DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	for name, args := range map[string]map[string]any{
		"read_file":   {"Path": env},
		"grep_search": {"Path": root, "Query": "PAYMENT"},
		"execute":     {"code": "r = await tools.read_file({\"Path\": \"" + env + "\"})\nreturn r[\"text\"]"},
	} {
		got, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || strings.Contains(textOf(got), value) || !strings.Contains(textOf(got), "[HIDDEN:PAYMENT_LINK]") {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
	if _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "no_" + value}); err == nil || strings.Contains(err.Error(), value) {
		t.Errorf("an unknown tool: %v", err)
	}
}
