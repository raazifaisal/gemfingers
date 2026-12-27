package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/instance"
)

// queryOf is one value in the query of an address.
func queryOf(address, key string) string {
	_, query, _ := strings.Cut(address, "?")
	values, _ := url.ParseQuery(query)
	return values.Get(key)
}

// The panel shows an app that registered itself and approves it. The page of the
// app then goes on, and the app can use the tools.
func TestTheOwnerApprovesAnAppOverTheControlChannel(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	t.Setenv("GEMFINGERS_REQUEST_LOG", "")
	const callback = "https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp-1"
	handler := serveOn(t, Options{Connect: "public", PublicBase: "https://space.example", OwnerToken: "owner-password-ok"})
	var cookies []*http.Cookie
	send := func(method, path, kind, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "https://space.example"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", kind)
		for _, cookie := range cookies {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		cookies = append(cookies, w.Result().Cookies()...)
		return w
	}
	const register = `{"client_name":"Gemini \u003cb\u003e","token_endpoint_auth_method":"none","redirect_uris":["` + callback + `"]}`
	if w := send(http.MethodPost, "/register", "application/json", register); w.Code != http.StatusForbidden {
		t.Fatalf("a registration before the owner opens it: %d", w.Code)
	}
	if s, _ := askState(t); s.Auto || s.Approved || !s.Pairing.IsZero() || s.Asking != nil {
		t.Fatalf("the state at the start: %+v", s)
	}
	if _, err := instance.Control("pair", url.Values{"auto": {"1"}}); err != nil {
		t.Fatal(err)
	}
	if s, _ := askState(t); !s.Auto || time.Until(s.Pairing) < 14*time.Minute {
		t.Fatalf("the state after pair: %+v", s)
	}
	ask := func() (page string, one instance.Asking) {
		t.Helper()
		var app struct {
			ID string `json:"client_id"`
		}
		if w := send(http.MethodPost, "/register", "application/json", register); w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &app) != nil {
			t.Fatalf("register: %d %s", w.Code, w.Body)
		}
		w := send(http.MethodGet, "/authorize?"+url.Values{"response_type": {"code"}, "client_id": {app.ID}, "redirect_uri": {callback}, "state": {"the-state-of-gemini"}, "code_challenge": {"the-challenge"}, "code_challenge_method": {"S256"}}.Encode(), "", "")
		page = strings.TrimPrefix(w.Header().Get("Location"), "https://space.example")
		s, text := askState(t)
		if len(s.Asking) != 1 {
			t.Fatalf("after authorize: %d %s", w.Code, text)
		}
		txn := queryOf(page, "txn")
		for _, no := range []string{txn, cookies[len(cookies)-1].Value, "the-state-of-gemini", "the-challenge"} {
			if no == "" || strings.Contains(text, no) {
				t.Errorf("%q is in the state: %s", no, text)
			}
		}
		return page, s.Asking[0]
	}

	page, one := ask()
	if len(one.Code) != 9 || one.Name != "Gemini <b>" || one.Host != "oauth-redirect.googleusercontent.com" || time.Since(one.Since) > time.Minute {
		t.Errorf("the request: %+v", one)
	}
	if text, err := instance.Control("connections", nil); err != nil || !strings.Contains(text, "gemfingers pair --approve "+one.Code) {
		t.Errorf("connections: %q %v", text, err)
	}
	if _, err := instance.Control("pair-approve", url.Values{"id": {one.ID}, "code": {"AAAA AAAA"}}); err == nil || !strings.Contains(err.Error(), "another request") {
		t.Errorf("a wrong code: %v", err)
	}
	if text, err := instance.Control("pair-deny", url.Values{"id": {one.ID}, "code": {one.Code}}); err != nil || !strings.Contains(text, "Denied") {
		t.Errorf("deny: %q %v", text, err)
	}
	if s, _ := askState(t); s.Asking != nil || s.Pairing.IsZero() || s.Approved {
		t.Errorf("after a denial: %+v", s)
	}

	page, one = ask()
	for range 5 {
		if w := send(http.MethodGet, page+"&news=1", "", ""); w.Code != http.StatusNoContent {
			t.Fatalf("news: %d", w.Code)
		}
	}
	if text, err := instance.Control("pair-approve", url.Values{"code": {strings.ToLower(one.Code)}}); err != nil || !strings.Contains(text, "Approved") {
		t.Fatalf("approve: %q %v", text, err)
	}
	if s, _ := askState(t); s.Asking != nil || !s.Pairing.IsZero() || s.Auto || !s.Approved {
		t.Errorf("after the approval: %+v", s)
	}
	target := send(http.MethodGet, page, "", "").Header().Get("Location")
	if !strings.HasPrefix(target, callback+"?") || queryOf(target, "state") != "the-state-of-gemini" {
		t.Fatalf("the page leads to %q", target)
	}
	raw, _ := os.ReadFile(filepath.Join(config.Dir(), "requests.log"))
	if log := string(raw); strings.Count(log, "/oauth/approve -> 303") != 1 || strings.Contains(log, "204") || strings.Contains(log, queryOf(target, "code")) {
		t.Errorf("the request log:\n%s", log)
	}

	// The panel gets the ID and the secret as values, for its own text.
	text, err := instance.Control("pair", url.Values{"json": {"1"}})
	var keys instance.Keys
	if err != nil || json.Unmarshal([]byte(text), &keys) != nil || len(keys.ID) < 20 || len(keys.Secret) < 40 {
		t.Errorf("pair for the panel: %q %v", text, err)
	}
	if s, _ := askState(t); s.Auto || s.Approved || s.Pairing.IsZero() {
		t.Errorf("after pair with an ID and a secret: %+v", s)
	}
	text, err = instance.Control("pair", url.Values{"json": {"1"}, "auto": {"1"}})
	if s, _ := askState(t); err != nil || text != `{"id":"","secret":""}` || !s.Auto || s.Pairing.IsZero() {
		t.Errorf("pair with the address for the panel: %q %v %+v", text, err, s)
	}
}
