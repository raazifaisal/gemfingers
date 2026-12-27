package tools

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/runtime"
)

func TestCapToolOutputPreservesUTF8(t *testing.T) {
	small := "hello 世界 🚀"
	if got := capToolOutput(small); got != small {
		t.Fatalf("small string modified: %q", got)
	}
	exact := strings.Repeat("x", maxToolOutputBytes)
	if got := capToolOutput(exact); got != exact {
		t.Fatalf("exact boundary string modified: len=%d", len(got))
	}

	for _, unit := range []string{"a", "中", "🚀", "a中🚀"} {
		big := strings.Repeat(unit, maxToolOutputBytes+1)
		got := capToolOutput(big)
		if len(got) > maxToolOutputBytes {
			t.Fatalf("unit %q exceeded cap: len=%d", unit, len(got))
		}
		if !utf8.ValidString(got) {
			t.Fatalf("unit %q produced invalid UTF-8", unit)
		}
		if !strings.Contains(got, "output truncated at 64 KB") {
			t.Fatalf("unit %q missing truncation notice", unit)
		}
	}
}

func TestGuideTextModes(t *testing.T) {
	if got := guideText("seatbelt"); !strings.Contains(got, "Seatbelt") || strings.Contains(got, "retried with Confirm") {
		t.Fatalf("unexpected seatbelt guide: %s", got)
	}
	if got := guideText("bwrap"); !strings.Contains(got, "bubblewrap") || !strings.Contains(got, "/tmp") || strings.Contains(got, "retried with Confirm") {
		t.Fatalf("unexpected bwrap guide: %s", got)
	}
	if got := guideText("none"); !strings.Contains(got, "Confirm") {
		t.Fatalf("unexpected fallback guide: %s", got)
	}
	if got := guideTextFor("none", true); !strings.Contains(got, "YOLO mode is active") || strings.Contains(got, "retried with Confirm") {
		t.Fatalf("unexpected YOLO none guide: %s", got)
	}
	if got := guideTextFor("seatbelt", true); !strings.Contains(got, "Seatbelt") || !strings.Contains(got, "YOLO mode is active") || strings.Contains(got, "retried with Confirm") {
		t.Fatalf("unexpected YOLO seatbelt guide: %s", got)
	}
	if got := guideText("none"); !strings.Contains(got, "same client share those claims") || !strings.Contains(got, "Local and stdio") {
		t.Fatalf("guide missing oauth claim sharing: %s", got)
	}
	for _, mode := range []string{"seatbelt", "none"} {
		got := guideText(mode)
		if !strings.Contains(got, "prefer this MCP server's tools") || !strings.Contains(got, "configured workspace") || !strings.Contains(got, "workspace_context") {
			t.Fatalf("expected workspace-first guidance in %s guide: %s", mode, got)
		}
		if mode == "none" && strings.Contains(got, "/tmp") {
			t.Fatalf("static none guide must not embed host paths: %s", got)
		}
	}
	noneGuide := guideText("none")
	if !strings.Contains(noneGuide, "Prefer edit_file") || !strings.Contains(noneGuide, "Use write_file mainly for creating new files") {
		t.Fatalf("expected edit_file preference guidance in guide: %s", noneGuide)
	}
}

