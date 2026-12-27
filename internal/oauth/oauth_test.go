package oauth

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRedirectAndApproval(t *testing.T) {
	if !RedirectAllowed("https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp") {
		t.Fatal("google redirect")
	}
	if RedirectAllowed("https://evil.example/callback") || RedirectAllowed("javascript://localhost/%0aalert(1)") {
		t.Fatal("bad redirect accepted")
	}
	p := New("owner-password-ok", "https://space.example", "", []string{"https://space.example/mcp"})
	openAuto(t, p)
	client, err := p.Register(Client{Name: "gemini", Redirects: []string{"https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp"}})
	if err != nil {
		t.Fatal(err)
	}
	pageURL, _, err := p.Authorize(client, redirectURI, "challenge", "https://space.example/mcp", "st")
	if err != nil {
		t.Fatal(err)
	}
	txn := pageURL[len(pageURL)-len(mustQuery(pageURL, "txn"))-4:]
	// parse properly
	parsed, _ := url.Parse(pageURL)
	txn = parsed.Query().Get("txn")
	if !contains(pageOf(p, txn), "gemini") {
		t.Fatal("page missing client")
	}
	if _, err := p.Approve(txn, "nope"); err == nil {
		t.Fatal("wrong password issued a code")
	}
}

func TestApproveIssuesCode(t *testing.T) {
	p := New("owner-password-ok", "https://space.example", "", []string{"https://space.example/mcp"})
	openAuto(t, p)
	client, err := p.Register(Client{Redirects: []string{"https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp"}})
	if err != nil {
		t.Fatal(err)
	}
	pageURL, _, err := p.Authorize(client, redirectURI, "challenge", "https://space.example/mcp", "xyz")
	if err != nil {
		t.Fatal(err)
	}
	parsed, _ := url.Parse(pageURL)
	target, err := p.Approve(parsed.Query().Get("txn"), "owner-password-ok")
	if err != nil {
		t.Fatal(err)
	}
	back, _ := url.Parse(target)
	if back.Query().Get("code") == "" || back.Query().Get("state") != "xyz" {
		t.Fatalf("redirect %s", target)
	}
}

func TestLoadPythonOAuthJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "oauth.json")
	// Realistic Python model_dump: extra client nulls, float expires_at, and one
	// token whose expires_at cannot be decoded. A single Unmarshal of the file
	// into the Go structs fails on the float and would drop every client.
	const fixture = `{
  "clients": {
    "gemini-web": {
      "client_id": "gemini-web",
      "client_name": "Gemini",
      "redirect_uris": [
        "https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp",
        "https://oauth-redirect-sandbox.googleusercontent.com/r/user_bound_custom-mcp"
      ],
      "grant_types": ["authorization_code", "refresh_token"],
      "response_types": ["code"],
      "token_endpoint_auth_method": "none",
      "scope": null,
      "client_secret": null,
      "client_id_issued_at": 1710000000,
      "client_secret_expires_at": null,
      "client_uri": null,
      "logo_uri": null,
      "contacts": null,
      "application_type": "web",
      "issuer": null
    }
  },
  "access_tokens": {
    "access-1": {
      "token": "access-1",
      "client_id": "gemini-web",
      "scopes": ["gemfingers"],
      "expires_at": 4102444800.0,
      "resource": "https://space.example/mcp",
      "subject": "owner"
    }
  },
  "refresh_tokens": {
    "refresh-1": {
      "token": "refresh-1",
      "client_id": "gemini-web",
      "scopes": "gemfingers",
      "expires_at": "4102444800",
      "resource": "https://space.example/mcp"
    },
    "bad-token": {
      "token": "bad-token",
      "client_id": "gemini-web",
      "scopes": ["gemfingers"],
      "expires_at": {"not": "a timestamp"}
    }
  }
}`
	if err := os.WriteFile(path, []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}
	p := New("owner-password-ok", "https://space.example", path, []string{"https://space.example/mcp", "http://127.0.0.1:7676/mcp"})
	client, ok := p.Client("gemini-web")
	if !ok || client.Name != "Gemini" || len(client.Redirects) != 2 {
		t.Fatalf("python client dropped: %+v ok=%v", client, ok)
	}
	if client.AuthMethod != "none" || client.Secret != "" {
		t.Fatalf("public python client %+v", client)
	}
	if !p.ValidAccess("access-1") {
		t.Fatal("float expires_at access token was not loaded")
	}
	p.mu.Lock()
	refresh := p.grantOfLocked("refresh-1")
	bad := p.grantOfLocked("bad-token")
	p.mu.Unlock()
	// The end in the file is in the year 2100. No connection lasts longer than grantTTL.
	if refresh == nil || refresh.ExpiresAt != refresh.CreatedAt+grantTTL || refresh.ClientID != "gemini-web" {
		t.Fatalf("string expires_at refresh token: %+v", refresh)
	}
	if bad != nil {
		t.Fatal("undecodable token should be skipped, not fail the file")
	}
	// The tokens were plain text. After one start the file has only hashes, and
	// the old refresh token still works.
	stored, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(stored), "access-1") || strings.Contains(string(stored), "refresh-1") {
		t.Fatalf("plain tokens are still on disk: %v\n%s", err, stored)
	}
	reloaded := New("owner-password-ok", "https://space.example", path, nil)
	if _, err := reloaded.ExchangeRefresh("gemini-web", "refresh-1"); err != nil {
		t.Fatalf("a token from an older version stopped working: %v", err)
	}

	broken := filepath.Join(dir, "broken-tokens.json")
	const clientsOnly = `{
  "clients": {"keep-me": {"client_id": "keep-me", "client_name": null, "redirect_uris": ["https://gemini.google.com/callback"], "scope": null}},
  "access_tokens": [1, 2, 3],
  "refresh_tokens": "nope"
}`
	if err := os.WriteFile(broken, []byte(clientsOnly), 0o600); err != nil {
		t.Fatal(err)
	}
	again := New("owner-password-ok", "https://space.example", broken, nil)
	if _, ok := again.Client("keep-me"); !ok {
		t.Fatal("invalid token section dropped the clients")
	}
}

func TestLoadPythonConfidentialClient(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "oauth.json")
	const fixture = `{
  "clients": {
    "manual": {
      "client_id": "manual",
      "client_name": "Gemini",
      "redirect_uris": ["https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp"],
      "token_endpoint_auth_method": "client_secret_basic",
      "client_secret": "stored-secret"
    }
  }
}`
	if err := os.WriteFile(path, []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}
	p := New("owner-password-ok", "https://space.example", path, nil)
	client, ok := p.Client("manual")
	if !ok || client.AuthMethod != "client_secret_basic" || client.SecretHash != tokenHash("stored-secret") {
		t.Fatalf("confidential client %+v ok=%v", client, ok)
	}
}

func TestStateRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "oauth.json")
	first := New("owner-password-ok", "https://space.example", path, []string{"https://space.example/mcp"})
	openAuto(t, first)
	client, issued := pairClient(t, first)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("oauth.json mode %o", info.Mode().Perm())
	}
	second := New("owner-password-ok", "https://space.example", path, []string{"https://space.example/mcp"})
	loaded, ok := second.Client(client.ID)
	if !ok || loaded.Name != "Gemini" {
		t.Fatalf("reloaded client %+v", loaded)
	}
	if !second.ValidAccess(issued.AccessToken) {
		t.Fatal("the access token did not survive a restart")
	}
	if _, err := second.ExchangeRefresh(client.ID, issued.RefreshToken); err != nil {
		t.Fatalf("the refresh token did not survive a restart: %v", err)
	}
}

func contains(s, part string) bool {
	return len(s) >= len(part) && (part == "" || (len(s) > 0 && (func() bool { return stringIndex(s, part) >= 0 })()))
}

func stringIndex(s, part string) int {
	for i := 0; i+len(part) <= len(s); i++ {
		if s[i:i+len(part)] == part {
			return i
		}
	}
	return -1
}

func mustQuery(raw, key string) string {
	parsed, _ := url.Parse(raw)
	return parsed.Query().Get(key)
}
