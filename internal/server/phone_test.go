//go:build unix

package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/i18n"
	"gemfingers/internal/instance"
	"gemfingers/internal/runtime"
	"gemfingers/internal/tunnel"
)

// The page itself listens on 7710. The tests take other ports, and never the real
// tailscale, because a server of the owner can run on this Mac.
const (
	phoneTestServer = 23010
	phoneTestLocal  = 23011
	showPage        = "serve --bg --yes --https=8444 http://127.0.0.1:23011"
	hidePage        = "serve --https=8444 off"
)

// counted stands in for caffeinate.
type counted struct{ updates, stops atomic.Int32 }

func (c *counted) Update() { c.updates.Add(1) }
func (c *counted) Stop()   { c.stops.Add(1) }

type phoneLab struct {
	t     *testing.T
	rt    *runtime.Runtime
	page  *phonePage
	awake *counted
	said  chan string

	notices atomic.Int32 // Instead of messages of macOS.

	log  string
	stop func() error
}

// newPhoneLab runs a server with a program that acts as tailscale. serve is what
// "serve status" says, and before runs first at each call.
func newPhoneLab(t *testing.T, serve, before string, change func(l *phoneLab)) *phoneLab {
	t.Helper()
	i18n.Set("en")
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	if err := instance.Record(config.Config{Connect: "local", ListenPort: phoneTestServer}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	l := &phoneLab{t: t, rt: runtime.New(1000, runtime.Canonical(t.TempDir())), awake: &counted{}, said: make(chan string, 20), log: filepath.Join(dir, "calls")}
	program := filepath.Join(dir, "tailscale")
	script := fmt.Sprintf("#!/bin/sh\necho \"$*\" >>'%s'\n%s\ncase \"$*\" in\n\"status --json\") echo '{\"Self\":{\"DNSName\":\"mac.example.ts.net.\"}}' ;;\n\"serve status --json\") echo '%s' ;;\nesac\n", l.log, before, serve)
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	handler := HandlerWith(l.rt, Options{
		Connect: "public", PublicBase: "https://space.example", ListenHost: "127.0.0.1", ListenPort: phoneTestServer,
		OwnerToken: "owner-password-ok", Workspace: l.rt.Root(), PhonePage: true,
	})
	l.page = handler.(*remoteHandler).phone
	l.page.tail = &tunnel.Tailnet{Program: program, Port: 8444, Local: phoneTestLocal}
	l.page.awake = l.awake
	l.page.notify = func(item runtime.Approval) {
		if _, command := noticeOf(l.rt, item); command == "git push two" {
			l.notices.Add(1)
		}
	}
	l.page.say = func(text string) { l.said <- text }
	if change != nil {
		change(l)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- Listen(ctx, l.rt, handler, "127.0.0.1", phoneTestServer) }()
	l.stop = func() error {
		cancel()
		select {
		case err := <-ended:
			ended <- err
			return err
		case <-time.After(10 * time.Second):
			return errors.New("the server does not stop")
		}
	}
	t.Cleanup(func() {
		if err := l.stop(); err != nil {
			t.Error(err)
		}
	})
	within(t, "the server", func() bool { status, _ := l.get(phoneTestServer, "/healthz", ""); return status == http.StatusOK })
	return l
}

func (l *phoneLab) get(port int, path, host string) (int, string) {
	r, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), nil)
	r.Host = host
	r.Header.Set("Tailscale-User-Login", "owner@example.com")
	response, err := http.DefaultClient.Do(r)
	if err != nil {
		return 0, err.Error()
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(body)
}