func TestClaimOwnerFromBearerToken(t *testing.T) {
	rt := runtime.New(1000, t.TempDir())
	if got := claimOwner(rt, bearerRequest("good")); got != "" {
		t.Fatalf("lookup unset should not share, got %q", got)
	}
	rt.SetClaimOwnerLookup(func(token string) string {
		if token == "good" {
			return "client:gemini"
		}
		return ""
	})
	if got := claimOwner(rt, bearerRequest("good")); got != "client:gemini" {
		t.Fatalf("owner %q", got)
	}
	if got := claimOwner(rt, bearerRequest("other")); got != "" {
		t.Fatalf("unknown token owner %q", got)
	}
	if got := claimOwner(rt, &mcp.CallToolRequest{}); got != "" {
		t.Fatalf("missing extra owner %q", got)
	}
	if got := claimOwner(rt, nil); got != "" {
		t.Fatalf("nil request owner %q", got)
	}

	root := t.TempDir()
	rt = runtime.New(1000, root)
	rt.SetClaimOwnerLookup(func(token string) string {
		if token == "good" {
			return "client:gemini"
		}
		return ""
	})
	path := filepath.Join(root, "shared.txt")
	if _, err := WriteFile(rt, rt.Session("session-one", claimOwner(rt, bearerRequest("good"))).ID, WriteFileIn{Path: path, Content: "a"}); err != nil {
		t.Fatal(err)
	}
	later := rt.Session("session-two", claimOwner(rt, bearerRequest("good")))
	if _, err := EditFile(rt, later.ID, EditFileIn{Path: path, Target: "a", Replacement: "b"}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil || string(body) != "b" {
		t.Fatalf("file %q err %v", body, err)
	}
	stranger := rt.Session("session-three", claimOwner(rt, bearerRequest("other")))
	if _, err := WriteFile(rt, stranger.ID, WriteFileIn{Path: path, Content: "c", Overwrite: true}); err == nil || !strings.Contains(err.Error(), "claimed") {
		t.Fatalf("different or missing owner should be blocked, got %v", err)
	}
	local := rt.Session("session-four")
	if _, err := WriteFile(rt, local.ID, WriteFileIn{Path: path, Content: "d", Overwrite: true}); err == nil || !strings.Contains(err.Error(), "claimed") {
		t.Fatalf("session without an owner should be blocked, got %v", err)
	}
}

// The client sends Content first here. The log shows the flags before it, or they
// would be cut away.
func TestTheLogKeepsTheFlagsOfWriteFileBeforeContent(t *testing.T) {
	rt, ws := protected(t)
	client := connect(t, rt)
	for name, flag := range map[string]string{"progress.md": "Overwrite", "log.md": "Append"} {
		res, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "write_file", Arguments: map[string]any{
			"Content": strings.Repeat("a", 1000), "Path": filepath.Join(ws, name), flag: true,
		}})
		if err != nil || res.IsError {
			t.Fatalf("%+v %v", res, err)
		}
		act := rt.Activity()
		if last := act[len(act)-1]; !strings.HasPrefix(last.Args, `{"Path":`) || !strings.Contains(last.Args, name) || !strings.Contains(last.Args, `"`+flag+`":true`) {
			t.Errorf("%s: %.600s", name, last.Args)
		}
	}
}

func bearerRequest(token string) *mcp.CallToolRequest {
	return &mcp.CallToolRequest{
		Extra: &mcp.RequestExtra{
			Header: http.Header{"Authorization": []string{"Bearer " + token}},
		},
	}
}

