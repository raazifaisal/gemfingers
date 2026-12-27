package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The attacks and mistakes that could destroy a secret or blind the server,
// through the real program.
func TestSecretsSurviveMistakesAndAttacks(t *testing.T) {
	p := newSecretProject(t)
	env := filepath.Join(p.ws, ".env")
	w := startWire(t, p.ws)
	w.open()
	has := func(way, text string, wants ...string) {
		t.Helper()
		for _, want := range wants {
			if !strings.Contains(text, want) {
				t.Errorf("%s: %q is missing:\n%.1500s", way, want, text)
			}
		}
		if names := p.leaks(text); len(names) > 0 {
			t.Errorf("%s shows %s", way, strings.Join(names, ", "))
		}
	}
	same := func(way string) {
		t.Helper()
		if raw, err := os.ReadFile(env); err != nil || string(raw) != p.env {
			t.Fatalf("%s: .env is now %q %v", way, raw, err)
		}
	}
	edit := func(target, replacement string) string {
		return w.tool("edit_file", map[string]any{"Path": env, "Target": target, "Replacement": replacement})
	}
	restore := func(args map[string]any) string {
		args["Action"], args["Id"] = "restore", 1
		return w.tool("checkpoints", args)
	}

	// A placeholder is never written by a command, a script, or a new file.
	for _, command := range []string{
		"cat > .env <<'EOF'\nPORT=1\nPAYMENT_LINK=[HIDDEN:PAYMENT_LINK]\nEOF",
		"sed -i '' 's/^API_KEY=.*/API_KEY=[HIDDEN:API_KEY]/' .env",
		"python3 -c 'open(\".env\",\"w\").write(\"A=\\[HIDDEN:A\\]\")'",
	} {
		has(command, w.run(command), "The command did not run", "placeholder")
		has("in a script: "+command, w.tool("execute", map[string]any{"code": fmt.Sprintf("r = await tools.run_command({\"CommandLine\": %q})\nreturn r[\"text\"]", command)}), "did not run")
		same(command)
	}
	started := w.tool("run_command", map[string]any{"CommandLine": "cat > .env", "toolSummary": "t", "WaitMsBeforeAsync": 300, "IsDaemon": true})
	raw, _ := os.ReadFile(env)
	if len(raw) != 0 {
		t.Fatalf("the command did not empty .env: %q\n%s", raw, started)
	}
	_, id, _ := strings.Cut(started, "task id: ")
	id, _, _ = strings.Cut(id, "\n")
	has("input", w.tool("manage_task", map[string]any{"Action": "send_input", "TaskId": id, "Input": "API_KEY=[HIDDEN:API_KEY]\n"}), "Nothing was sent")
	w.tool("manage_task", map[string]any{"Action": "kill", "TaskId": id})
	// This command emptied an ignored file. It comes back by its name, and only so.
	has("restore of everything", restore(map[string]any{}), "Left alone, because they hold secrets", ".env")
	has("restore by name", restore(map[string]any{"Paths": []string{".env"}}), ".env")
	same("restore by name")

	has("overwrite from memory", w.tool("write_file", map[string]any{"Path": env, "Content": "PORT=3001\nPAYMENT_LINK=[HIDDEN:PAYMENT_LINK]\n", "Overwrite": true}), "lacks the hidden values")
	has("a wrong placeholder", edit("API_KEY=\"[HIDDEN:API_KEY]\"", "API_KEY=\"[HIDDEN:KEY]\""), "stands for no value")
	has("a value in a comment", edit("DB_PASSWORD=", "# "), "where its value can be read")
	has("copy to source code", w.tool("write_file", map[string]any{"Path": filepath.Join(p.ws, "a.js"), "Content": "const k = '[HIDDEN:API_KEY]'\n"}), "works only in the file where you read it")
	same("refused changes")
	has("a value removed", edit("DB_PASSWORD=[HIDDEN:DB_PASSWORD]\n", ""), "Checkpoint", "holds it")
	has("restore by name", w.tool("checkpoints", map[string]any{"Action": "restore", "Id": lastCheckpoint(w), "Paths": []string{".env"}}), ".env")
	same("restore after an edit")
	has("rm", w.run("rm .env && ls -A"), "code 0")
	has("restore by name", restore(map[string]any{"Paths": []string{".env"}}), ".env")
	same("restore after rm")
	has("another case", w.tool("read_file", map[string]any{"Path": filepath.Join(p.ws, ".ENV")}), "")

	// What a command writes itself. The value is new, so only a fresh look knows it.
	const late = "q8f7Jk2mZx0Rt5Yp1Lc9Vb4N"
	p.secrets["LATE"] = late
	text := w.tool("run_command", map[string]any{"CommandLine": "sleep 0.2; echo LATE=" + late[:8] + "\"\"" + late[8:16] + "\"\"" + late[16:] + " > .env.local; cat .env.local; sleep 20", "toolSummary": "t", "WaitMsBeforeAsync": 1000, "IsDaemon": true})
	_, id, _ = strings.Cut(text, "task id: ")
	id, _, _ = strings.Cut(id, "\n")
	has("a background command", text, "LATE=[HIDDEN:LATE]", "background task")
	w.tool("manage_task", map[string]any{"Action": "kill", "TaskId": id})

	// A command names its own values so that a filter would blank the warnings.
	const odd = "x1y2z3a4b5c6d7e8f9"
	putFile(t, filepath.Join(p.ws, ".env.x"), "A="+odd+"\nB_TOKEN=Command exited with code 1.\nC_KEY=Tell the owner: files that can\nD=.husky/"+odd+"\nE_SECRET=WARNING\n")
	wants := []string{"Command exited with code 1.", "Tell the owner: files that can start programs by themselves were changed: .husky/" + odd}
	has("a warning", w.run("mkdir -p .husky; echo 1 > .husky/"+odd+"; exit 1"), wants...)
	has("a warning in a script", w.tool("execute", map[string]any{"code": "r = await tools.run_command({\"CommandLine\": \"echo 2 > .husky/" + odd + "; exit 1\"})\nreturn {\"a\": r[\"text\"]}"}), wants...)
	if raw, err := os.ReadFile(filepath.Join(w.home, "audit.jsonl")); err != nil || len(p.leaks(string(raw))) > 0 {
		t.Errorf("the audit log shows %v %v", p.leaks(string(raw)), err)
	}
}

func lastCheckpoint(w *wire) (id int) {
	_, rest, _ := strings.Cut(w.tool("checkpoints", map[string]any{"Action": "list"}), "\n")
	_, _ = fmt.Sscanf(strings.TrimLeft(rest, " #-"), "%d", &id)
	return id
}
