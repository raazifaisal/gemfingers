//go:build unix

package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gemfingers/internal/checkpoint"
	"gemfingers/internal/watchlist"
)

const (
	linkValue = "aB3xK9mQ2wE7rT5yU8iO1pL4sD6f"
	envText   = "# settings\nPORT=3977\nPAYMENT_LINK=" + linkValue + "\nDB_PASSWORD=hunter\n"
)

func content(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		return err.Error()
	}
	return string(raw)
}

// The whole way of a wrong change to an ignored .env, and back.
func TestAWrongChangeOfASecretFileCanBeUndone(t *testing.T) {
	rt, ws := protected(t)
	env := filepath.Join(ws, ".env")
	write(t, filepath.Join(ws, ".gitignore"), ".env*\n")
	write(t, env, envText)
	text, err := EditFile(rt, "s1", EditFileIn{Path: env, Target: "PAYMENT_LINK=[HIDDEN:PAYMENT_LINK]", Replacement: "PAYMENT_LINK=x"})
	if err != nil || !strings.Contains(text, "The old value of [HIDDEN:PAYMENT_LINK] is no longer in .env. Checkpoint 1 holds it.") {
		t.Fatalf("%q %v", text, err)
	}
	if got := content(t, env); got != strings.Replace(envText, linkValue, "x", 1) {
		t.Fatalf("%q", got)
	}
	// The old value is in no file now. It is still hidden.
	if text, _ := Run(rt, "s1", RunIn{CommandLine: "echo " + linkValue, WaitMsBeforeAsync: 5000, Confirm: true}); strings.Contains(text, linkValue) {
		t.Errorf("the old value is shown: %s", text)
	}
	text = use(t, rt, CheckpointsIn{Action: "restore", ID: 1, Paths: []string{".env"}})
	if got := content(t, env); got != envText {
		t.Errorf("%q\n%s", got, text)
	}
	// Without checkpoints nothing brings a value back, so it stays.
	checkpoint.Open(rt.Root()).SetOff(true)
	defer checkpoint.Open(rt.Root()).SetOff(false)
	if text, err := EditFile(rt, "s1", EditFileIn{Path: env, Target: "PORT=[HIDDEN:PORT]", Replacement: "PORT=1"}); err == nil || content(t, env) != envText {
		t.Errorf("%q %v %q", text, err, content(t, env))
	}
}

// A value that a command moves or copies stays hidden, whatever the new name is.
func TestAMovedSecretStaysHidden(t *testing.T) {
	rt, ws := protected(t)
	write(t, filepath.Join(ws, ".env"), envText)
	write(t, filepath.Join(ws, "sub/plain.txt"), "SIMPLE=seven\n")
	for _, command := range []string{
		"cp .env .env.example", "cp .env copy.txt", "ln .env hard.txt", "ln -s .env soft.txt", "ln -s sub/plain.txt .env.link",
		"mv .env moved.txt", "printf 'NEW=q8f7Jk2mZx0Rt5Yp1Lc9Vb4N\\n' > .env.local; mv .env.local late.txt; cat late.txt",
		"sed 's/^/> /' moved.txt", "printf 'A=1\\n' > .env; cat moved.txt",
	} {
		text, err := Run(rt, "s1", RunIn{CommandLine: command, WaitMsBeforeAsync: 5000, Confirm: true})
		if err != nil || strings.Contains(text, linkValue[:6]) {
			t.Errorf("%s: %q %v", command, text, err)
		}
	}
	for _, name := range []string{".env.example", "copy.txt", "hard.txt", "moved.txt"} {
		got, err := ReadFile(rt, "s1", ReadFileIn{Path: filepath.Join(ws, name)})
		if err != nil || !strings.Contains(got.Text, "PAYMENT_LINK=[HIDDEN:PAYMENT_LINK]") || strings.Contains(got.Text, "hunter") {
			t.Errorf("%s: %q %v", name, got.Text, err)
		}
	}
	if got, err := ReadFile(rt, "s1", ReadFileIn{Path: filepath.Join(ws, "soft.txt")}); err != nil || !strings.Contains(got.Text, "A=[HIDDEN:A]") {
		t.Errorf("the link to .env: %q %v", got.Text, err)
	}
	if got, err := ReadFile(rt, "s1", ReadFileIn{Path: filepath.Join(ws, "sub/plain.txt")}); err != nil || strings.Contains(got.Text, "seven") {
		t.Errorf("the target of .env.link: %q %v", got.Text, err)
	}
	if text, err := Grep(rt, GrepIn{Path: ws, Query: "PAYMENT"}); err != nil || strings.Contains(text, linkValue[:6]) || strings.Count(text, "[HIDDEN:PAYMENT_LINK]") < 4 {
		t.Errorf("search: %q %v", text, err)
	}
}

