package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gemfingers/internal/runtime"
)

// inRole starts a role that the owner accepts, with his click when it needs one.
func inRole(t *testing.T, rt *runtime.Runtime, text string) {
	t.Helper()
	rt.SetAddresses("http://127.0.0.1:22511/web", "")
	if _, err := rt.DraftRole("s1", text); err != nil {
		t.Fatal(err)
	}
	decide(t, rt)
	name, _, _ := strings.Cut(strings.TrimPrefix(text, "name: "), "\n")
	if _, err := rt.UseRole("s1", name); err != nil {
		decide(t, rt)
		if _, err := rt.UseRole("s1", name); err != nil {
			t.Fatal(err)
		}
	}
}

// Whatever the role says, the lower one of the two levels holds, for the file
// tools, for commands, and in what a new chat reads.
func TestARoleUnderEachLevel(t *testing.T) {
	rt, ws := protected(t)
	if !rt.SandboxActive() {
		t.Skip("needs the sandbox")
	}
	client := connect(t, rt)
	write(t, filepath.Join(ws, "src/a.txt"), "one\n")
	for _, role := range []runtime.Level{runtime.Look, runtime.Build, runtime.Wide} {
		if err := rt.SetLevel(runtime.Build, 0); err != nil { // In look, nobody changes the role.
			t.Fatal(err)
		}
		inRole(t, rt, roleText(role.String()+"-role", "level: "+role.String(), "folders: src"))
		for _, owner := range []runtime.Level{runtime.Wide, runtime.Build, runtime.Look} {
			if err := rt.SetLevel(owner, 0); err != nil {
				t.Fatal(err)
			}
			want, where := min(owner, role), role.String()+" under "+owner.String()
			raw, now := contextNow(t, rt)
			if rt.Effective() != want || now.Level != want.String() || now.Role != role.String()+"-role" {
				t.Errorf("%s: %s, %s", where, rt.Effective(), raw)
			}
			shell(t, ws, "rm -f src/b.txt src/c.txt b.txt c.txt")
			for name, inside := range map[string]bool{"src/b.txt": true, "b.txt": false} {
				text, failed := callTool(t, client, "write_file", map[string]any{"Path": filepath.Join(ws, name), "Content": where}) // Another text each time: the same one within a second is a double.
				if allowed := inside && want != runtime.Look; exists(filepath.Join(ws, name)) != allowed || failed == allowed {
					t.Errorf("%s: write_file for %s: failed %v, %s", where, name, failed, text)
				}
			}
			text, failed := callTool(t, client, "run_command", map[string]any{"CommandLine": "echo x > c.txt; echo x > src/c.txt; cat src/a.txt", "toolSummary": "x", "WaitMsBeforeAsync": 9000})
			if failed || !strings.Contains(text, "one") || exists(filepath.Join(ws, "c.txt")) || exists(filepath.Join(ws, "src/c.txt")) != (want != runtime.Look) {
				t.Errorf("%s: a command: failed %v, %s", where, failed, text)
			}
		}
	}
}

// check is a tool like the others: a role can leave it out. The tests that it runs
// have the write rules of the role.
func TestCheckInARole(t *testing.T) {
	rt, ws := withTests(t)
	inRole(t, rt, roleText("reader", "level: build", "tools: read_file, run_command"))
	client := connect(t, rt)
	if text, failed := callTool(t, client, "check", map[string]any{"All": true}); !failed || !strings.Contains(text, `The role "reader" does not have the tool check`) {
		t.Errorf("%s", text)
	}
	write(t, filepath.Join(ws, "test_a.py"), "import unittest\nimport a\n\nclass T(unittest.TestCase):\n    def test_a(self):\n        open('src/made', 'w').close()\n        self.assertEqual(a.value, 1)\n"+
		"    def test_b(self):\n        with self.assertRaises(OSError): open('made', 'w')\n")
	write(t, filepath.Join(ws, "src/x"), "")
	inRole(t, rt, roleText("tester", "level: build", "tools: read_file, edit_file, check", "folders: src, a.py"))
	has(t, checked(t, rt, true), "Check result: no failures\n2 tests passed")
	if _, failed := callTool(t, client, "edit_file", map[string]any{"Path": filepath.Join(ws, "a.py"), "Target": "1", "Replacement": "2"}); failed {
		t.Fatal("no edit in a folder of the role")
	}
	has(t, checked(t, rt, false), "Check result: failures\n")
	if text, failed := callTool(t, client, "edit_file", map[string]any{"Path": filepath.Join(ws, "test_a.py"), "Target": "1)", "Replacement": "2)"}); !failed {
		t.Errorf("the role changed the test: %s", text)
	}
}

// A role can close .git for commands, or open it. In both cases no setting that
// starts a program stays, and the server can remove one that somebody else made.
func TestTheRuleForGitHoldsInARole(t *testing.T) {
	rt, ws := protected(t)
	if !rt.SandboxActive() {
		t.Skip("needs the sandbox")
	}
	write(t, filepath.Join(ws, "src/a.txt"), "one\n")
	shell(t, ws, "git init -q .")
	config := func() string { data, _ := os.ReadFile(filepath.Join(ws, ".git/config")); return string(data) }

	inRole(t, rt, roleText("closed", "level: build", "folders: src"))
	before := config()
	ran(t, rt, "git config core.fsmonitor evil; git config user.name x")
	if config() != before {
		t.Errorf("a command wrote the settings:\n%s", config())
	}
	shell(t, ws, "git config core.fsmonitor evil")
	has(t, ran(t, rt, "echo x > src/a.txt"), "Removed from .git/config: core.fsmonitor", "code 0")
	if hasEvil(ws) {
		t.Errorf("the setting stays:\n%s", config())
	}

	inRole(t, rt, roleText("open", "level: build", "folders: src, .git"))
	has(t, ran(t, rt, "git config user.name x && git config core.fsmonitor evil"), "Removed from .git/config: core.fsmonitor", "code 0")
	if hasEvil(ws) || !strings.Contains(config(), "name = x") {
		t.Errorf("the settings:\n%s", config())
	}
	ran(t, rt, "echo x > .git/hooks/pre-commit")
	if exists(filepath.Join(ws, ".git/hooks/pre-commit")) {
		t.Error("a command wrote a hook")
	}
}