func TestOutlinePlanAndDispatch(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	root := t.TempDir()
	goPath := filepath.Join(root, "app.go")
	if err := os.WriteFile(goPath, []byte("package app\n\nfunc Hello(name string) string { return name }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := runtime.New(1000, root)

	// 1. code_outline via Dispatch
	out, err := Dispatch(rt, "s1", "code_outline", map[string]any{"Path": goPath})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "func Hello(name string) string") {
		t.Fatalf("unexpected outline: %s", out)
	}

	// 2. manage_plan via Dispatch
	planText, err := Dispatch(rt, "s1", "manage_plan", map[string]any{
		"Action": "set",
		"Goal":   "Refactor auth",
		"Steps": []map[string]any{
			{"Title": "Inspect routes", "Status": "done"},
			{"Title": "Update middleware", "Status": "in_progress", "Note": "handling OAuth"},
		},
		"Findings": []string{"token validated in internal/oauth"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(planText, "Refactor auth") || !strings.Contains(planText, "handling OAuth") {
		t.Fatalf("unexpected plan text: %s", planText)
	}
	gotPlan, err := Dispatch(rt, "s1", "manage_plan", map[string]any{"Action": "get"})
	if err != nil || !strings.Contains(gotPlan, "token validated in internal/oauth") {
		t.Fatalf("unexpected get plan: %q err=%v", gotPlan, err)
	}
	if _, err := Dispatch(rt, "s1", "manage_plan", map[string]any{"Action": "clear"}); err != nil {
		t.Fatal(err)
	}
	cleared, err := Dispatch(rt, "s1", "manage_plan", map[string]any{"Action": "get"})
	if err != nil || !strings.Contains(cleared, `"active":false`) {
		t.Fatalf("expected cleared plan, got %q err=%v", cleared, err)
	}

	// 3. OAuth same-owner sessions share the memory of scripts across batch reconnects.
	rt.SetClaimOwnerLookup(func(token string) string {
		if token == "good" {
			return "client:gemini"
		}
		return ""
	})
	oa1 := rt.Session("oauth-batch-1", claimOwner(rt, bearerRequest("good"))).ID
	oa2 := rt.Session("oauth-batch-2", claimOwner(rt, bearerRequest("good"))).ID
	other := rt.Session("oauth-other", claimOwner(rt, bearerRequest("other"))).ID

	if _, err := rt.MemorySet(oa1, "k", json.RawMessage(`{"ok":true}`)); err != nil {
		t.Fatal(err)
	}
	if shared, ok := rt.MemoryGet(oa2, "k"); !ok || string(shared) != `{"ok":true}` {
		t.Fatalf("same OAuth owner should share memory, got %q", shared)
	}
	if isolated, ok := rt.MemoryGet(other, "k"); ok {
		t.Fatalf("different OAuth owner should be isolated, got %q", isolated)
	}
	if _, err := ManagePlan(rt, PlanIn{Action: "set", Goal: "Shared goal"}); err != nil {
		t.Fatal(err)
	}
	sharedPlan, err := ManagePlan(rt, PlanIn{Action: "get"})
	if err != nil || !strings.Contains(sharedPlan, "Shared goal") {
		t.Fatalf("all sessions share the plan of the workspace, got %q err=%v", sharedPlan, err)
	}

	// 4. Concurrent Session(..., owner) updates with MemorySet and ManagePlan must be race-free.
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			sid := "race-session"
			rt.Session(sid, "client:gemini")
			_, _ = rt.MemorySet(sid, fmt.Sprintf("k%d", idx%4), json.RawMessage(fmt.Sprintf(`{"n":%d}`, idx)))
			_, _ = ManagePlan(rt, PlanIn{
				Action: "set",
				Goal:   "Concurrent check",
				Steps:  []runtime.PlanStep{{Title: "Check", Status: "in_progress"}},
			})
		}()
	}
	wg.Wait()
}

func TestPasswordForATaskIsNotInTheAuditLog(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("the command needs a Unix shell")
	}
	rt := runtime.New(1000, t.TempDir())
	t.Cleanup(func() { rt.KillAll() })
	log := filepath.Join(t.TempDir(), "audit.jsonl")
	rt.SetAuditLog(log)
	client := connect(t, rt)
	start := func() string {
		text, err := Run(rt, "stateless", RunIn{CommandLine: "printf 'Password: '; read a; echo ended", WaitMsBeforeAsync: 500, NeedsInput: true})
		if err != nil {
			t.Fatal(err)
		}
		_, id, _ := strings.Cut(text, "task id: ")
		return strings.Fields(id)[0]
	}
	call := func(args map[string]any) {
		if _, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "manage_task", Arguments: args}); err != nil {
			t.Fatal(err)
		}
	}
	id := start()
	call(map[string]any{"Action": "send_input", "TaskId": id, "input": "hunter1zz\n"}) // refused: a wrong name
	call(map[string]any{"Action": "send_input", "TaskId": id, "Input": 424299})        // refused: a number
	call(map[string]any{"Action": "sendinput", "TaskId": id, "Input": "hunter4zz\n"})  // refused: a wrong action
	// A name that is no tool of this server. In the JSON of a client, an escaped letter can hide a secret.
	for _, args := range []any{map[string]any{"TaskId": id, "Input": "hunter5zz\n"}, json.RawMessage(`{"text":"hunter6\u007az."}`)} {
		if _, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "send_input", Arguments: args}); err == nil {
			t.Error("there is no tool send_input")
		}
	}
	call(map[string]any{"Action": "send_input", "TaskId": id, "Input": "hunter2zz\n"})
	id = start()
	if _, err := Dispatch(rt, "stateless", "manage_task", map[string]any{"Action": "send_input", "TaskId": id, "Input": "hunter3zz\n"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(raw); strings.Contains(got, "zz") || strings.Contains(got, "4242") || strings.Contains(got, "hunter") || strings.Count(got, "10 bytes") != 6 {
		t.Errorf("audit log:\n%s", got)
	}
}
