//go:build unix

package server

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/runtime"
)

// push needs the owner in every case, and the file "ran" gets one line for each run.
const push = "echo x >> ran; echo pushed; git push 2>/dev/null; true"

// waitLab has a client that logged in, and an owner who can approve from the phone.
type waitLab struct {
	*testing.T
	rt             *runtime.Runtime
	handler        *remoteHandler
	url, token     string
	one, two, root string // Two sessions of the client.
	id             string // The request of push.
}

type answer struct {
	text string
	bad  bool
	err  error
	took time.Duration
}

func newWaitLab(t *testing.T) *waitLab {
	t.Helper()
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	l := &waitLab{T: t, root: t.TempDir()}
	l.rt = runtime.New(12_000, l.root)
	t.Cleanup(func() { l.rt.KillAll() })
	handler := HandlerWith(l.rt, Options{Connect: "public", PublicBase: "https://space.example", OwnerToken: "owner-password-ok"})
	l.rt.SetPhonePage(true)
	l.handler = handler.(*remoteHandler)
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	l.token = ownerAccessToken(t, ts)
	l.url = ts.URL + "/mcp"
	l.one = connectMCP(t, t.Context(), l.url, l.token).ID()
	l.two = connectMCP(t, t.Context(), l.url, l.token).ID()
	return l
}