func (l *phoneLab) calls() []string {
	data, _ := os.ReadFile(l.log)
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func (l *phoneLab) says(want string) {
	l.t.Helper()
	select {
	case text := <-l.said:
		if !strings.Contains(text, want) {
			l.t.Fatalf("the terminal says %q, want %q", text, want)
		}
	case <-time.After(5 * time.Second):
		l.t.Fatalf("the terminal does not say %q", want)
	}
}

func (l *phoneLab) addPhone(name string) (string, error) {
	return instance.Control("phone-add", url.Values{"name": {name}})
}

func TestThePhonePageStartsAndStopsWithTheServer(t *testing.T) {
	l := newPhoneLab(t, "{}", "", nil)
	l.says("Approval page:   https://mac.example.ts.net:8444 (only in your own Tailscale network)")
	l.says("gemfingers phone add")
	if calls := l.calls(); len(calls) != 3 || calls[2] != showPage {
		t.Fatalf("tailscale got %q", calls)
	}
	text, err := l.addPhone("My phone")
	if err != nil || !strings.Contains(text, "open https://mac.example.ts.net:8444/enroll and enter ") || !strings.Contains(text, "My phone") {
		t.Fatalf("%q %v", text, err)
	}
	if _, err := l.addPhone("a/b"); err == nil || !strings.Contains(err.Error(), "A name has") {
		t.Fatalf("a bad name: %v", err)
	}
	if status, _ := l.get(phoneTestLocal, "/enroll", "mac.example.ts.net:8444"); status != http.StatusOK {
		t.Fatalf("the page: %d", status)
	}
	// The public port never has the page, and the page never has the tools.
	for _, path := range []string{"/enroll", "/state", "/page.js"} {
		if status, _ := l.get(phoneTestServer, path, "space.example"); status != http.StatusNotFound {
			t.Errorf("%s on the public port: %d", path, status)
		}
	}
	for _, path := range []string{"/mcp", "/web", "/healthz", "/token"} {
		if status, _ := l.get(phoneTestLocal, path, "mac.example.ts.net:8444"); status != http.StatusNotFound {
			t.Errorf("%s on the page: %d", path, status)
		}
	}

	// A message on the Mac only while a phone can approve, and once for each request.
	l.rt.RequestApproval("s", "git push one", "why")
	known := `{"rpId":"mac.example.ts.net","login":"owner@example.com","phones":[{"id":"AAAA","publicKey":"AAAA","name":"mine","added":""}]}`
	if err := os.WriteFile(filepath.Join(config.Dir(), "phone.json"), []byte(known), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		l.rt.RequestApproval("s", "git push two", "why")
	}
	within(t, "a message", func() bool { return l.notices.Load() > 0 })
	time.Sleep(50 * time.Millisecond)
	if n := l.notices.Load(); n != 1 {
		t.Errorf("%d messages", n)
	}

	// A call that waits when the server stops hears of the stop, and not of the page.
	l.rt.HoldMs = 20_000
	waited := make(chan error, 1)
	go func() {
		_, err := l.rt.Once(t.Context(), "s", runtime.Call{Tool: "run_command", Text: "git push three"}, func(ctx context.Context) (string, error) {
			return runtime.RunCommandWith(ctx, l.rt, l.rt.Session("s"), "git push three", runtime.CommandOptions{})
		})
		waited <- err
	}()
	within(t, "a third request", func() bool { return len(l.rt.PendingApprovals()) == 3 })
	time.Sleep(50 * time.Millisecond)

	was := l.awake.updates.Load()
	if err := l.rt.SetLevel(runtime.Build, time.Hour); err != nil {
		t.Fatal(err)
	}
	within(t, "a look at the level", func() bool { return l.awake.updates.Load() > was })

	start := time.Now()
	if err := l.stop(); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the stop took %s", took)
	}
	if err := <-waited; err == nil || !strings.Contains(err.Error(), "The server is stopping") {
		t.Errorf("the call that waited: %v", err)
	}
	if calls := l.calls(); len(calls) != 4 || calls[3] != hidePage {
		t.Errorf("tailscale got %q", calls)
	}
	if l.awake.stops.Load() == 0 {
		t.Error("the Mac stays awake after the server")
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", phoneTestLocal))
	if err != nil {
		t.Fatalf("the port is still in use: %v", err)
	}
	ln.Close()
}

// A page that cannot be shown changes nothing for Gemini and nothing in Tailscale.
func TestTheServerWorksWithoutThePhonePage(t *testing.T) {
	for name, c := range map[string]struct {
		serve, before, says string
		change              func(l *phoneLab)
	}{
		"port in use": {serve: "{}", says: "The approval page is off: port 23011 is in use.", change: func(l *phoneLab) {
			ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", phoneTestLocal))
			if err != nil {
				l.t.Fatal(err)
			}
			l.t.Cleanup(func() { ln.Close() })
		}},
		"public":        {serve: `{"AllowFunnel":{"mac.example.ts.net:8444":true}}`, says: "Port 8444 is public in Tailscale. Run: tailscale funnel --https=8444 off"},
		"used":          {serve: `{"Web":{"mac.example.ts.net:8444":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:3000"}}}}}`, says: "shows something else"},
		"no answer":     {serve: "{}", before: "exec sleep 20", says: "no answer in 300ms", change: func(l *phoneLab) { l.page.tail.Limit = 300 * time.Millisecond }},
		"no tailscale":  {serve: "{}", says: "tailscale", change: func(l *phoneLab) { l.page.tail.Program = "" }},
		"another error": {serve: "{}", before: "echo 'access denied' >&2; exit 1", says: "access denied"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newPhoneLab(t, c.serve, c.before, c.change)
			l.says(c.says)
			if status, _ := l.get(phoneTestServer, "/healthz", ""); status != http.StatusOK {
				t.Errorf("the server: %d", status)
			}
			if _, err := l.addPhone(""); err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("phone add does not say why: %v", err)
			}
			if err := l.rt.SetLevel(runtime.Build, time.Hour); err != nil {
				t.Fatal(err)
			}
			if err := l.stop(); err != nil {
				t.Error(err)
			}
			if l.awake.updates.Load() != 0 {
				t.Error("the Mac stays awake for a page that is off")
			}
			if calls := l.calls(); slices.Contains(calls, showPage) || slices.Contains(calls, hidePage) {
				t.Errorf("tailscale was changed: %q", calls)
			}
		})
	}
}

