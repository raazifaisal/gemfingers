package phone

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/runtime"
	"gemfingers/internal/tools"
)

// The tests in this file have the tools of Gemini on one side and the phone of the
// owner on the other.

const console = "http://127.0.0.1:22510/web"

func together(t *testing.T) *lab {
	t.Helper()
	l := withPhone(t)
	if l.rt.SetSandbox(true); !l.rt.SandboxActive() {
		t.Skip("no sandbox")
	}
	t.Cleanup(func() { l.rt.KillAll() })
	l.rt.SetAddresses(console, "")
	l.rt.SetWebApproval(true, console)
	tools.Protect(l.rt)
	return l
}

// gemini calls one tool. A refusal is a normal answer here.
func (l *lab) gemini(tool string, args map[string]any) (text string, refused bool) {
	l.t.Helper()
	text, err := tools.Dispatch(l.rt, "s1", tool, args)
	if err != nil {
		return err.Error(), true
	}
	return text, false
}

func (l *lab) runs(command string) (string, bool) {
	l.t.Helper()
	return l.gemini("run_command", map[string]any{"CommandLine": command, "WaitMsBeforeAsync": 10000})
}

func (l *lab) file(name, text string) string {
	l.t.Helper()
	path := filepath.Join(l.rt.Root(), name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		l.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		l.t.Fatal(err)
	}
	return path
}

// only is the one request on the page.
func (l *lab) only(kind string) thing {
	l.t.Helper()
	list := l.state().Requests
	if len(list) != 1 || list[0].Kind != kind || !list[0].Check {
		l.t.Fatalf("want one request of the kind %q that needs the passkey: %+v", kind, list)
	}
	return list[0]
}

// yes approves with the passkey.
func (l *lab) yes(item thing) (int, string) {
	l.t.Helper()
	return l.post("/decide", signed(l.phone, item, l.challengeFor(item)))
}

const askThere = "on the approval page (saved on the owner's phone) or at " + console

