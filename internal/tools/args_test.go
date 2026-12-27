package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/codemode"
	"gemfingers/internal/runtime"
)

const victimText = "line1\nline2\nline3\n"

// badCalls are argument mistakes that must never reach a file.
func badCalls(path string) []struct {
	name, tool string
	args       map[string]any
	want       []string
} {
	return []struct {
		name, tool string
		args       map[string]any
		want       []string
	}{
		{"wrong letter case", "write_file", map[string]any{"Path": path, "content": "x", "Overwrite": true}, []string{`"content"`, `did you mean "Content"`, "Content (required)"}},
		{"missing content", "write_file", map[string]any{"Path": path, "Overwrite": true}, []string{`missing required argument "Content"`}},
		{"null content", "write_file", map[string]any{"Path": path, "Content": nil, "Overwrite": true}, []string{`missing required argument "Content"`}},
		{"content is a dict", "write_file", map[string]any{"Path": path, "Content": map[string]any{"a": 1}, "Overwrite": true}, []string{"Content must be a string"}},
		{"content is a number", "write_file", map[string]any{"Path": path, "Content": 5, "Overwrite": true}, []string{"Content must be a string"}},
		{"near name", "edit_file", map[string]any{"Path": path, "Target": "line2", "ReplacementText": "x"}, []string{`did you mean "Replacement"`}},
		{"missing replacement", "edit_file", map[string]any{"Path": path, "Target": "line2"}, []string{`missing required argument "Replacement"`}},
		{"unknown next to all required", "edit_file", map[string]any{"Path": path, "Target": "line2", "Replacement": "x", "replace_all": true}, []string{`did you mean "ReplaceAll"`}},
		{"integer as text", "read_file", map[string]any{"Path": path, "StartLine": "2"}, []string{"StartLine must be an integer"}},
		{"nested step", "manage_plan", map[string]any{"Action": "set", "Goal": "g", "Steps": []any{map[string]any{"Title": "t", "State": "done"}}}, []string{`Steps[0]`, `"Status"`}},
	}
}

func TestCodeModeRejectsBadArguments(t *testing.T) {
	root := t.TempDir()
	rt := runtime.New(1000, root)
	path := filepath.Join(root, "victim.txt")
	for _, tc := range badCalls(path) {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(victimText), 0o644); err != nil {
				t.Fatal(err)
			}
			out, err := Dispatch(rt, "s1", tc.tool, tc.args)
			if err == nil {
				t.Fatalf("accepted: %s", out)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("message %q lacks %q", err, want)
				}
			}
			if got, _ := os.ReadFile(path); string(got) != victimText {
				t.Fatalf("file changed to %q", got)
			}
		})
	}
	if _, err := Dispatch(rt, "s1", "write_file", map[string]any{"Path": path, "Content": "", "Overwrite": true}); err != nil {
		t.Fatalf("an explicit empty Content must work: %v", err)
	}
	if got, _ := os.ReadFile(path); len(got) != 0 {
		t.Fatalf("file is %q", got)
	}
}

func TestMCPCallsRejectBadArguments(t *testing.T) {
	root := t.TempDir()
	rt := runtime.New(1000, root)
	session := connect(t, rt)
	path := filepath.Join(root, "victim.txt")
	for _, tc := range badCalls(path) {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(victimText), 0o644); err != nil {
				t.Fatal(err)
			}
			res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tc.tool, Arguments: tc.args})
			if err != nil {
				t.Fatal(err)
			}
			text := res.Content[0].(*mcp.TextContent).Text
			if !res.IsError {
				t.Fatalf("accepted: %s", text)
			}
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Errorf("message %q lacks %q", text, want)
				}
			}
			if got, _ := os.ReadFile(path); string(got) != victimText {
				t.Fatalf("file changed to %q", got)
			}
		})
	}
}

// The two hints of run_command do not change what runs, so scripts may omit them.
func TestCodeModeRunCommandNeedsOnlyTheCommandLine(t *testing.T) {
	rt := runtime.New(1000, t.TempDir())
	t.Cleanup(func() { rt.KillAll() })
	out, err := Dispatch(rt, "s1", "run_command", map[string]any{"CommandLine": "echo hi"})
	if err != nil || !strings.Contains(out, "hi") {
		t.Fatalf("%q %v", out, err)
	}
}