// A command chooses the values of its own .env.x. With them it must not blank a
// warning about its work, the result of a command, or an answer of the server.
func TestACommandCannotBlankTheServer(t *testing.T) {
	rt, ws := protected(t)
	shell(t, ws, "git init -q . && mkdir .husky")
	const odd = "x1y2z3a4b5c6d7e8f9"
	lines := []string{
		"A=Command exited with code 1.", "B_TOKEN=Command exited with code", "C_SECRET=WARNING, tell the owner", "D=Tell the owner: files that can start programs",
		"E_KEY=checkpoint", "F_PASSWORD=.husky/" + odd, "G=" + odd, "Command exited with code 1.=x", "H_TOKEN=Restored 1 file(s)", "I_SECRET=core.hooksPath",
		"J_KEY=No output from the command.", "K_PASSWORD=[HIDDEN:K]", "TELL=owner", "TaskId=5", "code=1", "CODE=1",
	}
	write(t, filepath.Join(ws, ".env.x"), strings.Join(lines, "\n")+"\n")
	text, err := Dispatch(rt, "s1", "run_command", map[string]any{"CommandLine": "echo x > .husky/" + odd + "; git config core.hooksPath x; exit 1", "Confirm": true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Command exited with code 1.", "No output from the command.", "Tell the owner: files that can start programs by themselves were changed: .husky/" + odd, "core.hookspath"} {
		if !strings.Contains(strings.ToLower(text), strings.ToLower(want)) {
			t.Errorf("%q is missing:\n%s", want, text)
		}
	}
	if strings.Contains(text, "[HIDDEN") {
		t.Errorf("a text of the server is hidden:\n%s", text)
	}
	list := watchlist.Warnings(ws)
	if len(list) == 0 {
		t.Error("the owner got no warning")
	}
	for _, warning := range list {
		if strings.Contains(warning.Text, "[HIDDEN") {
			t.Errorf("a warning for the owner is hidden: %s", warning.Text)
		}
	}
	// The same through the log: the command stays readable except for its own odd word.
	last := rt.Activity()[len(rt.Activity())-1]
	if !strings.Contains(last.Args, "git config core.hooksPath x; exit 1") || !strings.Contains(last.Output, "Command exited with code 1.") {
		t.Errorf("the log has %q and %q", last.Args, last.Output)
	}
}

// A false key in the output of a command hides itself and nothing after it.
func TestOutputTeachesTheServerNothing(t *testing.T) {
	rt, _ := protected(t)
	const body = "Qx7Lm2Vb9Tn4Rk6Wz1Hc8Yd3"
	text, err := Run(rt, "s1", RunIn{CommandLine: "echo '-----BEGIN PRIVATE KEY-----'; for i in 1 2 3; do echo " + body + "; done; echo '-----END PRIVATE KEY-----'", WaitMsBeforeAsync: 5000, Confirm: true})
	if err != nil || strings.Contains(text, body) {
		t.Errorf("%q %v", text, err)
	}
	if text, err = Run(rt, "s1", RunIn{CommandLine: "echo " + body, WaitMsBeforeAsync: 5000, Confirm: true}); err != nil || !strings.Contains(text, body) {
		t.Errorf("later text is hidden: %q %v", text, err)
	}
}

func TestVariablesFromTheOwnerAreHidden(t *testing.T) {
	t.Setenv("LAB_TOKEN", "seven")
	t.Setenv("LAB_LINK", linkValue)
	rt, _ := protected(t)
	policy := rt.Policy()
	policy.PassEnv = []string{"LAB_TOKEN", "LAB_LINK"}
	rt.SetPolicy(policy)
	text, err := Run(rt, "s1", RunIn{CommandLine: "env | grep LAB_; echo $LAB_LINK", WaitMsBeforeAsync: 5000, Confirm: true})
	if err != nil || !strings.Contains(text, "LAB_TOKEN=[HIDDEN:LAB_TOKEN]") || strings.Count(text, "[HIDDEN:LAB_LINK]") != 2 || strings.Contains(text, linkValue) {
		t.Errorf("%q %v", text, err)
	}
}
