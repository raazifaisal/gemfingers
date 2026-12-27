package server

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/oauth"
	"gemfingers/internal/runtime"
)

func within(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal(what)
		}
	}
}

// "gemfingers revoke" is what the owner uses in an emergency, so nothing that
// the client started may go on.
func TestRevokeStopsWhatTheClientStarted(t *testing.T) {
	root := t.TempDir()
	rt := runtime.New(20_000, root)
	defer rt.KillAll()
	handler := HandlerWith(rt, Options{Connect: "public", PublicBase: "https://space.example", OwnerToken: "owner-password-ok"})
	ts := httptest.NewServer(handler)
	defer ts.Close()
	token := ownerAccessToken(t, ts)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	session := connectMCP(t, ctx, ts.URL+"/mcp", token)
	mustTool(t, ctx, session, "run_command", map[string]any{"CommandLine": "sleep 60", "WaitMsBeforeAsync": 300, "toolSummary": "wait"})
	marker := filepath.Join(root, "late.txt")
	answer := make(chan string, 1)
	go func() {
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "run_command", Arguments: map[string]any{
			"CommandLine": "sleep 3; echo late > late.txt; echo LATE-OUTPUT", "WaitMsBeforeAsync": 15_000, "toolSummary": "slow",
		}})
		if err != nil {
			answer <- err.Error()
			return
		}
		answer <- textOf(res)
	}()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/mcp", nil)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Mcp-Session-Id", session.ID())
	stream, err := http.DefaultClient.Do(req)
	if err != nil || stream.StatusCode != http.StatusOK {
		t.Fatalf("stream: %v %v", stream, err)
	}
	defer stream.Body.Close()
	within(t, "the commands did not start", func() bool { return len(rt.RunningTasks()) == 2 })

	start := time.Now()
	if _, err := handler.(*remoteHandler).command("revoke", nil); err != nil {
		t.Fatal(err)
	}
	within(t, "a command still runs", func() bool { return len(rt.RunningTasks()) == 0 })
	if text := <-answer; strings.Contains(text, "LATE-OUTPUT") {
		t.Errorf("the client got output after the revoke: %q", text)
	}
	if _, err := io.Copy(io.Discard, stream.Body); ctx.Err() != nil {
		t.Errorf("the stream stayed open: %v", err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("it took %s", took)
	}
	time.Sleep(time.Until(start.Add(3500 * time.Millisecond)))
	if _, err := os.Stat(marker); err == nil {
		t.Error("the command wrote a file after the revoke")
	}
}

// The token is checked when the headers arrive. A request that waits with its last
// byte until the owner has ended the connection must not run either.
func TestHalfSentRequestEndsWithItsConnection(t *testing.T) {
	const static = "static-token-0123456789"
	for name, test := range map[string]struct {
		token string // Empty means a login.
		end   func(*remoteHandler) error
		runs  bool
	}{
		"nothing ended": {"", func(*remoteHandler) error { return nil }, true},
		"revoke":        {"", func(h *remoteHandler) error { _, err := h.command("revoke", nil); return err }, false},
		"disconnect":    {"", func(h *remoteHandler) error { return h.login.Disconnect(h.login.Connected()[0].ID) }, false},
		"static token":  {static, func(h *remoteHandler) error { _, err := h.command("revoke", nil); return err }, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("GEMFINGERS_HOME", t.TempDir())
			root := t.TempDir()
			rt := runtime.New(1000, root)
			defer rt.KillAll()
			handler := HandlerWith(rt, Options{Connect: "public", PublicBase: "https://space.example", OwnerToken: "owner-password-ok", BearerToken: static})
			ts := httptest.NewServer(handler)
			defer ts.Close()
			token := test.token
			if token == "" {
				token = ownerAccessToken(t, ts)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			session := connectMCP(t, ctx, ts.URL+"/mcp", token)
			body := `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"write_file","arguments":{"Path":"` + root + `/late.txt","Content":"late"}}}`
			conn, err := net.Dial("tcp", ts.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			fmt.Fprintf(conn, "POST /mcp HTTP/1.1\r\nHost: space.example\r\nConnection: close\r\nContent-Type: application/json\r\nAccept: application/json, text/event-stream\r\n"+
				"Authorization: Bearer %s\r\nMcp-Session-Id: %s\r\nContent-Length: %d\r\n\r\n%s", token, session.ID(), len(body), body[:len(body)-1])
			time.Sleep(200 * time.Millisecond)
			if err := test.end(handler.(*remoteHandler)); err != nil {
				t.Fatal(err)
			}
			time.Sleep(100 * time.Millisecond)
			fmt.Fprint(conn, body[len(body)-1:])
			answer, _ := io.ReadAll(conn)
			time.Sleep(500 * time.Millisecond) // An ended request answers before its tool is done.
			if _, err := os.Stat(filepath.Join(root, "late.txt")); (err == nil) != test.runs {
				t.Fatalf("the file was written: %v\n%s", err == nil, answer)
			}
		})
	}
}

// After "gemfingers pair" Gemini has a new client ID. The files that the old
// connection changed must not stay locked.
func TestNewConnectionMayChangeTheFilesOfTheOldOne(t *testing.T) {
	root := t.TempDir()
	rt := runtime.New(1000, root)
	defer rt.KillAll()
	handler := HandlerWith(rt, Options{Connect: "public", PublicBase: "https://space.example", OwnerToken: "owner-password-ok"})
	login := handler.(*remoteHandler).login
	ts := httptest.NewServer(handler)
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	path := filepath.Join(root, "a.txt")
	write := func(session *mcp.ClientSession, text string) bool {
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "write_file", Arguments: map[string]any{"Path": path, "Content": text, "Overwrite": true}})
		if err != nil {
			t.Fatal(err)
		}
		return !res.IsError
	}
	first := connectMCP(t, ctx, ts.URL+"/mcp", pairedAccessToken(t, login))
	if !write(first, "a") {
		t.Fatal("the first connection cannot write")
	}
	second := connectMCP(t, ctx, ts.URL+"/mcp", pairedAccessToken(t, login))
	within(t, "the file is still locked", func() bool { return write(second, "b") })
	if connected := login.Connected(); len(connected) != 1 {
		t.Fatalf("%d connections", len(connected))
	}
}

// pairedAccessToken connects a client with the ID from "gemfingers pair".
func pairedAccessToken(t *testing.T, login *oauth.Provider) string {
	t.Helper()
	const callback = "https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp"
	param := func(address, name string) string {
		parsed, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		return parsed.Query().Get(name)
	}
	text, err := login.Pair(false, "")
	if err != nil {
		t.Fatal(err)
	}
	client, ok := login.Client(regexp.MustCompile(`Client ID:\s+(\S+)`).FindStringSubmatch(text)[1])
	if !ok {
		t.Fatalf("no client in %q", text)
	}
	page, _, err := login.Authorize(client, callback, "", "", "st")
	if err != nil {
		t.Fatal(err)
	}
	target, err := login.Approve(param(page, "txn"), "owner-password-ok")
	if err != nil {
		t.Fatal(err)
	}
	issued, err := login.ExchangeCode(client.ID, param(target, "code"), "", callback)
	if err != nil {
		t.Fatal(err)
	}
	return issued.AccessToken
}