func TestTheOwnerDecidesAboutRolesOnThePhone(t *testing.T) {
	l := together(t)
	l.file("src/a.txt", "one\n")
	keep := l.file("src/keep.txt", "keep\n")
	role := func(args map[string]any, refused bool, want string) {
		t.Helper()
		if text, no := l.gemini("role", args); no != refused || !strings.Contains(text, want) {
			t.Fatalf("%v: refused %v, %s", args, no, text)
		}
	}
	draft := func(text string) { t.Helper(); role(map[string]any{"Action": "draft", "Text": text}, false, askThere) }
	const first = "name: writer\nuse when: always\nlevel: build\nfolders: src\n"
	const text = first + "do not change: src/keep.txt\n"
	draft(first)
	old := l.only("Role")
	if old.Text != first || !strings.Contains(old.Reason, "The server will enforce: level: build") {
		t.Fatalf("%+v", old)
	}
	if status, _ := l.post("/decide", about(old, "approve")); status != http.StatusForbidden || len(l.rt.Roles()) != 0 {
		t.Fatalf("accepted without the passkey: %d", status)
	}
	// Gemini sends another text between the tap and Face ID.
	answer := signed(l.phone, old, l.challengeFor(old))
	draft(text)
	if status, _ := l.post("/decide", answer); status != http.StatusConflict || len(l.rt.Roles()) != 0 {
		t.Fatalf("the answer for the old text: %d, roles %v", status, l.rt.Roles())
	}
	// The real reason, and not "expired".
	if err := os.Remove(keep); err != nil {
		t.Fatal(err)
	}
	if status, answer := l.yes(l.only("Role")); status != http.StatusConflict || !strings.Contains(answer, "does not exist") || len(l.rt.Roles()) != 0 {
		t.Fatalf("a kept file that is gone: %d %s", status, answer)
	}
	l.file("src/keep.txt", "keep\n")
	if status, answer := l.yes(l.only("Role")); status != http.StatusOK {
		t.Fatalf("%d %s", status, answer)
	}
	if r, err := l.rt.Role("writer"); err != nil || r.Text != text {
		t.Fatalf("%+v %v", r, err)
	}

	use, leave := map[string]any{"Action": "use", "Name": "writer"}, map[string]any{"Action": "leave"}
	role(use, false, "is active now")
	if text, refused := l.gemini("write_file", map[string]any{"Path": filepath.Join(l.rt.Root(), "b.txt"), "Content": "x"}); !refused || !strings.Contains(text, `the role "writer" changes files only in src`) {
		t.Fatalf("%s", text)
	}
	role(leave, true, askThere)
	item := l.only("Role")
	if !strings.Contains(item.Text, `Leave the role "writer"`) || !strings.Contains(item.Text, text) {
		t.Fatalf("the owner does not see what ends: %s", item.Text)
	}
	if status, _ := l.post("/decide", about(item, "deny")); status != http.StatusOK {
		t.Fatal("not denied")
	}
	role(leave, true, askThere)
	if status, answer := l.yes(l.only("Role")); status != http.StatusOK {
		t.Fatalf("%d %s", status, answer)
	}
	role(leave, false, "No role is active now")
	role(use, false, "is active now")
	role(leave, true, askThere) // One click is good for one change.

	// Down to look without the passkey. It ends what the role could still change.
	if text, refused := l.gemini("run_command", map[string]any{"CommandLine": "sleep 30", "WaitMsBeforeAsync": 500, "IsDaemon": true}); refused {
		t.Fatal(text)
	}
	if s := l.state(); s.Stops != "Look stops 1 running command(s)." {
		t.Fatalf("%q", s.Stops)
	}
	if status, answer := l.post("/decide", about(l.state().Levels[0], "approve")); status != http.StatusOK || len(l.rt.RunningTasks()) != 0 {
		t.Fatalf("%d %s, running %v", status, answer, l.rt.RunningTasks())
	}
	if text, refused := l.gemini("write_file", map[string]any{"Path": filepath.Join(l.rt.Root(), "src/a.txt"), "Content": "x", "Overwrite": true}); !refused || !strings.Contains(text, `press "Build" on the approval page (saved on the owner's phone), or at the top of `+console) {
		t.Fatalf("%s", text)
	}
	if status, _ := l.yes(l.only("Role")); status != http.StatusOK {
		t.Fatal("not approved")
	}
	role(leave, true, "a role can be read and drafted, but not changed") // Not even with his click.
}

func TestAnApprovalOnThePhoneIsForOneRunOfOneCommand(t *testing.T) {
	l := together(t)
	l.file("build/x", "x")
	l.file(".gitignore", "build/\n")
	text, refused := l.runs("rm -rf build")
	if !refused || !strings.Contains(text, askThere) {
		t.Fatalf("%s", text)
	}
	if status, answer := l.yes(l.only("Command")); status != http.StatusOK {
		t.Fatalf("%d %s", status, answer)
	}
	if text, refused := l.runs("rm -rf build; echo more"); !refused {
		t.Fatalf("another command ran with this approval: %s", text)
	}
	if text, refused := l.runs("rm -rf build"); refused || !strings.Contains(text, "code 0") {
		t.Fatalf("%s", text)
	}
	l.file("build/x", "x")
	if text, refused := l.runs("rm -rf build"); !refused {
		t.Fatalf("ran twice with one approval: %s", text)
	}
}

