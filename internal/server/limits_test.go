package server

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/runtime"
)

// startListener runs the real listener, which httptest.NewServer does not use.
func startListener(t *testing.T, rt *runtime.Runtime, handler http.Handler, readTime time.Duration) (addr string) {
	t.Helper()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := free.Addr().(*net.TCPAddr).Port
	free.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- listen(ctx, rt, handler, "127.0.0.1", port, readTime) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(10 * time.Second):
			t.Error("the server did not stop")
		}
	})
	addr = fmt.Sprintf("127.0.0.1:%d", port)
	for range 100 {
		if conn, err := net.Dial("tcp", addr); err == nil {
			conn.Close()
			return addr
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the server did not start")
	return ""
}

func TestUnfinishedRequestsAreClosed(t *testing.T) {
	rt := runtime.New(1000, t.TempDir())
	addr := startListener(t, rt, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
	}), 300*time.Millisecond)
	for name, start := range map[string]string{
		"headers": "POST / HTTP/1.1\r\nHost: 127.0.0.1\r\nX-Slow: ",
		"body":    "POST / HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Length: 1000\r\n\r\nabc",
	} {
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_, _ = io.WriteString(conn, start)
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.ReadAll(conn); err != nil {
			t.Errorf("%s: the connection stayed open: %v", name, err)
		}
	}
}

// The limit is for reading a request. An answer may take much longer.
func TestSlowAnswersAreNotCut(t *testing.T) {
	rt := runtime.New(10_000, t.TempDir())
	rt.SetSandbox(false)
	mcpHandler := HandlerWith(rt, Options{Connect: "local"})
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcpHandler)
	mux.HandleFunc("/stream", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		for i := range 5 {
			fmt.Fprintln(w, "line", i)
			_ = http.NewResponseController(w).Flush()
			time.Sleep(300 * time.Millisecond)
		}
	})
	addr := startListener(t, rt, mux, 300*time.Millisecond)

	resp, err := http.Post("http://"+addr+"/stream", "text/plain", strings.NewReader("question"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	lines := 0
	for scan := bufio.NewScanner(resp.Body); scan.Scan(); {
		lines++
	}
	if lines != 5 {
		t.Errorf("the stream was cut after %d of 5 lines", lines)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	session := connectMCP(t, ctx, "http://"+addr+"/mcp", "")
	mustTool(t, ctx, session, "run_command", map[string]any{
		"CommandLine": "sleep 2; echo finished", "toolSummary": "slow", "WaitMsBeforeAsync": 10_000,
	})
}

func TestConnectionLimit(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := limitConnections(inner, 1)
	accepted := make(chan net.Conn)
	go func() {
		defer close(accepted)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			accepted <- conn
		}
	}()
	dial := func() net.Conn {
		conn, err := net.Dial("tcp", inner.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return conn
	}
	// A connection without an accepted request makes room for the next one.
	idle := dial()
	first := <-accepted
	dial()
	second := <-accepted
	_ = idle.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := idle.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("the idle connection is still open: %v", err)
	}
	first.Close() // net/http closes it again. It must free one place only.
	// A connection with an accepted request stays, and the next one waits.
	second.(*limitedConn).inUse.Store(true)
	dial()
	select {
	case <-accepted:
		t.Fatal("a connection was served above the limit")
	case <-time.After(200 * time.Millisecond):
	}
	second.Close()
	third := <-accepted
	third.(*limitedConn).inUse.Store(true)
	dial() // It waits for a place while the server stops.
	time.Sleep(50 * time.Millisecond)
	ln.Close()
	select {
	case <-accepted:
	case <-time.After(2 * time.Second):
		t.Fatal("Accept did not end after Close, so the server could not stop")
	}
}

// Anybody who knows the address can keep requests unfinished. The owner and
// Gemini must still get in.
func TestUnfinishedRequestsDoNotKeepOthersOut(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	rt := runtime.New(10_000, t.TempDir())
	handler := HandlerWith(rt, Options{Connect: "public", PublicBase: "https://space.example", OwnerToken: "owner-password-ok"})
	addr := startListener(t, rt, handler, 30*time.Second)
	outer := httptest.NewUnstartedServer(handler)
	outer.Start()
	defer outer.Close()
	token := ownerAccessToken(t, outer)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	session := connectMCP(t, ctx, "http://"+addr+"/mcp", token)
	slow := make(chan error, 1)
	go func() {
		_, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "run_command", Arguments: map[string]any{
			"CommandLine": "sleep 2", "toolSummary": "slow", "WaitMsBeforeAsync": 10_000,
		}})
		slow <- err
	}()
	time.Sleep(300 * time.Millisecond)
	for range maxConnections + 20 {
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		fmt.Fprint(conn, "POST /token HTTP/1.1\r\nHost: space.example\r\nContent-Length: 1000\r\n\r\na")
	}
	start := time.Now()
	mustTool(t, ctx, session, "workspace_context", map[string]any{})
	resp, err := http.Get("http://" + addr + "/web/login")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if took := time.Since(start); took > 3*time.Second || resp.StatusCode != http.StatusOK {
		t.Errorf("status %d after %s", resp.StatusCode, took)
	}
	if err := <-slow; err != nil {
		t.Errorf("a running tool call was cut: %v", err)
	}
}