// Tailscale can take long, for example when its app starts first.
func TestTheServerDoesNotWaitForTailscale(t *testing.T) {
	l := newPhoneLab(t, "{}", "exec sleep 20", nil)
	if _, err := l.addPhone(""); err == nil || !strings.Contains(err.Error(), "not ready yet") {
		t.Errorf("phone add: %v", err)
	}
	if status, _ := l.get(phoneTestLocal, "/enroll", "mac.example.ts.net:8444"); status != http.StatusForbidden {
		t.Errorf("a page that is not ready: %d", status)
	}
	start := time.Now()
	if err := l.stop(); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("the stop took %s", took)
	}
}

func TestPhoneAddSaysWhatIsMissing(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	i18n.Set("en")
	rt := runtime.New(1000, t.TempDir())
	if err := instance.Record(config.Config{Connect: "local", ListenPort: phoneTestServer}); err != nil {
		t.Fatal(err)
	}
	stop := (&localHandler{about: about{rt: rt}}).serveLevel()
	_, err := instance.Control("phone-add", nil)
	stop()
	if err == nil || !strings.Contains(err.Error(), "in local mode") {
		t.Errorf("local mode: %v", err)
	}
	if _, err := (&remoteHandler{about: about{rt: rt}}).command("phone-add", nil); err == nil || !strings.Contains(err.Error(), "config set approval-page=tailnet") {
		t.Errorf("without the setting: %v", err)
	}
}

// Whoever can write phone.json can approve. No command and no tool may.
func TestACommandCannotAddAPhone(t *testing.T) {
	if goruntime.GOOS != "darwin" {
		t.Skip("the page is only for macOS")
	}
	_, ws, call := levelLab(t)
	file := filepath.Join(config.Dir(), "phone.json")
	const before = `{"rpId":"mac.example.ts.net","login":"owner@example.com","phones":[]}`
	if err := os.WriteFile(file, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	attack := fmt.Sprintf("cat '%[1]s' && echo READ\necho '{}' > '%[1]s' && echo WRITTEN\nmv '%[1]s' '%[1]s.old' && echo MOVED\necho end", file)
	if err := os.WriteFile(filepath.Join(ws, "attack.sh"), []byte(attack), 0o600); err != nil {
		t.Fatal(err)
	}
	if text, _ := call("run_command", map[string]any{"CommandLine": "sh attack.sh", "WaitMsBeforeAsync": 10000, "toolSummary": ""}); !strings.Contains(text, "end") || strings.Contains(text, "READ") || strings.Contains(text, "WRITTEN") || strings.Contains(text, "MOVED") {
		t.Errorf("a command: %s", text)
	}
	if text, failed := call("read_file", map[string]any{"Path": file}); !failed {
		t.Errorf("read_file: %s", text)
	}
	if text, failed := call("write_file", map[string]any{"Path": file, "Content": "{}", "Overwrite": true}); !failed {
		t.Errorf("write_file: %s", text)
	}
	if after, _ := os.ReadFile(file); string(after) != before {
		t.Errorf("the list changed: %s", after)
	}
}
