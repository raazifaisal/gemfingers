package tools

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gemfingers/internal/config"
	"gemfingers/internal/runtime"
)

func contents(t *testing.T, ws string, names ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(ws, name))
		if err != nil {
			data = []byte("missing")
		}
		out[name] = string(data)
	}
	return out
}

func TestFileToolsAndARestoreStayInsideTheRole(t *testing.T) {
	rt, ws := protected(t)
	closed := []string{"src/main.go", "docs/legal/terms.md", "README.md"}
	all := append([]string{"docs/a.md"}, closed...)
	for _, name := range all {
		write(t, filepath.Join(ws, name), "one\n")
	}
	if err := os.Symlink(filepath.Join(ws, "src"), filepath.Join(ws, "docs", "out")); err != nil {
		t.Skip(err)
	}
	// A restore replaces the link src/in and does not follow it.
	if err := os.Symlink(filepath.Join(ws, "docs", "a.md"), filepath.Join(ws, "src", "in")); err != nil {
		t.Fatal(err)
	}
	for _, name := range all {
		if _, err := WriteFile(rt, "s", WriteFileIn{Path: filepath.Join(ws, name), Content: "two\n", Overwrite: true}); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(ws, "src", "later.go"), "x") // A restore with DeleteNew takes it away.
	rt.SetRoleLimits(&runtime.RoleLimits{Name: "r", Level: runtime.Build, Folders: []string{"docs"}, Keep: []string{"docs/legal"}})
	names := append(closed, "src/later.go")
	before := contents(t, ws, names...)
	for _, paths := range [][]string{
		nil, {"."}, {"docs"}, {"src"}, {"docs/legal"}, {"docs/legal/terms.md"}, {"docs/a.md", "src/main.go"}, {"DOCS/LEGAL"},
		{"docs/../src"}, {"docs/out"}, {"docs/out/main.go"}, {ws}, {filepath.Join(ws, "docs", "out", "main.go")}, {"README.md"}, {".git"},
		{"src/in"}, {filepath.Join(ws, "src", "in")},
	} {
		if text, err := Checkpoints(rt, CheckpointsIn{Action: "restore", ID: 1, Paths: paths, DeleteNew: true}, false); err == nil {
			t.Errorf("restore %q: %s", paths, text)
		}
	}
	for _, name := range []string{"src/main.go", "src/new.go", "docs/legal/terms.md", "docs/out/main.go", "DOCS/legal/new", "README.md", "docs/../src/main.go"} {
		if text, err := WriteFile(rt, "s", WriteFileIn{Path: ws + "/" + name, Content: "x", Overwrite: true}); err == nil {
			t.Errorf("write_file %s: %s", name, text)
		}
		if text, err := EditFile(rt, "s", EditFileIn{Path: ws + "/" + name, Target: "two", Replacement: "x"}); err == nil {
			t.Errorf("edit_file %s: %s", name, text)
		}
	}
	if after := contents(t, ws, names...); !maps.Equal(after, before) {
		t.Fatalf("the role did not hold: %v, before %v", after, before)
	}
	if text, err := Checkpoints(rt, CheckpointsIn{Action: "restore", ID: 1, Paths: []string{"docs/a.md"}}, false); err != nil || contents(t, ws, "docs/a.md")["docs/a.md"] != "one\n" {
		t.Errorf("a restore inside the folders does not work: %s %v", text, err)
	}
	if _, err := WriteFile(rt, "s", WriteFileIn{Path: filepath.Join(ws, "docs/sub/new.md"), Content: "x"}); err != nil {
		t.Error(err)
	}
}

func TestARoleCanNameEveryTool(t *testing.T) {
	names := slices.Sorted(maps.Keys(publishedArgs()))
	if want := slices.Sorted(slices.Values(runtime.RoleTools)); !slices.Equal(names, want) || len(names) != 16 {
		t.Errorf("the tools are %v, and a role can name %v", names, want)
	}
}

func roleText(name string, lines ...string) string {
	return "name: " + name + "\nuse when: always\n" + strings.Join(lines, "\n") + "\n"
}

// decide is the click of the owner on the only request that waits.
func decide(t *testing.T, rt *runtime.Runtime) {
	t.Helper()
	list := rt.PendingApprovals()
	if len(list) != 1 || !rt.DecideApproval(list[0].ID, true) {
		t.Fatalf("%d requests wait", len(list))
	}
}

