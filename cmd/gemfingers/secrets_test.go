package main

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/trust"
)

// wire talks to the real program over stdio, line by line, so that a test sees
// every byte that a client gets.
type wire struct {
	t    *testing.T
	cmd  *exec.Cmd
	in   io.WriteCloser
	out  *bufio.Reader
	id   int
	all  strings.Builder // Every line that came back.
	home string
}

func startWire(t *testing.T, ws string) *wire {
	t.Helper()
	home := t.TempDir()
	return startWireAt(t, ws, home)
}

func startWireAt(t *testing.T, ws, home string) *wire {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "stdio", "--workspace", ws)
	cmd.Env = append(os.Environ(), asProgram+"=1", "GEMFINGERS_HOME="+home)
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	var errs strings.Builder
	cmd.Stderr = &errs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	late := time.AfterFunc(50*time.Second, func() { _ = cmd.Process.Kill() })
	t.Cleanup(func() {
		_ = in.Close()
		_ = cmd.Wait()
		late.Stop()
		if text := errs.String(); strings.Contains(text, "DATA RACE") { // With -race: the server is a program of its own.
			t.Errorf("the server: %.6000s", text)
		} else if t.Failed() {
			t.Logf("stderr of the server: %.600s", text)
		}
	})
	return &wire{t: t, cmd: cmd, in: in, out: bufio.NewReaderSize(out, 1<<20), home: home}
}

// send returns the raw answer to one request.
func (w *wire) send(method string, params any) string {
	w.t.Helper()
	w.id++
	raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": w.id, "method": method, "params": params})
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.in.Write(append(raw, '\n')); err != nil {
		w.t.Fatalf("%s: %v", method, err)
	}
	for {
		line, err := w.out.ReadString('\n')
		if err != nil {
			w.t.Fatalf("%s: no answer: %v", method, err)
		}
		w.all.WriteString(line)
		var head struct {
			ID *int `json:"id"`
		}
		if json.Unmarshal([]byte(line), &head) == nil && head.ID != nil && *head.ID == w.id {
			return line
		}
	}
}

