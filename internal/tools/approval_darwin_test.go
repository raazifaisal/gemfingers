package tools

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gemfingers/internal/checkpoint"
	"gemfingers/internal/runtime"
)

// approvals is a project in remote mode: with Git, an ignored folder, an ignored
// password file, and a file that is too large for a checkpoint.
func approvals(t *testing.T) (*runtime.Runtime, string) {
	t.Helper()
	rt, ws := protected(t)
	if !rt.SandboxActive() {
		t.Skip("needs the sandbox")
	}
	rt.SetWebApproval(true, "/web")
	write(t, filepath.Join(ws, ".gitignore"), "dist/\nnode_modules/\n.env\n")
	write(t, filepath.Join(ws, "a.txt"), "one\n")
	write(t, filepath.Join(ws, "src/b.txt"), "two\n")
	write(t, filepath.Join(ws, "dist/out.js"), "built")
	write(t, filepath.Join(ws, "node_modules/x/index.js"), "x")
	write(t, filepath.Join(ws, ".env"), "KEY=value-of-the-key\n")
	shell(t, ws, "git init -q . && git add . && git -c user.name=a -c user.email=a@b.example commit -qm one")
	write(t, filepath.Join(ws, "a.txt"), "changed\n")
	write(t, filepath.Join(ws, "src/new.txt"), "never committed\n")
	return rt, ws
}

func try(t *testing.T, rt *runtime.Runtime, command string) error {
	t.Helper()
	text, err := runtime.RunCommand(rt, rt.Session("s1"), command, false, 5000, false)
	if err == nil && !strings.Contains(text, "code 0") {
		t.Errorf("%q: %s", command, text)
	}
	return err
}

// Decision 7: no question when a checkpoint can bring the result back, and it does.
func TestNoQuestionWhenACheckpointBringsItBack(t *testing.T) {
	rt, ws := approvals(t)
	for _, command := range []string{
		"git reset --hard", "git checkout -- a.txt", "git restore .", "git clean -fd",
		"rm a.txt", "rm -rf src", "rm src/new.txt", "rm -f src/*.txt", "cd src && rm -rf ./*", "if [ -d src ]; then rm -rf src; fi",
	} {
		if err := try(t, rt, command); err != nil {
			t.Errorf("%q asks: %v", command, err)
			continue
		}
		if _, err := Checkpoints(rt, CheckpointsIn{Action: "restore", ID: newest(t, rt)}, true); err != nil {
			t.Fatalf("%q: %v", command, err)
		}
		for name, want := range map[string]string{"a.txt": "changed\n", "src/b.txt": "two\n", "src/new.txt": "never committed\n", "dist/out.js": "built"} {
			if got, _ := os.ReadFile(filepath.Join(ws, name)); string(got) != want {
				t.Fatalf("%q: %s is %q after the restore", command, name, got)
			}
		}
	}
	if pending := rt.PendingApprovals(); len(pending) > 0 {
		t.Errorf("%d requests", len(pending))
	}
}

// Decision 7: everything else still asks, and nothing has happened by then.
func TestAQuestionWhenACheckpointCannotBringItBack(t *testing.T) {
	rt, ws := approvals(t)
	big := filepath.Join(ws, "big.bin")
	write(t, big, strings.Repeat("0123456789abcdef", 6<<16))
	outside := filepath.Join(filepath.Dir(ws), "outside-"+filepath.Base(ws))
	write(t, filepath.Join(outside, "x"), "x")
	defer os.RemoveAll(outside)
	asks := func(command, why string) {
		t.Helper()
		err := try(t, rt, command)
		if err == nil || !strings.Contains(err.Error(), "Approve once") || !strings.Contains(err.Error(), why) {
			t.Errorf("%q: %v, want a question with %q", command, err, why)
		}
	}
	for command, why := range map[string]string{
		"rm -rf dist": "dist", "rm dist/out.js": "dist", "rm -rf node_modules": "node_modules", "rm -rf node_modules/x": "node_modules", "rm .env": ".env", "rm big.bin": "over 5 MB",
		"rm -f *": "", "rm -rf " + outside: "", "rm " + outside + "/x": "", "bash -c 'rm -rf dist'": "",
		"git clean -fdx": "", "git clean -fdX": "", "git clean -fd": "big.bin", "git checkout -- . && git clean -fd": "", "git -C . reset --hard": "",
		"git push": "git push", "git push origin main": "git push", "bash -c 'git push'": "git push", "true && git push --dry-run": "git push",
		"echo x > .envrc": "starts programs", "mkdir -p .husky; echo x > .husky/pre-commit": "starts programs", "tee .vscode/tasks.json < a.txt": "starts programs",
	} {
		asks(command, why)
	}
	for _, name := range []string{"dist/out.js", "node_modules/x/index.js", ".env", "big.bin", "src/new.txt"} {
		if _, err := os.Stat(filepath.Join(ws, name)); err != nil {
			t.Error(err)
		}
	}
	for _, name := range []string{".envrc", ".husky"} {
		if _, err := os.Lstat(filepath.Join(ws, name)); err == nil {
			t.Errorf("%s was made", name)
		}
	}
	if len(rt.PendingApprovals()) == 0 {
		t.Fatal("no requests")
	}

	// The answer of the owner is good for this command, once.
	pending := rt.PendingApprovals()
	i := slices.IndexFunc(pending, func(a runtime.Approval) bool { return a.Command == "rm -rf dist" })
	rt.DecideApproval(pending[i].ID, true)
	if err := try(t, rt, "rm -rf dist"); err != nil {
		t.Fatalf("after the approval: %v", err)
	}
	write(t, filepath.Join(ws, "dist/out.js"), "built")
	asks("rm -rf dist", "dist")

	checkpoint.Open(rt.Root()).SetOff(true)
	defer checkpoint.Open(rt.Root()).SetOff(false)
	asks("git reset --hard", "checkpoints")
	asks("rm a.txt", "checkpoints")
}

