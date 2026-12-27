package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/instance"
	"gemfingers/internal/runtime"
	"gemfingers/internal/settings"
	"gemfingers/internal/tunnel"
)

func askState(t *testing.T) (instance.State, string) {
	t.Helper()
	text, err := instance.Control("state", nil)
	if err != nil {
		t.Fatal(err)
	}
	s, err := instance.AskState(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return s, text
}

// connect puts a connected app into the file of the logins, as the server writes it.
func connectApps(t *testing.T, names ...string) {
	t.Helper()
	clients, grants := map[string]any{}, map[string]any{}
	now := time.Now().Unix()
	for i, name := range names {
		id := fmt.Sprintf("client-%03d", i)
		clients[id] = map[string]any{"client_id": id, "client_name": name, "manual": true, "client_secret_sha256": "hash-of-the-secret"}
		grants[fmt.Sprint("grant", i)] = map[string]any{"client_id": id, "refresh": "hash-of-the-refresh-token", "created_at": now, "expires_at": now + 3600, "used_at": now - 60, "access": map[string]int64{"hash-of-the-access-token": now + 3600}}
	}
	data, _ := json.Marshal(map[string]any{"clients": clients, "grants": grants})
	if err := os.WriteFile(filepath.Join(config.Dir(), "oauth.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

const hostile = "\x1b]0;owned\x07\x1b[2J\u202e<script>\r\t"

func TestTheStateOfARemoteServer(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	const secret = "sk-" + "proj-Zk3VnQ8sT1uWxY2zA4bC5dE6fG7hJ8kL9mN0pQrS"
	workspace := t.TempDir()
	for name, text := range map[string]string{".env": "API_KEY=" + secret + "\n", "AGENTS.md": "Do this.\n"} {
		if err := os.WriteFile(filepath.Join(workspace, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	connectApps(t, "Gemini"+hostile)
	cfg, _ := config.Defaults()
	cfg.Connect, cfg.Workspace, cfg.PublicBaseURL = "public", workspace, "https://space.example"
	if _, err := config.Write(cfg); err != nil {
		t.Fatal(err)
	}
	const bearer = "static-token-0123456789"
	if _, err := tunnel.SaveCloudflareSettings(tunnel.CloudflareSettings{BearerToken: bearer, Proxy: "http://me:proxy-password@127.0.0.1:1"}); err != nil {
		t.Fatal(err)
	}
	started, err := settings.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := instance.Record(config.Config{Connect: "public", ListenPort: 22076}); err != nil {
		t.Fatal(err)
	}
	rt := runtime.New(1000, workspace)
	rt.SetAuditLog("/the/log.jsonl")
	handler := HandlerWith(rt, Options{
		Connect: "public", PublicBase: "https://space.example", ListenPort: 22076, OwnerToken: "owner-password-ok", BearerToken: bearer, Started: started,
		ForgetBearer: func() string { _, _ = tunnel.DeleteCloudflareSettings(); return "" },
	}).(*remoteHandler)
	t.Cleanup(handler.announcePairing())
	rt.RequestApproval("s", hostile+"rm -rf x "+secret+"\nsecond line", "why")
	rt.NoteBlockedHost("evil.example.com")
	if err := rt.SetLevel(runtime.Build, time.Hour); err != nil {
		t.Fatal(err)
	}

	s, text := askState(t)
	for _, no := range []string{secret, bearer, "owner-password-ok", "proxy-password", "hash-of", "\x1b", `\u001b`, "\u202e", "second line"} {
		if strings.Contains(text, no) {
			t.Errorf("%q is in the state: %s", no, text)
		}
	}
	if s.Connect != "public" || s.Workspace != rt.Root() || s.Address != "https://space.example/mcp" || s.Console != "http://127.0.0.1:22076/web" || s.Log != "/the/log.jsonl" {
		t.Errorf("the server: %+v", s)
	}
	if left := time.Until(s.Until); s.Level != "build" || s.Next != "look" || left < 59*time.Minute || left > time.Hour {
		t.Errorf("the level: %s, %s left, then %s", s.Level, left, s.Next)
	}
	if s.Apps.N != 1 || !strings.HasPrefix(s.Apps.First[0].Name, "Gemini<U+001B>]0;owned") || s.Apps.First[0].Used.IsZero() || !s.Pairing.IsZero() {
		t.Errorf("the apps: %+v, pairing %s", s.Apps, s.Pairing)
	}
	if s.Waiting.N != 1 || s.Waiting.First[0].Kind != "command" || !strings.Contains(s.Waiting.First[0].Text, "rm -rf x") || s.Blocked != 1 || s.Files != 1 || s.Page.Wanted {
		t.Errorf("what waits: %+v, %d blocked, %d files, page %+v", s.Waiting, s.Blocked, s.Files, s.Page)
	}
	if len(s.Changed) > 0 {
		t.Errorf("changed at once: %s", s.Changed)
	}

	// Another program changes the files. The server uses the hosts at once.
	cfg.Policy.AllowHosts, cfg.HoldMs = []string{"a.example.com"}, 2000
	if _, err := config.Write(cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := tunnel.SaveCloudflareSettings(tunnel.CloudflareSettings{BearerToken: "another-token-0123456789"}); err != nil {
		t.Fatal(err)
	}
	if s, _ := askState(t); !slices.Equal(s.Changed, []string{"hold-ms", "cf-proxy", "bearer-token"}) {
		t.Errorf("changed: %s", s.Changed)
	}

	if text, err := instance.Control("disconnect", url.Values{"id": {"client-000"}}); err != nil || !strings.Contains(text, "is disconnected") {
		t.Errorf("disconnect: %q %v", text, err)
	}
	if text, err := instance.Control("disconnect", url.Values{"id": {"client-000"}}); err == nil || !strings.Contains(err.Error(), "not connected any more") {
		t.Errorf("a second time: %q %v", text, err)
	}
	if _, err := instance.Control("pair", nil); err != nil {
		t.Fatal(err)
	}
	if s, _ := askState(t); s.Apps.N != 0 || time.Until(s.Pairing) < 14*time.Minute {
		t.Errorf("after disconnect and pair: %+v, pairing %s", s.Apps, s.Pairing)
	}
	// After revoke, no token waits for the next start.
	if _, err := instance.Control("revoke", nil); err != nil {
		t.Fatal(err)
	}
	if s, _ := askState(t); slices.Contains(s.Changed, "bearer-token") {
		t.Errorf("after revoke: %s", s.Changed)
	}
}

// The panel gets an answer that is cut at 64 KB, and half of it is no JSON.
func TestTheStateStaysSmall(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	long := strings.Repeat("\U00020000", 400) // A letter of 4 bytes.
	names := make([]string, 30)
	for i := range names {
		names[i] = long
	}
	connectApps(t, names...)
	handler := serveOn(t, Options{Connect: "public", PublicBase: "https://space.example", OwnerToken: "owner-password-ok"})
	for i := range 40 {
		handler.rt.RequestApproval("s", fmt.Sprint(i, long), long)
	}
	var tasks []runtime.RunningTask
	for range 40 {
		tasks = append(tasks, runtime.RunningTask{Command: long})
	}
	full := handler.state()
	full.Running, full.Stops, full.StopsBuild = commands(tasks), commands(tasks), commands(tasks)
	text, err := full.JSON()
	if err != nil || len(text) > 60<<10 {
		t.Errorf("%d bytes, %v", len(text), err)
	}
	s, _ := askState(t)
	if s.Waiting.N != 40 || len(s.Waiting.First) != instance.MostItems || s.Apps.N != 30 || len(s.Apps.First) != instance.MostItems {
		t.Errorf("%d of %d requests, %d of %d apps", len(s.Waiting.First), s.Waiting.N, len(s.Apps.First), s.Apps.N)
	}
	if n := len([]rune(s.Waiting.First[0].Text)); n != instance.MostLetters {
		t.Errorf("a text of %d letters", n)
	}
}

func TestTheStateOfALocalServer(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	const port = 22079
	if err := instance.Record(config.Config{Connect: "local", ListenPort: port}); err != nil {
		t.Fatal(err)
	}
	rt := runtime.New(1000, t.TempDir())
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error)
	go func() { ended <- Listen(ctx, rt, Handler(rt, "127.0.0.1", port), "127.0.0.1", port) }()
	within(t, "the control channel", func() bool { _, err := instance.Control("state", nil); return err == nil })
	s, _ := askState(t)
	if s.Connect != "local" || s.Address != "http://127.0.0.1:22079/mcp" || s.Console != "http://127.0.0.1:22079/web" || s.Workspace != rt.Root() || s.Level != "build" || s.Page.Wanted {
		t.Errorf("%+v", s)
	}
	stop()
	if err := <-ended; err != nil {
		t.Error(err)
	}
	if _, err := instance.AskState(time.Second); err != instance.ErrNoControl {
		t.Errorf("after the end: %v", err)
	}
}
