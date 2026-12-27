package server

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/runtime"
	"gemfingers/internal/tools"
)

// manage_task looks after scripts as well as commands, so there is one tool for
// everything that still runs.
func TestManageTaskLooksAfterScripts(t *testing.T) {
	token, other := twoApps(t)
	rt := runtime.New(1500, t.TempDir())
	defer rt.KillAll()
	ts := httptest.NewServer(HandlerWith(rt, Options{
		Connect: "public", PublicBase: "https://space.example", ListenHost: "0.0.0.0",
		ListenPort: 7676, OwnerToken: "owner-password-ok", Workspace: rt.Root(),
	}))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	first, later := connectMCP(t, ctx, ts.URL+"/mcp", token), connectMCP(t, ctx, ts.URL+"/mcp", token)
	stranger := connectMCP(t, ctx, ts.URL+"/mcp", other)
	call := func(session *mcp.ClientSession, name string, args map[string]any) (string, bool) {
		t.Helper()
		answer, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return textOf(answer), !answer.IsError
	}
	manage := func(session *mcp.ClientSession, action, id string) (string, bool) {
		t.Helper()
		return call(session, "manage_task", map[string]any{"Action": action, "TaskId": id})
	}
	start := func(code string) string {
		t.Helper()
		text, ok := call(first, "execute", map[string]any{"code": code, "yield_time_ms": 200})
		got := tools.JSON(text)
		id, _ := got["execution_id"].(string)
		if !ok || got["running"] != true || !strings.Contains(text, "manage_task") {
			t.Fatalf("a script that goes on must name the way to its result: %s", text)
		}
		return id
	}

	if text, ok := call(first, "manage_task", map[string]any{"Action": "list"}); !ok || text != "No tasks" {
		t.Errorf("list without anything: %q", text)
	}
	call(first, "execute", map[string]any{"code": "return 1"}) // Its whole result came at once.
	long, short := start("print('begin')\nawait sleep(60)"), start("await sleep(1)\nreturn 'ready'")
	command, _ := call(first, "run_command", map[string]any{"CommandLine": "sleep 60", "toolSummary": "x", "WaitMsBeforeAsync": 500, "IsDaemon": true})
	if !strings.Contains(command, "/task-") {
		t.Fatal(command)
	}

	// Gemini opens a new session for each batch of calls.
	list, _ := call(later, "manage_task", map[string]any{"Action": "list"})
	if !strings.Contains(list, long+" RUNNING script") || !strings.Contains(list, short) || !strings.Contains(list, "sleep 60") || strings.Count(list, "\n") != 2 {
		t.Errorf("list: %q", list)
	}
	began := time.Now()
	if text, ok := manage(later, "output", long); !ok || !strings.Contains(text, "begin") || !strings.Contains(text, `"running":true`) || time.Since(began) > time.Second {
		t.Errorf("output does not wait: %s, %s", time.Since(began), text)
	}
	if text, ok := manage(later, "status", short); !ok || !strings.Contains(text, `"result":"ready"`) || strings.Contains(text, "manage_task") {
		t.Errorf("status waits for the result: %s", text)
	}
	if text, ok := manage(later, "send_input", long); ok || !strings.Contains(text, "script") {
		t.Errorf("send_input: %s", text)
	}

	// Another connection does not see or stop it, and a script does not wait for one.
	for _, action := range []string{"list", "status", "output", "kill"} {
		if text, ok := manage(stranger, action, long); ok != (action == "list") || action == "list" && text != "No tasks" || strings.Contains(text, "begin") {
			t.Errorf("%s by another connection: %v %s", action, ok, text)
		}
	}
	began = time.Now()
	if text, _ := call(later, "execute", map[string]any{"code": "r = await tools.manage_task({'Action': 'status', 'TaskId': '" + long + "'})\nreturn r['isError']"}); !strings.Contains(text, `"result":true`) || time.Since(began) > 1400*time.Millisecond {
		t.Errorf("a script waits for a script: %s %s", time.Since(began), text)
	}

	if text, ok := manage(later, "kill", long); !ok || !strings.Contains(text, `"status":"cancelled"`) {
		t.Errorf("kill: %s", text)
	}
	if list, _ := call(later, "manage_task", map[string]any{"Action": "list"}); !strings.Contains(list, long+" CANCELLED script") {
		t.Errorf("list at the end: %s", list)
	}
	if text, ok := manage(later, "status", "0123456789abcdef0123456789abcdef"); ok || !strings.Contains(text, "was not found") {
		t.Errorf("an id from before a restart: %s", text)
	}
}