// While the call of Gemini waits, the owner has nothing more to do in the chat.
func TestThePhoneSaysWhenItRunsNow(t *testing.T) {
	const command = "git push; echo it ran"
	l := together(t)
	l.rt.HoldMs = 10_000
	l.rt.Session("s1")
	call := func() (string, error) {
		return l.rt.Once(t.Context(), "s1", runtime.Call{Tool: "run_command", Text: command}, func(ctx context.Context) (string, error) {
			return tools.RunContext(ctx, l.rt, "s1", tools.RunIn{CommandLine: command, WaitMsBeforeAsync: 5000})
		})
	}
	done := make(chan string)
	start := func() {
		text, err := call()
		if err != nil {
			text = err.Error()
		}
		done <- text
	}
	go start()
	time.Sleep(300 * time.Millisecond)
	if status, answer := l.yes(l.only("Command")); status != http.StatusOK || !strings.Contains(answer, "Approved. It runs now.") {
		t.Fatalf("%d %s", status, answer)
	}
	if text := <-done; !strings.Contains(text, "it ran") {
		t.Fatal(text)
	}
	if text, refused := l.runs("git push again"); !refused {
		t.Fatal(text)
	}
	if status, answer := l.yes(l.only("Command")); status != http.StatusOK || !strings.Contains(answer, "Approved. Go back to Gemini and write: go on.") {
		t.Fatalf("nobody waits: %d %s", status, answer)
	}

	// "gemfingers phone remove" is another program. Without a phone, nobody can answer.
	l.rt.Changed(t.Context(), "s1")
	go start()
	time.Sleep(300 * time.Millisecond)
	l.only("Command")
	if _, err := Remove("phone"); err != nil {
		t.Fatal(err)
	}
	removed := time.Now()
	if text := <-done; !strings.Contains(text, "press Approve once for request ") || time.Since(removed) > 2*time.Second {
		t.Fatalf("after %s: %s", time.Since(removed), text)
	}
}

// Gemini gets no value of a secret file, and what it writes into its note or a
// role loses the value before it is saved. But the request for a command stays as
// it is: a command can write a .env itself, and so choose what the filter hides.
func TestSecretsAndThePhone(t *testing.T) {
	l := together(t)
	const value = "x9K2buildQp4Lm8Vt3Zr7"
	if text, refused := l.runs("printf 'API_KEY=%s%s\\n' x9K2build Qp4Lm8Vt3Zr7 > .env; cat .env"); refused || !strings.Contains(text, "[HIDDEN:API_KEY]") || strings.Contains(text, value) {
		t.Fatalf("the filter does not know the value: %s", text)
	}
	if text, refused := l.gemini("manage_plan", map[string]any{"Action": "set", "Note": "Use " + value + " next."}); refused || strings.Contains(text, value) {
		t.Fatalf("%s", text)
	}
	if text, refused := l.gemini("role", map[string]any{"Action": "draft", "Text": "name: a\nuse when: always\nlevel: look\nrules:\n- Use " + value + ".\n"}); refused || strings.Contains(text, value) {
		t.Fatalf("%s", text)
	}
	draft := l.only("Role")
	if !strings.Contains(draft.Text, "- Use [HIDDEN:API_KEY].") {
		t.Fatalf("%s", draft.Text)
	}
	if status, answer := l.yes(draft); status != http.StatusOK {
		t.Fatalf("%d %s", status, answer)
	}
	const command = "git push origin " + value
	if text, refused := l.runs(command); !refused || strings.Contains(text, value) {
		t.Fatalf("%s", text)
	}
	if item := l.only("Command"); item.Text != command {
		t.Fatalf("the owner does not see the whole command: %s", item.Text)
	}
	for _, folder := range []string{"plan", "roles"} {
		found := 0
		_ = filepath.WalkDir(filepath.Join(config.Dir(), folder), func(path string, entry os.DirEntry, err error) error {
			if err == nil && !entry.IsDir() {
				data, _ := os.ReadFile(path)
				if found++; strings.Contains(string(data), value) || !strings.Contains(string(data), "[HIDDEN:API_KEY]") {
					t.Errorf("%s: %s", path, data)
				}
			}
			return nil
		})
		if found == 0 {
			t.Errorf("nothing is saved in %s", folder)
		}
	}
	if l.rt.Effective() != runtime.Build {
		t.Error("a role started by itself")
	}
}