func TestGeminiWorksInARole(t *testing.T) {
	rt, ws := protected(t)
	rt.SetAddresses("http://127.0.0.1:22501/web", "")
	client := connect(t, rt)
	path := filepath.Join(ws, "src", "a.txt")
	write(t, path, "one\n")
	role := func(wantFailed bool, args map[string]any, want string) string {
		t.Helper()
		text, failed := callTool(t, client, "role", args)
		if failed != wantFailed || !strings.Contains(text, want) {
			t.Fatalf("%v: %s", args, text)
		}
		return text
	}
	role(false, map[string]any{"Action": "list"}, "not accepted a role yet")
	role(true, map[string]any{"Action": "draft", "Text": "Be careful."}, "line 1 is not a line of a role")
	text := roleText("reader", "level: build", "tools: read_file, execute", "rules:", "- Only read.")
	role(false, map[string]any{"Action": "draft", "Text": text}, "has no effect yet")
	role(false, map[string]any{"Action": "list"}, "Waits for the owner")
	role(true, map[string]any{"Action": "use", "Name": "reader"}, "no accepted role")
	decide(t, rt)
	role(false, map[string]any{"Action": "show", "Name": "reader"}, "- Only read.")
	role(false, map[string]any{"Action": "use", "Name": "reader"}, "- Only read.")
	role(false, map[string]any{"Action": "list"}, "reader (active): use when always")
	if raw, now := contextNow(t, rt); now.Role != "reader" || now.RoleText != text || now.Level != "build" {
		t.Errorf("a new chat does not find the role: %s", raw)
	}

	if text, failed := callTool(t, client, "write_file", map[string]any{"Path": path, "Content": "x", "Overwrite": true}); !failed || !strings.Contains(text, `The role "reader" does not have the tool write_file`) {
		t.Errorf("%s", text)
	}
	role(true, map[string]any{"Action": "leave"}, "press Approve once")
	decide(t, rt)
	role(false, map[string]any{"Action": "leave"}, "No role is active now")
	role(false, map[string]any{"Action": "leave"}, "No role is active")
	if _, now := contextNow(t, rt); now.Role != "none" || now.RoleText != "" {
		t.Errorf("%+v", now)
	}
	if text, failed := callTool(t, client, "write_file", map[string]any{"Path": path, "Content": "two\n", "Overwrite": true}); failed {
		t.Error(text)
	}
}

// Gemini could give itself a role with a file of its own.
func TestTheRolesAreOutOfReach(t *testing.T) {
	rt, ws := protected(t)
	rt.SetAddresses("http://127.0.0.1:22502/web", "")
	if _, err := rt.DraftRole("s1", roleText("docs", "level: look", "checks: the real role")); err != nil {
		t.Fatal(err)
	}
	decide(t, rt)
	dir := config.WorkspaceData("roles", ws)
	file := filepath.Join(dir, "docs.md")
	if got, err := ReadFile(rt, "s1", ReadFileIn{Path: file}); err == nil {
		t.Errorf("read_file: %s", got.Text)
	}
	for _, name := range []string{file, filepath.Join(dir, "own.md")} {
		if _, err := WriteFile(rt, "s1", WriteFileIn{Path: name, Content: roleText("own", "level: wide"), Overwrite: true}); err == nil {
			t.Errorf("write_file wrote %s", name)
		}
	}
	if rt.SandboxActive() {
		out, err := Run(rt, "s1", RunIn{CommandLine: strings.NewReplacer("FILE", file, "DIR", dir, "WS", ws).Replace(
			`cat 'FILE'; echo x >> 'FILE'; printf 'name: own\nuse when: x\nlevel: wide\n' > 'DIR/own.md'; rm -f 'FILE'; mv 'DIR' 'WS/p'; ln 'FILE' 'WS/link'; mv 'DIR' 'DIR-2'; echo end`), WaitMsBeforeAsync: 9000})
		if err != nil || !strings.Contains(out, "end") || strings.Contains(out, "the real role") {
			t.Errorf("a command: %s %v", out, err)
		}
	}
	if r, err := rt.Role("docs"); err != nil || r.Text != roleText("docs", "level: look", "checks: the real role") || len(rt.Roles()) != 1 {
		t.Errorf("%+v %v", r, err)
	}
}