// Decision 7: a file that starts programs by itself needs the owner, also through
// a file tool. The approval is good for exactly this text and not as a command.
func TestAFileThatStartsProgramsNeedsTheOwner(t *testing.T) {
	rt, ws := approvals(t)
	write(t, filepath.Join(ws, ".vscode/tasks.json"), `{"tasks": []}`)
	content := "\nrm -rf dist\n"
	attempt := func(name, content string) error {
		_, err := WriteFile(rt, "s1", WriteFileIn{Path: filepath.Join(ws, name), Content: content, Overwrite: true})
		return err
	}
	for _, name := range []string{".envrc", ".husky/pre-commit", ".vscode/launch.json", "sub/.envrc"} {
		if err := attempt(name, content); err == nil || !strings.Contains(err.Error(), "Approve once") {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Lstat(filepath.Join(ws, name)); err == nil {
			t.Errorf("%s was written", name)
		}
	}
	if _, err := EditFile(rt, "s1", EditFileIn{Path: filepath.Join(ws, ".vscode/tasks.json"), Target: "[]", Replacement: "[1]"}); err == nil || !strings.Contains(err.Error(), "Approve once") {
		t.Errorf("edit_file: %v", err)
	}
	for _, name := range []string{"package.json", ".vscode/settings.json", "envrc.md"} {
		if err := attempt(name, "{}"); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, item := range rt.PendingApprovals() {
		if !strings.Contains(item.Command, strings.TrimSpace(content)) && !strings.Contains(item.Command, "[1]") {
			t.Errorf("the owner does not see the content: %q", item.Command)
		}
		rt.DecideApproval(item.ID, true)
		if strings.Contains(item.Command, ".envrc") {
			if err := try(t, rt, item.Command); err == nil {
				t.Error("the approval of a file was good for a command")
			}
		}
	}
	// The owner decides about a text that he sees as a whole.
	before := len(rt.PendingApprovals())
	if err := attempt(".envrc", strings.Repeat("# fill\n", 10_000)+content); err == nil || strings.Contains(err.Error(), "Approve once") || len(rt.PendingApprovals()) != before {
		t.Errorf("a text that is too long to read: %v", err)
	}
	if err := attempt(".envrc", strings.Repeat("# fill\n", 1500)+content); err == nil {
		t.Error("a long text was written")
	}
	if !slices.ContainsFunc(rt.PendingApprovals(), func(a runtime.Approval) bool { return strings.HasSuffix(a.Command, content) }) {
		t.Error("the end of a long text is not shown")
	}
	if err := attempt(".envrc", content+"#"); err == nil {
		t.Error("the approval was good for another text")
	}
	if err := attempt(".envrc", content); err != nil {
		t.Errorf("after the approval: %v", err)
	}
	if err := attempt(".envrc", content); err == nil {
		t.Error("the approval was good twice")
	}
}

func newest(t *testing.T, rt *runtime.Runtime) int {
	t.Helper()
	list, _, err := checkpoint.Open(rt.Root()).List()
	if err != nil || len(list) == 0 {
		t.Fatalf("no checkpoint: %v", err)
	}
	id := 0
	for _, item := range list {
		id = max(id, item.ID)
	}
	return id
}
