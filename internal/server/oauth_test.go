package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/instance"
	"gemfingers/internal/runtime"
)

func TestOAuthClientSurvivesNewProcess(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMFINGERS_HOME", home)
	t.Setenv("GEMINI_SPACE_HOME", "")
	root := t.TempDir()
	opt := Options{
		Connect: "public", PublicBase: "https://space.example", ListenHost: "0.0.0.0",
		ListenPort: 8765, OwnerToken: "owner-password-ok", Workspace: root,
	}
	first := httptest.NewServer(HandlerWith(runtime.New(1000, root), opt))
	token := ownerAccessToken(t, first)
	first.Close()

	// A new HandlerWith is a new process: it must load oauth.json, not start empty.
	second := HandlerWith(runtime.New(1000, root), opt)
	login := second.(*remoteHandler).login
	if owner, ok := login.AccessClient(token); !ok || owner == "" {
		t.Fatal("the access token does not work after a restart")
	}
	clientID := login.Connected()[0].ID
	if _, err := login.Pair(false, ""); err != nil {
		t.Fatal(err)
	}
	q := url.Values{}
	q.Set("client_id", clientID)
	q.Set("redirect_uri", "https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp")
	q.Set("code_challenge", "challenge")
	q.Set("resource", "http://127.0.0.1:8765/mcp")
	q.Set("state", "st")
	q.Set("response_type", "code")
	rec := httptest.NewRecorder()
	second.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/authorize?"+q.Encode(), nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("restarted authorize %d %s", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	parsed, err := url.Parse(loc)
	if err != nil || !strings.Contains(parsed.Path, "/oauth/approve") || parsed.Query().Get("txn") == "" {
		t.Fatalf("location %q", loc)
	}
	page := httptest.NewRecorder()
	open := httptest.NewRequest(http.MethodGet, parsed.RequestURI(), nil)
	for _, cookie := range rec.Result().Cookies() {
		open.AddCookie(cookie)
	}
	second.ServeHTTP(page, open)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "owner_token") {
		t.Fatalf("approval page %d %s", page.Code, page.Body.String())
	}
	if strings.Contains(page.Body.String(), "unknown client") {
		t.Fatal("approval page was the unknown client error")
	}

	// Same client, parameters only in a form body.
	form := url.Values{}
	form.Set("client_id", clientID)
	form.Set("redirect_uri", "https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp")
	form.Set("code_challenge", "challenge")
	form.Set("resource", "http://127.0.0.1:8765/mcp")
	form.Set("state", "body")
	rec = httptest.NewRecorder()
	post := httptest.NewRequest(http.MethodPost, "/authorize", strings.NewReader(form.Encode()))
	post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	second.ServeHTTP(rec, post)
	if rec.Code != http.StatusFound || strings.Contains(rec.Body.String(), "unknown client") {
		t.Fatalf("form authorize %d %s", rec.Code, rec.Body.String())
	}
}