// Google keeps a snapshot of the tool list, so the check must not change it.
func TestArgumentCheckLeavesPublishedSchemasAlone(t *testing.T) {
	tools, err := connect(t, runtime.New(1000, t.TempDir())).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		raw, _ := json.Marshal(tool.InputSchema)
		if strings.Contains(string(raw), "additionalProperties") {
			t.Errorf("%s publishes additionalProperties: %s", tool.Name, raw)
		}
	}
}

// The owner of a remote server allows a command on the audit page, where Confirm
// does nothing, and a task belongs to the client and not to one session. Gemini
// pays for these texts at every request, so they must stay short.
func TestTextsForGeminiAgreeWithTheServer(t *testing.T) {
	tools, err := connect(t, runtime.New(1000, t.TempDir())).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		raw, _ := json.Marshal(tool.InputSchema)
		switch tool.Name {
		case "manage_task":
			if strings.Contains(tool.Description, "this session") || len(tool.Description) > 72 {
				t.Errorf("manage_task: %s", tool.Description)
			}
		case "run_command":
			if !strings.Contains(string(raw), "Only in local mode") {
				t.Errorf("run_command: %s", raw)
			}
		}
	}
	if _, text, _ := strings.Cut(guideText("none"), "Destructive commands"); !strings.Contains(text, "Remote: the answer says what to do.") || strings.Contains(text, "retried with Confirm") {
		t.Errorf("guide: %s", text)
	}
}

func connect(t *testing.T, rt *runtime.Runtime) *mcp.ClientSession {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	mgr := codemode.NewManager()
	Mount(server, rt, mgr)
	MountCode(server, rt, mgr)
	clientSide, serverSide := mcp.NewInMemoryTransports()
	if _, err := server.Connect(context.Background(), serverSide, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(), clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// Every file change, also one from a script, runs the checkpoint hook first.
func TestBeforeChangeRunsForEveryFileChange(t *testing.T) {
	root := t.TempDir()
	rt := runtime.New(1000, root)
	path := filepath.Join(rt.Root(), "a.txt")
	var reasons []string
	var fail error
	rt.SetChangeHooks(runtime.ChangeHooks{Before: func(session, reason string) error {
		reasons = append(reasons, session+" "+reason)
		return fail
	}})
	write := map[string]any{"Path": path, "Content": "one", "Overwrite": true}
	edit := map[string]any{"Path": path, "Target": "one", "Replacement": "two"}
	for _, step := range []struct {
		tool string
		args map[string]any
	}{{"write_file", write}, {"write_file", write}, {"edit_file", edit}} { // The second call changes nothing.
		if _, err := Dispatch(rt, "s1", step.tool, step.args); err != nil {
			t.Fatal(err)
		}
	}
	want := "s1 write_file: " + path + "\ns1 edit_file: " + path
	if got := strings.Join(reasons, "\n"); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	fail = errors.New("no checkpoint")
	if _, err := Dispatch(rt, "s1", "write_file", write); err == nil || !strings.Contains(err.Error(), "no checkpoint") {
		t.Fatalf("got %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "two" {
		t.Fatalf("changed without a checkpoint: %q", got)
	}
}

func TestSingleReads(t *testing.T) {
	for call, want := range map[string]bool{
		`read_file {"Path":"/a"}`: true, `read_file {"Path":"/a","Paths":null}`: true, `read_file {"Paths":["/a","/b"]}`: false,
		`grep_search {}`: true, `find_by_name {}`: true, `list_dir {}`: true, `code_outline {}`: true,
		`execute {}`: false, `edit_file {"Path":"/a"}`: false, `run_command {}`: false, `manage_task {}`: false,
	} {
		name, args, _ := strings.Cut(call, " ")
		if got := singleRead(&mcp.CallToolParamsRaw{Name: name, Arguments: json.RawMessage(args)}); got != want {
			t.Errorf("%s: %v", call, got)
		}
	}
}