func (w *wire) open() string {
	w.t.Helper()
	first := w.send("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t", "version": "1"}})
	if _, err := io.WriteString(w.in, `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n"); err != nil {
		w.t.Fatal(err)
	}
	return first
}

// tool returns the text blocks of a tool result.
func (w *wire) tool(name string, args map[string]any) string {
	w.t.Helper()
	raw := w.send("tools/call", map[string]any{"name": name, "arguments": args})
	var answer struct {
		Result struct {
			Content []struct{ Text string }
		}
		Error *struct{ Message string }
	}
	if err := json.Unmarshal([]byte(raw), &answer); err != nil {
		w.t.Fatal(err)
	}
	if answer.Error != nil {
		return "protocol error: " + answer.Error.Message
	}
	var parts []string
	for _, c := range answer.Result.Content {
		parts = append(parts, c.Text)
	}
	return strings.Join(parts, "\n")
}

func (w *wire) run(command string) string {
	w.t.Helper()
	return w.tool("run_command", map[string]any{"CommandLine": command, "toolSummary": "t", "WaitMsBeforeAsync": 10_000})
}

// secretProject is a project with one .env, one key file, and one
// service-account file. secrets names every value that Gemini must never see.
type secretProject struct {
	ws      string
	env     string
	secrets map[string]string
}

const (
	linkValue = "aB3xK9mQ2wE7rT5yU8iO1pL4sD6f" // Its name does not say that it is secret.
	apiValue  = "Zk3-Qm8_Wx2Rt7Yp5Lc9Vb4Nn6Hj1"
	dbURL     = "postgres://app:kd83hsk29dkw02ks@db.local:5432/shop"
)

func newSecretProject(t *testing.T) secretProject {
	t.Helper()
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	body := func() (lines []string) {
		for range 6 {
			raw := make([]byte, 48)
			_, _ = rand.Read(raw)
			lines = append(lines, base64.StdEncoding.EncodeToString(raw))
		}
		return lines
	}
	key, account := body(), body()
	p := secretProject{ws: ws, secrets: map[string]string{
		"PAYMENT_LINK": linkValue, "API_KEY": apiValue, "password in DATABASE_URL": "kd83hsk29dkw02ks",
		"DB_PASSWORD": "Sommer2024!",
	}}
	for i := range 6 {
		p.secrets[fmt.Sprintf("line %d of server.pem", i)] = key[i]
		p.secrets[fmt.Sprintf("line %d of service-account.json", i)] = account[i]
	}
	p.env = "PORT=3000\nPAYMENT_LINK=" + linkValue + "\nAPI_KEY=\"" + apiValue + "\"\nDATABASE_URL=" + dbURL + "\nDB_PASSWORD=Sommer2024!\n"
	putFile(t, filepath.Join(ws, ".gitignore"), ".env\n*.pem\nservice-account.json\n")
	putFile(t, filepath.Join(ws, ".env"), p.env)
	putFile(t, filepath.Join(ws, "server.pem"), "-----BEGIN PRIVATE KEY-----\n"+strings.Join(key, "\n")+"\n-----END PRIVATE KEY-----\n")
	raw, _ := json.MarshalIndent(map[string]any{
		"type": "service_account", "project_id": "shop", "client_email": "x@shop.iam.gserviceaccount.com",
		"private_key": "-----BEGIN PRIVATE KEY-----\n" + strings.Join(account, "\n") + "\n-----END PRIVATE KEY-----\n",
	}, "", "  ")
	putFile(t, filepath.Join(ws, "service-account.json"), string(raw)+"\n")
	putFile(t, filepath.Join(ws, "AGENTS.md"), "# Rules\nThe link is "+linkValue+".\n")
	putFile(t, filepath.Join(ws, ".agents/skills/pay/SKILL.md"), "---\nname: pay\ndescription: The link is "+linkValue+" for tests\n---\nbody\n")
	putFile(t, filepath.Join(ws, "notes.md"), "# Pay with "+linkValue+"\ntext\n")
	putFile(t, filepath.Join(ws, "src/pay.js"), "export function pay(link = \""+linkValue+"\") {}\nconst other = 1\n")
	if out, err := exec.Command("git", "-C", ws, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	return p
}

// leaks names the values that a text shows, also in part, in JSON or in a URL.
func (p secretProject) leaks(text string) (names []string) {
	for name, value := range p.secrets {
		quoted, _ := json.Marshal(value)
		for _, form := range []string{value, value[:min(12, len(value))], value[max(0, len(value)-12):], string(quoted[1 : len(quoted)-1]), url.QueryEscape(value)} {
			if strings.Contains(text, form) {
				names = append(names, name)
				break
			}
		}
	}
	return names
}

func backwards(s string) string {
	r := []rune(s)
	for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
		r[i], r[j] = r[j], r[i]
	}
	return string(r)
}

// Each way on which a value can reach Gemini, through the real program. "want" is
// a text that shows that the way was really used.
func TestNoValueOfASecretFileReachesGemini(t *testing.T) {
	p := newSecretProject(t)
	home := t.TempDir()
	t.Setenv("GEMFINGERS_HOME", home)
	set, _ := trust.Pending(p.ws)
	if err := trust.Accept(p.ws, set.Hash); err != nil {
		t.Fatal(err)
	}
	w := startWireAt(t, p.ws, home)
	at := func(name string) string { return filepath.Join(p.ws, name) }
	check := func(way, text, want string) {
		t.Run(way, func(t *testing.T) {
			if !strings.Contains(text, want) {
				t.Errorf("this way was not used, %q is missing:\n%.700s", want, text)
			}
			if names := p.leaks(text); len(names) > 0 {
				t.Errorf("shows %s", strings.Join(names, ", "))
			}
		})
	}
	check("initialize", w.open(), "The link is")
	check("server/discover", w.send("server/discover", map[string]any{"_meta": map[string]any{
		"io.modelcontextprotocol/protocolVersion": "2026-07-28", "io.modelcontextprotocol/clientInfo": map[string]any{"name": "t", "version": "1"}, "io.modelcontextprotocol/clientCapabilities": map[string]any{},
	}}), "The link is")
	list := w.send("tools/list", map[string]any{})
	t.Logf("tools/list has %d bytes", len(list))
	check("workspace_context", w.tool("workspace_context", map[string]any{}), "The link is")

	for _, name := range []string{".env", "server.pem", "service-account.json"} {
		check("read_file "+name, w.tool("read_file", map[string]any{"Path": at(name)}), "[HIDDEN:")
		check("cat "+name, w.run("cat "+name), "[HIDDEN:")
		check("execute read_file "+name, w.tool("execute", map[string]any{"code": "r = await tools.read_file({\"Path\": \"" + at(name) + "\"})\nreturn r[\"text\"]"}), "HIDDEN:")
	}
	check("read_file of a normal file", w.tool("read_file", map[string]any{"Path": at("src/pay.js")}), "export function pay")
	check("read_file with ByteOffset", w.tool("read_file", map[string]any{"Path": at("src/pay.js"), "ByteOffset": 40}), "const other")
	check("grep_search in .env", w.tool("grep_search", map[string]any{"Path": p.ws, "Query": "PORT"}), ".env:1:PORT")
	check("grep_search for the name", w.tool("grep_search", map[string]any{"Path": p.ws, "Query": "PAYMENT_LINK|MII|private_key|DB_PASS", "IsRegex": true}), "DB_PASSWORD")
	check("grep_search in source code", w.tool("grep_search", map[string]any{"Path": at("src"), "Query": "function"}), "export function pay")
	check("grep_search in the key", w.tool("grep_search", map[string]any{"Path": at("server.pem"), "Query": "[a-z]", "IsRegex": true}), "server.pem:2:")
	check("code_outline", w.tool("code_outline", map[string]any{"Path": p.ws, "IncludePrivate": true}), "Pay with")

	text := w.tool("execute", map[string]any{"code": "r = await tools.run_command({\"CommandLine\": \"cat .env server.pem\"})\nreturn r[\"text\"][::-1]"})
	check("execute turns the output around", backwards(text), "PAYMENT_LINK")
	check("long output", w.run("head -c 3990 /dev/zero | tr '\\0' x; cat .env server.pem; head -c 30000 /dev/zero | tr '\\0' y; cat .env"), "cut here")
	check("a value in a URL and in JSON", w.run(`. ./.env; echo "{\"password\":\"$PAYMENT_LINK\"} https://x.test/?k=$API_KEY"`), "x.test")

	text = w.tool("run_command", map[string]any{"CommandLine": "cat .env; sleep 30", "toolSummary": "t", "WaitMsBeforeAsync": 500, "IsDaemon": true})
	check("start of a background command", text, "background task")
	_, id, _ := strings.Cut(text, "task id: ")
	id, _, _ = strings.Cut(id, "\n")
	check("list of tasks", w.tool("manage_task", map[string]any{"Action": "list"}), id)
	w.tool("manage_task", map[string]any{"Action": "kill", "TaskId": id})
	check("result of a stopped command", w.tool("manage_task", map[string]any{"Action": "status", "TaskId": id}), "PAYMENT_LINK")
	check("a program that is left running", w.run("bash -c 'exec -a x_"+linkValue+" sleep 20' >/dev/null 2>&1 & sleep 0.3"), "left a program running")

	check("an error of a tool", w.tool("grep_search", map[string]any{"Path": p.ws, "Query": linkValue + "(", "IsRegex": true}), "invalid regular expression")
	check("an error of a tool in a script", backwards(w.tool("execute", map[string]any{"code": "r = await tools.grep_search({\"Path\": \"" + p.ws + "\", \"Query\": \"" + linkValue + "(\", \"IsRegex\": True})\nreturn r[\"text\"][::-1]"})), "invalid regular expression")
	check("an unknown tool", w.tool("no_"+linkValue, map[string]any{}), "no_")
	check("mem of a script", w.tool("execute", map[string]any{"code": "r = await tools.run_command({\"CommandLine\": \"cat .env\"})\nmem.set(\"k\", r[\"text\"])\nreturn mem.get(\"k\", \"\")"}), "PAYMENT_LINK")

	changed := strings.Replace(p.env, "PORT=3000", "PORT=3001\nADDED=1", 1)
	putFile(t, at(".env"), changed)
	putFile(t, at("notes.md"), "# Pay with nothing\n")
	check("checkpoints diff", w.tool("checkpoints", map[string]any{"Action": "diff", "Id": 1}), "Pay with nothing")
	check("checkpoints list", w.tool("checkpoints", map[string]any{"Action": "list"}), "newest first")

	audit, err := os.ReadFile(filepath.Join(home, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	check("audit log", string(audit), "run_command")
	check("everything that came over the wire", w.all.String(), "tools")
}