func TestProtectedResourceMetadataAndCORS(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	root := t.TempDir()
	handler := HandlerWith(runtime.New(1000, root), Options{
		Connect: "public", PublicBase: "https://space.example/", ListenHost: "0.0.0.0",
		ListenPort: 8765, OwnerToken: "pw", Workspace: root,
	})
	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %d %s", path, rec.Code, rec.Body.String())
		}
		var doc map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		if doc["resource"] != "https://space.example/mcp" {
			t.Fatalf("%s resource %#v", path, doc["resource"])
		}
	}
	opt := httptest.NewRecorder()
	handler.ServeHTTP(opt, httptest.NewRequest(http.MethodOptions, "/register", nil))
	if opt.Code == http.StatusMethodNotAllowed || strings.Contains(opt.Body.String(), "method") {
		t.Fatalf("OPTIONS /register %d %q", opt.Code, opt.Body.String())
	}
	if opt.Header().Get("Access-Control-Allow-Origin") != "*" ||
		!strings.Contains(opt.Header().Get("Access-Control-Allow-Methods"), "POST") ||
		!strings.Contains(opt.Header().Get("Access-Control-Allow-Headers"), "Content-Type") {
		t.Fatalf("CORS headers: %#v", opt.Header())
	}
	unauth := httptest.NewRecorder()
	handler.ServeHTTP(unauth, httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{}`)))
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("mcp status %d", unauth.Code)
	}
	want := `resource_metadata="https://space.example/.well-known/oauth-protected-resource/mcp"`
	if !strings.Contains(unauth.Header().Get("WWW-Authenticate"), want) {
		t.Fatalf("WWW-Authenticate %q", unauth.Header().Get("WWW-Authenticate"))
	}
}

func TestLocalSkipsOAuth(t *testing.T) {
	root := t.TempDir()
	handler := Handler(runtime.New(1000, root), "127.0.0.1", 7676)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(`{}`)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("local /register %d", rec.Code)
	}
	mcpRec := httptest.NewRecorder()
	handler.ServeHTTP(mcpRec, httptest.NewRequest(http.MethodGet, "/mcp", nil))
	if mcpRec.Code == http.StatusUnauthorized {
		t.Fatal("local /mcp required a bearer token")
	}
}

func TestStaticBearerTokenAlongsideOAuth(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	root := t.TempDir()
	staticTok := "gh_test_static_bearer_token_123456"
	handler := HandlerWith(runtime.New(1000, root), Options{
		Connect:     "cloudflare",
		PublicBase:  "https://mcp.example.com",
		ListenHost:  "127.0.0.1",
		ListenPort:  8766,
		OwnerToken:  "owner-password-ok",
		BearerToken: staticTok,
		Workspace:   root,
	})

	// Missing Authorization header -> 401 with OAuth resource metadata challenge
	unauth := httptest.NewRecorder()
	handler.ServeHTTP(unauth, httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{}`)))
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", unauth.Code)
	}
	if !strings.Contains(unauth.Header().Get("WWW-Authenticate"), "https://mcp.example.com/.well-known/oauth-protected-resource/mcp") {
		t.Fatalf("missing resource_metadata in WWW-Authenticate: %q", unauth.Header().Get("WWW-Authenticate"))
	}

	// Wrong Bearer token -> 401
	wrong := httptest.NewRecorder()
	wrongReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{}`))
	wrongReq.Header.Set("Authorization", "Bearer wrong-token")
	handler.ServeHTTP(wrong, wrongReq)
	if wrong.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong token, got %d", wrong.Code)
	}

	// Valid static Bearer token -> passes auth gate (reaches MCP handler)
	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`
	okRec := httptest.NewRecorder()
	okReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(initBody))
	okReq.Header.Set("Authorization", "Bearer "+staticTok)
	okReq.Header.Set("Content-Type", "application/json")
	okReq.Header.Set("Accept", "application/json, text/event-stream")
	handler.ServeHTTP(okRec, okReq)
	if okRec.Code == http.StatusUnauthorized {
		t.Fatalf("static Bearer token was rejected: %d %s", okRec.Code, okRec.Body.String())
	}
}

// serveOn starts a server with a control port, as "gemfingers serve" does.
func serveOn(t *testing.T, opt Options) *remoteHandler {
	t.Helper()
	if err := instance.Record(config.Config{Connect: "public", ListenPort: 7676}); err != nil {
		t.Fatal(err)
	}
	handler := HandlerWith(runtime.New(1000, t.TempDir()), opt).(*remoteHandler)
	t.Cleanup(handler.announcePairing())
	return handler
}

func mcpStatus(handler http.Handler, token, body string) int {
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec.Code
}

const initializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`

func TestOwnerCommandsReachTheServer(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	forgot := false
	handler := serveOn(t, Options{
		Connect: "public", PublicBase: "https://space.example", OwnerToken: "owner-password-ok",
		BearerToken: "static-token-0123456789", ForgetBearer: func() string { forgot = true; return "forgotten" },
	})
	if text, err := instance.Control("pair", nil); err != nil || !strings.Contains(text, "Client secret:") {
		t.Fatalf("pair: %v %q", err, text)
	}
	if text, err := instance.Control("pair", url.Values{"redirect": {"https://evil.example/cb"}}); err == nil || !strings.Contains(err.Error(), "redirect URI") {
		t.Fatalf("a wrong callback address: %v %q", err, text)
	}
	if text, err := instance.Control("connections", nil); err != nil || !strings.Contains(text, "No app") {
		t.Fatalf("connections: %v %q", err, text)
	}
	for _, name := range []string{"serve", "unserve", "open"} { // The app needs them in each mode.
		if _, err := instance.Control(name, url.Values{"folder": {"/not/there"}}); err == nil || strings.Contains(err.Error(), "does not know") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if status := mcpStatus(handler, "static-token-0123456789", initializeBody); status != http.StatusOK {
		t.Fatalf("static token before: %d", status)
	}
	if text, err := instance.Control("revoke", nil); err != nil || !forgot || !strings.Contains(text, "forgotten") {
		t.Fatalf("revoke: %v %q", err, text)
	}
	if status := mcpStatus(handler, "static-token-0123456789", initializeBody); status != http.StatusUnauthorized {
		t.Fatalf("static token after revoke: %d", status)
	}
	if status := mcpStatus(handler, "", initializeBody); status != http.StatusUnauthorized {
		t.Fatalf("an empty token after revoke: %d", status)
	}
	if _, err := instance.Control("nonsense", nil); err == nil || !strings.Contains(err.Error(), "gemfingers stop") {
		t.Fatalf("an unknown command: %v", err)
	}
}

func TestStepsReachTheFirstToolCall(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	handler := HandlerWith(runtime.New(1000, t.TempDir()), Options{
		Connect: "public", PublicBase: "https://space.example", OwnerToken: "owner-password-ok",
	})
	var mu sync.Mutex
	var lines []string
	handler.(*remoteHandler).login.Print = func(line string) { mu.Lock(); defer mu.Unlock(); lines = append(lines, line) }
	ts := httptest.NewServer(handler)
	defer ts.Close()
	token := ownerAccessToken(t, ts)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for range 2 { // Gemini opens a new session for each batch of calls.
		session := connectMCP(t, ctx, ts.URL+"/mcp", token)
		mustTool(t, ctx, session, "workspace_context", map[string]any{})
		mustTool(t, ctx, session, "workspace_context", map[string]any{})
		_ = session.Close()
	}
	mu.Lock()
	defer mu.Unlock()
	text := strings.Join(lines, "\n")
	for _, step := range []string{"Step 2", "Step 3", "Step 4", "Step 5", "Step 6"} {
		if strings.Count(text, step) != 1 {
			t.Errorf("%s shows %d times:\n%s", step, strings.Count(text, step), text)
		}
	}
	if strings.Contains(text, token) {
		t.Error("a token is in the terminal")
	}
}

// The model and the owner get the address of the console on this computer.
func TestApprovalLinkIsLocal(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	for remote, want := range map[bool]string{false: "http://127.0.0.1:7676/web", true: "https://space.example/web"} {
		rt := runtime.New(1000, t.TempDir())
		handler := HandlerWith(rt, Options{Connect: "public", PublicBase: "https://space.example", ListenPort: 7676, OwnerToken: "owner-password-ok", RemoteConsole: remote})
		if _, got := rt.WebApproval(); got != want {
			t.Errorf("remote console %v: %s", remote, got)
		}
		req := httptest.NewRequest(http.MethodGet, "https://space.example/web/login", nil)
		rec := httptest.NewRecorder()
		if handler.ServeHTTP(rec, req); (rec.Code == http.StatusOK) != remote {
			t.Errorf("remote console %v: status %d at the public address", remote, rec.Code)
		}
	}
}
