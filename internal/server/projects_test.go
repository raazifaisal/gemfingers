package server

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/config"
	"gemfingers/internal/pathid"
	"gemfingers/internal/runtime"
	"gemfingers/internal/settings"
)

// twoProjects is a server for the first of two folders. restarts gets a value for each
// time when it would start again.
func twoProjects(t *testing.T) (a *about, rt *runtime.Runtime, one, two string, restarts chan bool) {
	t.Helper()
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	dir := pathid.Canonical(t.TempDir())
	one, two = filepath.Join(dir, "one"), filepath.Join(dir, "two")
	for _, folder := range []string{one, two} {
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cfg, _ := config.Defaults()
	cfg.Workspace, cfg.Projects = one, []string{one, two}
	if _, err := config.Write(cfg); err != nil {
		t.Fatal(err)
	}
	started, err := settings.Load()
	if err != nil {
		t.Fatal(err)
	}
	restarts = make(chan bool, 9)
	rt = runtime.New(1000, one)
	h := HandlerWith(rt, Options{ListenPort: 22077, Started: started, Restart: Restart{
		Can: func() error { return nil }, Now: func(string, []string) { restarts <- true }, Served: []string{one, two},
	}}).(*localHandler)
	return &h.about, rt, one, two, restarts
}

func workspaceNow(t *testing.T) string {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Workspace
}

func TestGeminiSwitchesTheProject(t *testing.T) {
	_, rt, one, two, restarts := twoProjects(t)
	list := rt.Projects()
	if now, all := list.List(); now != "one" || strings.Join(all, ",") != "one,two" {
		t.Errorf("%q %q", now, all)
	}
	if _, err := list.Open("three"); err == nil || !strings.Contains(err.Error(), "one, two") {
		t.Errorf("a wrong name: %v", err)
	}
	if _, err := list.Open(two); err == nil {
		t.Error("a path was taken as a name")
	}
	if text, err := list.Open("one"); text != "" || err != nil {
		t.Errorf("the present project: %q %v", text, err)
	}
	// A switch would end the limits of a role.
	if _, err := rt.DraftRole("s", "name: reader\nuse when: always\nlevel: look\n"); err != nil {
		t.Fatal(err)
	}
	if waiting := rt.PendingApprovals(); len(waiting) != 1 || !rt.DecideApproval(waiting[0].ID, true) {
		t.Fatalf("%+v", waiting)
	}
	if _, err := rt.UseRole("s", "reader"); err != nil {
		t.Fatal(err)
	}
	if _, err := list.Open("two"); err == nil || !strings.Contains(err.Error(), "role") {
		t.Errorf("a switch out of a role: %v", err)
	}
	if _, err := rt.LeaveRole("s"); err != nil {
		if waiting := rt.PendingApprovals(); len(waiting) != 1 || !rt.DecideApproval(waiting[0].ID, true) {
			t.Fatal(err)
		}
		if _, err = rt.LeaveRole("s"); err != nil {
			t.Fatal(err)
		}
	}
	if workspaceNow(t) != one || len(restarts) != 0 {
		t.Fatal("something changed")
	}
	// Gemini sends it twice. Both get the answer, and the server starts again once.
	first, err1 := list.Open("two")
	second, err2 := list.Open("two")
	if err1 != nil || err2 != nil || first == "" || first != second || len(restarts) != 0 {
		t.Fatalf("%q %v, %q %v, %d", first, err1, second, err2, len(restarts))
	}
	if _, err := list.Open("one"); err == nil {
		t.Error("a second switch during the first")
	}
	if workspaceNow(t) != two {
		t.Error("config.json has the old project")
	}
	time.Sleep(answerTime + 300*time.Millisecond)
	if len(restarts) != 1 {
		t.Errorf("%d starts", len(restarts))
	}
}

// A call must not end in the wrong project: not in the last second of the old one, and
// not in the new one when the chat does not know of it.
func TestNoCallInTheWrongProject(t *testing.T) {
	a, _, _, _, _ := twoProjects(t)
	ran := 0
	handle := a.waitForSwitch(func(context.Context, string, mcp.Request) (mcp.Result, error) {
		ran++
		return &mcp.CallToolResult{}, nil
	})
	call := func(name, args string) bool {
		t.Helper()
		before := ran
		result, err := handle(context.Background(), "tools/call", &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: name, Arguments: json.RawMessage(args)}})
		if err != nil || (ran > before) == result.(*mcp.CallToolResult).IsError {
			t.Fatalf("%s: %v %+v", name, err, result)
		}
		return ran > before
	}
	const about, command = "workspace_context", "run_command"
	if !call(about, "{}") || !call(command, "{}") {
		t.Error("refused without a switch")
	}
	a.turn.moved = true
	if call(command, "{}") || !call(about, "{}") || !call(command, "{}") {
		t.Error("after a switch, workspace_context comes first")
	}
	a.turn.to = "/code/two"
	if call(command, "{}") || call(about, "{}") || call(about, "") || !call(about, `{"Project":"two"}`) {
		t.Error("during a switch, only the same call again gets an answer")
	}
}