// send is one tools/call in a request of its own. The request ends with ctx.
func (l *waitLab) send(ctx context.Context, session, tool string, args map[string]any) <-chan answer {
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": time.Now().UnixNano(), "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
	out := make(chan answer, 1)
	go func() {
		start := time.Now()
		r, _ := http.NewRequestWithContext(ctx, http.MethodPost, l.url, strings.NewReader(string(body)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		r.Header.Set("Authorization", "Bearer "+l.token)
		r.Header.Set("Mcp-Session-Id", session)
		r.Header.Set(numberHeader, "1") // A client cannot choose it.
		response, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(r)
		if err != nil {
			out <- answer{err: err, took: time.Since(start)}
			return
		}
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		var in struct {
			Result struct {
				IsError bool
				Content []struct{ Text string }
			}
		}
		_ = json.Unmarshal(data, &in)
		var texts []string
		for _, part := range in.Result.Content {
			texts = append(texts, part.Text)
		}
		out <- answer{strings.Join(texts, "\n"), in.Result.IsError, err, time.Since(start)}
	}()
	return out
}

func (l *waitLab) command(ctx context.Context, session, summary string) <-chan answer {
	return l.send(ctx, session, "run_command", map[string]any{"CommandLine": push, "WaitMsBeforeAsync": 5000, "toolSummary": summary})
}

func (l *waitLab) get(from <-chan answer) answer {
	l.Helper()
	select {
	case a := <-from:
		return a
	case <-time.After(20 * time.Second):
		l.Fatal("no answer")
		return answer{}
	}
}

// asks sends the command, which waits for the owner.
func (l *waitLab) asks(ctx context.Context) <-chan answer {
	l.Helper()
	call := l.command(ctx, l.one, "first")
	within(l.T, "a request", func() bool {
		list := l.rt.PendingApprovals()
		if len(list) == 1 {
			l.id = list[0].ID
		}
		return len(list) == 1
	})
	time.Sleep(200 * time.Millisecond)
	select {
	case a := <-call:
		l.Fatalf("it does not wait: %+v", a)
	default:
	}
	return call
}

func (l *waitLab) ran(want int) {
	l.Helper()
	data, _ := os.ReadFile(filepath.Join(l.root, "ran"))
	if got := strings.Count(string(data), "x"); got != want {
		l.Fatalf("the command ran %d times, want %d", got, want)
	}
}

// The client closes its connection, as a tunnel does when the other side has gone.
func TestAWaitEndsWithTheConnectionOfTheClient(t *testing.T) {
	l := newWaitLab(t)
	ctx, leave := context.WithCancel(t.Context())
	call := l.asks(ctx)
	leave()
	l.get(call)
	time.Sleep(300 * time.Millisecond)
	if waits, err := l.rt.Decide(l.id, true); waits || err != nil {
		t.Fatalf("a call still waits: %v %v", waits, err)
	}
	time.Sleep(500 * time.Millisecond)
	l.ran(0)
}

// Two sessions of one client send the same command, with another summary. One
// approval runs it once, and both get the result.
func TestTwoSessionsAndOneApproval(t *testing.T) {
	l := newWaitLab(t)
	first, double := l.asks(t.Context()), l.command(t.Context(), l.two, "send it")
	// Longer than a request may take to arrive. This limit must not end the wait.
	time.Sleep(700 * time.Millisecond)
	if waits, err := l.rt.Decide(l.id, true); !waits || err != nil {
		t.Fatalf("no call waits: %v %v", waits, err)
	}
	a, b := l.get(first), l.get(double)
	if a.bad || b.bad || !strings.Contains(a.text, "pushed") || !strings.Contains(b.text, "pushed") || strings.Contains(a.text, "came twice") == strings.Contains(b.text, "came twice") {
		t.Fatalf("%+v\n%+v", a, b)
	}
	l.ran(1)

	// Reading is no reason for a second run.
	read := func() {
		l.get(l.send(t.Context(), l.one, "read_file", map[string]any{"Path": filepath.Join(l.root, "ran")}))
	}
	read()
	if late := l.get(l.command(t.Context(), l.two, "once more")); late.bad || !strings.Contains(late.text, "Not run again") {
		t.Fatalf("%+v", late)
	}
	l.ran(1)
	// A new file is, and so is another way to run the command.
	if a := l.get(l.send(t.Context(), l.two, "write_file", map[string]any{"Path": filepath.Join(l.root, "new.txt"), "Content": "x"})); a.bad {
		t.Fatalf("%+v", a)
	}
	first = l.asks(t.Context())
	if _, err := l.rt.Decide(l.id, true); err != nil {
		t.Fatal(err)
	}
	if a := l.get(first); a.bad || strings.Contains(a.text, "Not run again") {
		t.Fatalf("%+v", a)
	}
	l.ran(2)
	ctx, leave := context.WithCancel(t.Context())
	other := l.send(ctx, l.one, "run_command", map[string]any{"CommandLine": push, "WaitMsBeforeAsync": 5000, "toolSummary": "s", "NeedsInput": true})
	within(t, "another question", func() bool { return len(l.rt.PendingApprovals()) == 1 })
	leave()
	l.get(other)
	l.ran(2)
}

func TestARevokeEndsAWait(t *testing.T) {
	l := newWaitLab(t)
	call := l.asks(t.Context())
	if _, err := l.handler.command("revoke", nil); err != nil {
		t.Fatal(err)
	}
	if a := l.get(call); a.took > 2*time.Second {
		t.Fatalf("%+v", a)
	}
	time.Sleep(200 * time.Millisecond)
	if waits, _ := l.rt.Decide(l.id, true); waits {
		t.Fatal("a call still waits")
	}
	time.Sleep(300 * time.Millisecond)
	l.ran(0)
}

// "gemfingers stop" first gives the open requests time, and one that waits for the
// owner must not use it up. The limit for reading a request is shorter than the wait.
func TestAStopEndsAWaitAtOnce(t *testing.T) {
	l := newWaitLab(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	ended := make(chan error, 1)
	go func() {
		ended <- listen(ctx, l.rt, struct{ http.Handler }{l.handler}, "127.0.0.1", port, 500*time.Millisecond)
	}()
	l.url = strings.Replace(l.url, l.url[strings.LastIndex(l.url, ":"):], ":"+(&net.TCPAddr{Port: port}).String()[1:]+"/mcp", 1)
	within(t, "the server", func() bool {
		a := l.get(l.send(t.Context(), l.one, "list_dir", map[string]any{"Path": l.root}))
		return a.err == nil
	})
	call := l.asks(t.Context())
	time.Sleep(time.Second)
	select {
	case a := <-call:
		t.Fatalf("the wait ended by itself: %+v", a)
	default:
	}
	start := time.Now()
	stop()
	if a := l.get(call); !strings.Contains(a.text, "The server is stopping") {
		t.Errorf("%+v", a)
	}
	if err := <-ended; err != nil || time.Since(start) > 1500*time.Millisecond {
		t.Errorf("%v after %s", err, time.Since(start))
	}
	l.ran(0)
}

// A file that starts programs waits in the same way, and nothing else has to wait
// for it: neither a change of the same file, nor a step down of the level.
func TestAFileChangeWaitsForTheOwner(t *testing.T) {
	l := newWaitLab(t)
	path := filepath.Join(l.root, ".envrc")
	write := func(session, content string) <-chan answer {
		return l.send(t.Context(), session, "write_file", map[string]any{"Path": path, "Content": content, "Overwrite": true})
	}
	request := func(text string) string {
		t.Helper()
		for _, item := range l.rt.PendingApprovals() {
			if strings.HasSuffix(item.Text, text) {
				return item.ID
			}
		}
		t.Fatal("no request")
		return ""
	}
	first, double, other := write(l.one, "one"), write(l.two, "one"), write(l.two, "two")
	time.Sleep(300 * time.Millisecond)
	if waits, err := l.rt.Decide(request("one"), true); !waits || err != nil {
		t.Fatalf("%v %v", waits, err)
	}
	a, b := l.get(first), l.get(double)
	if data, _ := os.ReadFile(path); a.bad || b.bad || string(data) != "one" {
		t.Fatalf("%q\n%+v\n%+v", data, a, b)
	}
	if late := l.get(write(l.one, "one")); late.bad || !strings.Contains(late.text, "Not run again") {
		t.Fatalf("%+v", late)
	}
	start := time.Now()
	if err := l.rt.SetLevel(runtime.Look, 0); err != nil || time.Since(start) > time.Second {
		t.Fatalf("%v after %s", err, time.Since(start))
	}
	if a := l.get(other); !a.bad || !strings.Contains(a.text, "the level is look") {
		t.Fatalf("%+v", a)
	}
	if data, _ := os.ReadFile(path); string(data) != "one" {
		t.Fatalf("%q", data)
	}
}

// check and execute join too. Gemini sent sleep 44 twice, and it ran twice.
func TestADoubleScriptRunsOnce(t *testing.T) {
	l := newWaitLab(t)
	args := map[string]any{"code": "await tools.write_file(Path='" + filepath.Join(l.root, "new.txt") + "', Content='x')\nr = await tools.run_command(CommandLine='echo x >> ran; sleep 0.5')\nreturn 'end'"}
	first := l.send(t.Context(), l.one, "execute", args)
	within(t, "the command in the script", func() bool { _, err := os.Stat(filepath.Join(l.root, "ran")); return err == nil })
	double := l.send(t.Context(), l.two, "execute", args)
	a, b := l.get(first), l.get(double)
	if a.bad || b.bad || !strings.Contains(a.text, "end") || !strings.Contains(b.text, "came twice") {
		t.Fatalf("%+v\n%+v", a, b)
	}
	l.ran(1)
}

// A call of Gemini on the web must end in less than 44 seconds. On this computer
// nothing sets such a limit.
func TestTheLongestCallOfGeminiOnTheWeb(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	for connect, want := range map[string]int{"public": 43_000, "local": 55_000} {
		rt := runtime.New(55_000, t.TempDir())
		HandlerWith(rt, Options{Connect: connect, PublicBase: "https://space.example", OwnerToken: "owner-password-ok"})
		if rt.HoldMs != want {
			t.Errorf("%s: %d ms", connect, rt.HoldMs)
		}
	}
}
