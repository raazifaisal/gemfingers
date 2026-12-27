package runtime_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/codemode"
	"gemfingers/internal/runtime"
	"gemfingers/internal/server"
	"gemfingers/internal/tools"
)

// TestMain is here because a script runs in a second process of this program.
func TestMain(m *testing.M) {
	if codemode.IsWorker(os.Args[1:]) {
		codemode.RunWorker()
		return
	}
	os.Exit(m.Run())
}

// A script can run longer than the level in which it began. Each of its calls gets
// the level of that moment: first wide, then build, then look.
func TestWideEndsWhileAScriptRuns(t *testing.T) {
	rt, pass := runtime.WideLab(t)
	tools.Protect(rt)
	if err := rt.SetLevel(runtime.Build, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := rt.SetLevel(runtime.Wide, 0); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	clientSide, serverSide := mcp.NewInMemoryTransports()
	go func() { _ = server.New(rt, true, "", 0).Run(ctx, serverSide) }()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, nil).Connect(ctx, clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	call := func(name string, args map[string]any) string {
		t.Helper()
		answer, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return answer.Content[0].(*mcp.TextContent).Text
	}
	started := call("execute", map[string]any{"yield_time_ms": 200, "code": `
command, seen = ` + strconv.Quote(runtime.TryHosts) + `, []
for i in range(400):
    tried = await tools.run_command({"CommandLine": command, "WaitMsBeforeAsync": 10000})
    now = "wide"
    if "any.example:443 200" not in tried["text"]:
        now = "build"
    if "listed.example:443 200" not in tried["text"]:
        now = "look"
    made = await tools.write_file({"Path": "` + rt.Root() + `/" + now, "Content": "x", "Overwrite": True})
    if now not in seen:
        seen.append(now)
    if made["isError"]:
        return [seen, made["text"]]
return [seen, "the end"]`})
	id, _ := tools.JSON(started)["execution_id"].(string)
	if id == "" {
		t.Fatalf("the script does not go on: %s", started)
	}
	waits := func(name string) {
		t.Helper()
		for {
			if _, err := os.Stat(filepath.Join(rt.Root(), name)); err == nil {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("the script never saw %s: %s", name, call("manage_task", map[string]any{"Action": "output", "TaskId": id}))
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	waits("wide")
	pass(runtime.WideTime)
	waits("build")
	pass(time.Hour)
	text := ""
	for text = call("manage_task", map[string]any{"Action": "status", "TaskId": id}); strings.Contains(text, `"running":true`); {
		text = call("manage_task", map[string]any{"Action": "status", "TaskId": id})
	}
	if !strings.Contains(text, `the level is look`) || !strings.Contains(text, `["wide","build"`) {
		t.Errorf("%s", text)
	}
	if _, err := os.Stat(filepath.Join(rt.Root(), "look")); err == nil {
		t.Error("the script wrote a file in look")
	}
}
