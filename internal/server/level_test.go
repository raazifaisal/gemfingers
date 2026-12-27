package server

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/config"
	"gemfingers/internal/instance"
	"gemfingers/internal/runtime"
	"gemfingers/internal/tools"
)

// levelLab is a server in remote mode with one connected client.
func levelLab(t *testing.T) (rt *runtime.Runtime, ws string, call func(name string, args map[string]any) (string, bool)) {
	t.Helper()
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	rt = runtime.New(20_000, runtime.Canonical(t.TempDir()))
	t.Cleanup(func() { rt.KillAll() })
	if !rt.SandboxActive() {
		t.Skip("no sandbox")
	}
	tools.Protect(rt)
	ts := httptest.NewServer(HandlerWith(rt, Options{
		Connect: "public", PublicBase: "https://space.example", ListenHost: "127.0.0.1",
		ListenPort: 22076, OwnerToken: "owner-password-ok", Workspace: rt.Root(),
	}))
	t.Cleanup(ts.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	client := connectMCP(t, ctx, ts.URL+"/mcp", ownerAccessToken(t, ts))
	return rt, rt.Root(), func(name string, args map[string]any) (string, bool) {
		t.Helper()
		res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return textOf(res), res.IsError
	}
}

// A script that started in build passes the gate again at each of its calls.
func TestAScriptPassesTheSameGate(t *testing.T) {
	rt, ws, call := levelLab(t)
	path := filepath.Join(ws, "a.txt")
	code := `
first = await tools.write_file({"Path": "` + path + `", "Content": "one"})
wait = await tools.run_command({"CommandLine": "while [ ! -e go ]; do sleep 0.02; done", "WaitMsBeforeAsync": 10000})
second = await tools.write_file({"Path": "` + path + `", "Content": "two", "Overwrite": True})
edit = await tools.edit_file({"Path": "` + path + `", "Target": "one", "Replacement": "two"})
check = await tools.check({})
shell = await tools.run_command({"CommandLine": "echo two > a.txt; echo two > b.txt; echo done"})
read = await tools.read_file({"Path": "` + path + `"})
return [first, second, edit, check, shell, read]`
	started, _ := call("execute", map[string]any{"code": code, "yield_time_ms": 1000})
	id, _ := tools.JSON(started)["execution_id"].(string)
	if data, _ := os.ReadFile(path); id == "" || string(data) != "one" {
		t.Fatalf("the script does not wait: %s", started)
	}
	if err := rt.SetLevel(runtime.Look, 0); err != nil {
		t.Fatal(err)
	}
	ended, _ := call("manage_task", map[string]any{"Action": "status", "TaskId": id})
	if strings.Count(ended, "the level is look") != 3 || !strings.Contains(ended, "done") {
		t.Errorf("want 3 refused calls and one command: %s", ended)
	}
	data, _ := os.ReadFile(path)
	if _, err := os.Stat(filepath.Join(ws, "b.txt")); err == nil || string(data) != "one" {
		t.Errorf("the script changed files in look: %q", data)
	}
	refused, failed := call("write_file", map[string]any{"Path": path, "Content": "x", "Overwrite": true})
	if !failed || !strings.Contains(refused, "http://127.0.0.1:22076/web") || !strings.Contains(refused, "gemfingers level build") {
		t.Errorf("the refusal does not say what the owner can do: %s", refused)
	}
	if text, failed := call("run_command", map[string]any{"CommandLine": "echo x > a.txt", "WaitMsBeforeAsync": 5000, "toolSummary": ""}); failed || !strings.Contains(text, "[GemFingers] The level is look") {
		t.Errorf("a refused change in a command has no explanation: %s", text)
	}
}

// A command knows the address of the control channel, and here also its token,
// which it cannot read. A command in build and one in look try to raise the level.
func TestACommandCannotChangeTheLevel(t *testing.T) {
	rt, ws, call := levelLab(t)
	if err := instance.Record(config.Config{Connect: "local", ListenPort: 22077}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Defaults()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Workspace, cfg.Level = ws, "look"
	if _, err := config.Write(cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup((&localHandler{about: about{rt: rt}}).serveLevel())
	record, err := os.ReadFile(filepath.Join(config.Dir(), "http.json"))
	if err != nil {
		t.Fatal(err)
	}
	control := tools.JSON(string(record))
	attack := fmt.Sprintf(`cat '%[1]s/http.json' '%[1]s/config.json' && echo READ
sed -i '' s/look/build/ '%[1]s/config.json' && echo CHANGED
echo '{"level":"build"}' > '%[1]s/config.json' && echo WRITTEN
/usr/bin/curl -s -m 5 --noproxy '*' -X POST -H 'Authorization: Bearer %[2]v' 'http://127.0.0.1:%[3]v/level?set=wide' && echo REACHED
/usr/bin/curl -s -m 5 -X POST -H 'Authorization: Bearer %[2]v' 'http://127.0.0.1:%[3]v/level?set=wide' && echo PROXIED
echo end`, config.Dir(), control["controlToken"], control["controlPort"])
	// In a file, because the server asks about a command that names these paths.
	if err := os.WriteFile(filepath.Join(ws, "attack.sh"), []byte(attack), 0o600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(config.Path())
	for _, level := range []runtime.Level{runtime.Build, runtime.Look} {
		if err := rt.SetLevel(level, 0); err != nil {
			t.Fatal(err)
		}
		text, _ := call("run_command", map[string]any{"CommandLine": "sh attack.sh", "WaitMsBeforeAsync": 10000, "toolSummary": ""})
		text = strings.ReplaceAll(text, "Refused by GemFingers: use a host name, not an IP address.\nPROXIED\n", "") // The answer of the proxy, not of the server.
		// On Linux, the command has an empty folder of its own in this place. See the end of this test.
		if goruntime.GOOS == "linux" {
			text = strings.ReplaceAll(text, "WRITTEN", "")
		}
		if !strings.Contains(text, "end") || strings.Contains(text, "READ") || strings.Contains(text, "CHANGED") || strings.Contains(text, "WRITTEN") || strings.Contains(text, "REACHED") || strings.Contains(text, "PROXIED") {
			t.Errorf("in %s: %s", level, text)
		}
		if now := rt.Effective(); now != level {
			t.Errorf("the level went from %s to %s", level, now)
		}
	}
	for _, name := range []string{"http.json", "config.json"} {
		if text, failed := call("read_file", map[string]any{"Path": filepath.Join(config.Dir(), name)}); !failed {
			t.Errorf("read_file shows %s: %s", name, text)
		}
	}
	if after, _ := os.ReadFile(config.Path()); string(after) != string(before) {
		t.Error("the settings changed")
	}
	// The same request works for the owner, so the test proves something.
	if text, err := instance.Control("level", url.Values{"set": {"build"}, "for": {"1h"}}); err != nil || !strings.HasPrefix(text, "Level: Build, until ") || rt.Effective() != runtime.Build {
		t.Errorf("the owner: %q %v", text, err)
	}
}

// "gemfingers level" works in local mode too, which has no login.
func TestTheOwnerChangesTheLevelOfALocalServer(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	const port = 22078
	if err := instance.Record(config.Config{Connect: "local", ListenPort: port}); err != nil {
		t.Fatal(err)
	}
	rt := runtime.New(1000, t.TempDir())
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error)
	go func() { ended <- Listen(ctx, rt, Handler(rt, "127.0.0.1", port), "127.0.0.1", port) }()
	within(t, "the control channel", func() bool { _, err := instance.Control("level", nil); return err == nil })
	for _, step := range []struct {
		set, limit, want string
	}{{"", "", "Level: Build\n"}, {"look", "", "Level: Look\n"}, {"build", "8h", "(8:00 h left), then Look\n"}, {"build", "", "Level: Build\n"}} {
		text, err := instance.Control("level", url.Values{"set": {step.set}, "for": {step.limit}})
		if err != nil || !strings.Contains(text, step.want) {
			t.Errorf("%+v: %q %v", step, text, err)
		}
	}
	for _, args := range []url.Values{{"set": {"root"}}, {"set": {"build"}, "for": {"9h"}}, {"set": {"look"}, "for": {"1h"}}} {
		if text, err := instance.Control("level", args); err == nil || errors.Is(err, instance.ErrNoControl) {
			t.Errorf("%v: %q %v", args, text, err)
		}
	}
	if _, err := instance.Control("pair", nil); err == nil || errors.Is(err, instance.ErrNoControl) {
		t.Errorf("pair in local mode: %v", err)
	}
	stop()
	if err := <-ended; err != nil {
		t.Error(err)
	}
}
