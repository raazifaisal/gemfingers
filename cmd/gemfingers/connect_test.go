package main

import (
	"bytes"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gemfingers/internal/config"
	"gemfingers/internal/instance"
	"gemfingers/internal/oauth"
	"gemfingers/internal/tunnel"
)

// A static token would open the server to the internet without the login, so the
// server must stop before it opens a tunnel.
func TestRemoteModesRefuseAStaticToken(t *testing.T) {
	const random = "gh_0123456789abcdef0123456789"
	refuse := func(connect, flag string, allow bool) string {
		token, source, remove := findBearer(connect, flag)
		if err := checkBearer(connect, token, source, remove, allow); err != nil {
			return err.Error()
		}
		return ""
	}
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	t.Setenv(bearerEnv, "")
	for _, connect := range []string{"public", "tailscale", "cloudflare"} {
		if text := refuse(connect, "", false); text != "" {
			t.Errorf("%s without a token: %s", connect, text)
		}
		if text := refuse(connect, random, false); !strings.Contains(text, "--allow-bearer-without-login") || !strings.Contains(text, "without pairing") || strings.Contains(text, random) {
			t.Errorf("%s with the flag: %q", connect, text)
		}
		if text := refuse(connect, random, true); text != "" {
			t.Errorf("%s with the owner's permission: %s", connect, text)
		}
		// "auto" is replaced only by init and config set. Here it would be the token.
		if text := refuse(connect, "auto", true); !strings.Contains(text, "shorter") {
			t.Errorf("%s with the token \"auto\": %q", connect, text)
		}
	}
	if text := refuse("local", random, false); text != "" {
		t.Errorf("local mode: %s", text)
	}
	t.Setenv(bearerEnv, random)
	if text := refuse("public", "", false); !strings.Contains(text, "unset "+bearerEnv) {
		t.Errorf("from the environment: %q", text)
	}
	t.Setenv(bearerEnv, "")
	if _, err := tunnel.SaveCloudflareSettings(tunnel.CloudflareSettings{Protocol: "http2", BearerToken: random}); err != nil {
		t.Fatal(err)
	}
	if text := refuse("tailscale", "", false); !strings.Contains(text, "config set bearer-token=") {
		t.Errorf("from the settings: %q", text)
	}
	// The whole command, with a tunnel program that must not run.
	mark := filepath.Join(t.TempDir(), "tunnel-started")
	program := filepath.Join(t.TempDir(), "cloudflared")
	if err := os.WriteFile(program, []byte("#!/bin/sh\ntouch "+mark+"\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GEMFINGERS_CLOUDFLARED", program)
	cfg := config.Config{Connect: "cloudflare", ListenPort: 1, HoldMs: config.DefaultHold, Language: "en", Workspace: t.TempDir()}
	if code := serveConfig(cfg, "", false, false, false, nil, serveTunnelOpts{}); code != 1 {
		t.Errorf("serve ended with %d", code)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("the tunnel started before the check")
	}
}

func TestRevokeWorksWithoutAServer(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMFINGERS_HOME", home)
	t.Setenv(bearerEnv, "")
	state := `{"clients":{"c1":{"client_id":"c1","client_name":"Gemini","pinned_redirect_uri":"https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp"}},
		"grants":{"g1":{"client_id":"c1","refresh":"00","created_at":4000000000,"expires_at":4000000100,"access":{}}}}`
	if err := os.WriteFile(filepath.Join(home, "oauth.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := tunnel.SaveCloudflareSettings(tunnel.CloudflareSettings{Protocol: "http2", BearerToken: "gh_0123456789abcdef0123456789"}); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := runConnections(&out, &errOut); code != 0 || !strings.Contains(out.String(), "c1") || !strings.Contains(out.String(), "last used never") {
		t.Fatalf("connections: %d %s%s", code, out.String(), errOut.String())
	}
	out.Reset()
	if code := runRevoke(&out, &errOut); code != 0 || !strings.Contains(out.String(), "(1)") || !strings.Contains(out.String(), "static Bearer token is deleted") {
		t.Fatalf("revoke: %d %s%s", code, out.String(), errOut.String())
	}
	if left := oauth.New("", "", oauth.DefaultPath(), nil).Connected(); len(left) != 0 {
		t.Fatalf("still connected: %v", left)
	}
	if settings, err := tunnel.LoadCloudflareSettings(); err != nil || settings.BearerToken != "" || settings.Protocol != "http2" {
		t.Fatalf("settings: %+v %v", settings, err)
	}
	// Without a server, pair can only say what to do.
	errOut.Reset()
	if code := runPair(nil, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "gemfingers serve") {
		t.Fatalf("pair: %d %s", code, errOut.String())
	}
}

// The owner copies the code from his browser. A line with a mistake must not open
// the server for a new app.
func TestPairInTheTerminal(t *testing.T) {
	newHome(t)
	if err := instance.Record(config.Config{Connect: "tailscale", ListenPort: 22999}); err != nil {
		t.Fatal(err)
	}
	asked := ""
	stop, err := instance.ServeControl(func(command string, args url.Values) (string, error) {
		asked = command + " " + args.Encode()
		return "the answer", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	for line, want := range map[string]string{
		"":                              "pair redirect=",
		"--auto":                        "pair auto=1&redirect=",
		"--redirect https://a.example/": "pair redirect=https%3A%2F%2Fa.example%2F",
		"--approve ABCD EFGH":           "pair-approve code=ABCD+EFGH",
		"--approve=abcd-efgh":           "pair-approve code=abcd-efgh",
		"--deny ABCD EFGH":              "pair-deny code=ABCD+EFGH",
		"--approve":                     "",
		"--approve=":                    "",
		"--deny=":                       "",
		"--approve= ABCD":               "",
		"--approve ABCD --deny EFGH":    "",
		"--auto --approve ABCDEFGH":     "",
		"--approve ABCDEFGH --redirect=https://a.example/": "",
		"approve ABCD EFGH":     "",
		"ABCD EFGH":             "",
		"--auto ABCD EFGH":      "",
		"--approve ABCD --help": "",
	} {
		var out, errOut bytes.Buffer
		asked = ""
		code := runPair(strings.Fields(line), &out, &errOut)
		if asked != want {
			t.Errorf("%q asks the server for %q, want %q", line, asked, want)
		}
		switch help := strings.HasSuffix(line, "--help"); {
		case want != "" && (code != 0 || !strings.Contains(out.String(), "the answer")), help && code != 0, !help && want == "" && code != 2:
			t.Errorf("%q gives %d\n%s%s", line, code, out.String(), errOut.String())
		case want == "" && !strings.Contains(errOut.String(), "gemfingers pair"):
			t.Errorf("%q says nothing about the command:\n%s", line, errOut.String())
		}
	}
}
