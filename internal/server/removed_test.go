package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/runtime"
)

// Google keeps an old list of tools until the owner presses "Sync". A call of a
// tool that is gone gets one sentence with the new way.
func TestARemovedToolNamesTheNewWay(t *testing.T) {
	rt := runtime.New(1000, t.TempDir())
	defer rt.KillAll()
	listed := map[string]bool{}
	for _, tool := range listTools(t, rt) {
		listed[tool.Name] = true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	clientSide, serverSide := mcp.NewInMemoryTransports()
	go func() { _ = New(rt, true, "", 0).Run(ctx, serverSide) }()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "old", Version: "0"}, nil).Connect(ctx, clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if len(listed) != 16 {
		t.Errorf("%d tools", len(listed))
	}
	// The sentence is the same in a role that has other tools, and in look.
	for _, limits := range []*runtime.RoleLimits{nil, {Name: "reader", Level: runtime.Look, Tools: []string{"read_file"}}} {
		rt.SetRoleLimits(limits)
		for name, now := range map[string]string{
			"list_skills":      "workspace_context",
			"server_info":      "workspace_context",
			"poll_execution":   "manage_task",
			"cancel_execution": "manage_task",
			"session_memory":   "manage_plan",
		} {
			if listed[name] || !listed[now] {
				t.Errorf("%s is in the list: %v, %s: %v", name, listed[name], now, listed[now])
			}
			answer, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]any{"execution_id": "x", "Action": "get"}})
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			text := textOf(answer)
			if !answer.IsError || !strings.Contains(text, name) || !strings.Contains(text, now) || strings.Contains(text, "\n") {
				t.Errorf("%s: error %v, %q", name, answer.IsError, text)
			}
			if last := rt.Activity()[len(rt.Activity())-1]; last.Tool != name || !last.IsError {
				t.Errorf("the owner does not see the call of %s: %+v", name, last)
			}
		}
	}
	rt.SetRoleLimits(nil)
	// session_memory was the only one of them that scripts could call.
	answer, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "execute", Arguments: map[string]any{
		"code": "r = await tools.session_memory({'Action': 'set', 'Key': 'k', 'Value': {'n': 1}})\nreturn [r['isError'], r['text']]"}})
	if err != nil || !strings.Contains(textOf(answer), `"result":[true,"session_memory was removed`) || !strings.Contains(textOf(answer), "mem.set") {
		t.Errorf("in a script: %v %s", err, textOf(answer))
	}
	if _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "never_there"}); err == nil || !strings.Contains(err.Error(), "never_there") {
		t.Errorf("an unknown name: %v", err)
	}
}