func TestASwitchThatMustNotBe(t *testing.T) {
	a, rt, one, two, restarts := twoProjects(t)
	if _, err := a.open(filepath.Join(two, "gone")); err == nil {
		t.Error("a folder that is not there")
	}
	a.opt.Restart.Can = func() error { return errors.New("not now") }
	if _, err := a.open(two); err == nil {
		t.Error("a server that cannot start again")
	}
	a.opt.Restart.Can = func() error { return nil }
	// A setting that waits for the next start: only the owner starts it.
	if _, err := settings.Save(map[string]any{"showHome": true}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Projects().Open("two"); err == nil || !strings.Contains(err.Error(), "only the owner") {
		t.Errorf("Gemini switches on what the owner has changed: %v", err)
	}
	if workspaceNow(t) != one || len(restarts) != 0 {
		t.Fatal("something changed")
	}
	if _, err := a.open(two); err != nil {
		t.Errorf("the owner: %v", err)
	}
}

// Gemini can put a link in the place of a project that lies inside the present one.
func TestGeminiCannotPutAnotherFolderOnTheList(t *testing.T) {
	a, rt, one, _, restarts := twoProjects(t)
	app, private := filepath.Join(one, "app"), filepath.Join(filepath.Dir(one), "private")
	for _, folder := range []string{app, private} {
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.serve(app); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(app); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(private, app); err != nil {
		t.Skip(err)
	}
	if _, err := rt.Projects().Open("app"); err == nil || !strings.Contains(err.Error(), "gemfingers open") || strings.Contains(err.Error(), private) {
		t.Errorf("the link: %v", err)
	}
	cfg, err := config.Load()
	if err != nil || cfg.Workspace != one || slices.Contains(cfg.Projects, private) || a.turn.now() != "" || len(restarts) != 0 {
		t.Fatalf("something changed: %q %q %v", cfg.Workspace, cfg.Projects, err)
	}
	// The owner can choose it. The list then has the real folder, once.
	if _, err := a.open(app); err != nil {
		t.Fatal(err)
	}
	if cfg, err = config.Load(); err != nil || cfg.Workspace != private || slices.Contains(cfg.Projects, app) {
		t.Errorf("the owner: %q %q %v", cfg.Workspace, cfg.Projects, err)
	}
}

// A project on the owner's list is not for Gemini before he serves it.
func TestGeminiSeesOnlyWhatIsServed(t *testing.T) {
	a, rt, one, two, restarts := twoProjects(t)
	list := rt.Projects()
	if _, err := a.unserve(one); err == nil {
		t.Error("the present project was taken away")
	}
	if _, err := a.unserve(two); err != nil {
		t.Fatal(err)
	}
	if now, all := list.List(); now != "one" || strings.Join(all, ",") != "one" {
		t.Errorf("%q %q", now, all)
	}
	if _, err := list.Open("two"); err == nil || strings.Contains(err.Error(), two) {
		t.Errorf("a project that is not served: %v", err)
	}
	if _, err := a.serve(filepath.Join(two, "gone")); err == nil {
		t.Error("a folder that is not there")
	}
	for range 2 {
		if _, err := a.serve(two); err != nil {
			t.Fatal(err)
		}
	}
	if s := a.state(); !slices.Equal(s.Served, []string{one, two}) || workspaceNow(t) != one || len(restarts) != 0 {
		t.Errorf("served: %q, the project %s", s.Served, workspaceNow(t))
	}
	if text, err := list.Open("two"); err != nil || text == "" {
		t.Errorf("a served project: %q %v", text, err)
	}
	if _, err := a.serve(one); err == nil {
		t.Error("a change during a switch")
	}
}