func TestClosedSessionFreesItsFiles(t *testing.T) {
	for name, end := range map[string]func(*mcp.ClientSession){
		"ended by the client": func(s *mcp.ClientSession) { _ = s.Close() },
		"idle":                func(*mcp.ClientSession) {},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			rt := runtime.New(10_000, root)
			rt.SetSandbox(false)
			t.Cleanup(func() { rt.KillAll() })
			opt := Options{Connect: "local"}
			if name == "idle" {
				opt.idleSession = 400 * time.Millisecond
			}
			ts := httptest.NewServer(HandlerWith(rt, opt))
			defer ts.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			path := filepath.Join(root, "a.txt")
			first := connectMCP(t, ctx, ts.URL+"/mcp", "")
			mustTool(t, ctx, first, "write_file", map[string]any{"Path": path, "Content": "a"})
			// A call that is longer than the idle limit must finish.
			mustTool(t, ctx, first, "run_command", map[string]any{
				"CommandLine": "sleep 1", "toolSummary": "slow", "WaitMsBeforeAsync": 10_000,
			})
			end(first)
			deadline := time.Now().Add(5 * time.Second)
			for {
				second := connectMCP(t, ctx, ts.URL+"/mcp", "")
				result, err := second.CallTool(ctx, &mcp.CallToolParams{Name: "write_file", Arguments: map[string]any{
					"Path": path, "Content": "b", "Overwrite": true,
				}})
				if err == nil && !result.IsError {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("the file is still claimed: %v %s", err, textOf(result))
				}
				time.Sleep(100 * time.Millisecond)
			}
		})
	}
}

func TestOtherHostNamesAreRefusedOnEveryRoute(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	root := t.TempDir()
	ts := httptest.NewServer(HandlerWith(runtime.New(1000, root), Options{
		Connect: "public", PublicBase: "https://space.example", OwnerToken: "owner-password-ok", Workspace: root,
	}))
	defer ts.Close()
	for _, path := range []string{"/", "/healthz", "/web/login", "/register", "/token", "/.well-known/oauth-authorization-server"} {
		for host, refused := range map[string]bool{"evil.example": true, "space.example": false, "127.0.0.1:7676": false} {
			req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
			req.Host = host
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if got := strings.Contains(string(body), "invalid Host"); got != refused {
				t.Errorf("%s for host %s: refused=%v, status %d", path, host, got, resp.StatusCode)
			}
		}
	}
}

func TestRequestLogStaysSmallInAFlood(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMFINGERS_HOME", home)
	handler := withRequestLogSink(http.NotFoundHandler(), newRequestLogSink(0))
	long := strings.Repeat("x", 20_000)
	for range 1000 {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/"+long+"?client_id="+long, nil))
	}
	info, err := os.Stat(filepath.Join(home, requestLogName))
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > 300_000 {
		t.Fatalf("1000 requests wrote %d bytes", info.Size())
	}
}
