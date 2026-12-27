package oauth

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

const strangerURI = "https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp-666"

// registerApp registers a client over HTTP, as Gemini or a stranger does.
func (l *lab) registerApp(callback string) app {
	l.Helper()
	body, _ := json.Marshal(map[string]any{"client_name": "Gemini", "token_endpoint_auth_method": "none", "redirect_uris": []string{callback}})
	rec := post(l.mux, "/register", "application/json", string(body))
	var answer struct {
		ID string `json:"client_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || rec.Code != http.StatusCreated {
		l.Fatalf("register %d %s", rec.Code, rec.Body)
	}
	return app{answer.ID, "", callback}
}

// An automatic pairing lets strangers in as far as the approval page. None of
// that may be left when the owner uses an ID and a secret afterwards.
func TestStrangerOfAnAutomaticPairingIsOutOfTheNextOne(t *testing.T) {
	l := newLab(t)
	openAuto(t, l.p)
	stranger := l.registerApp(strangerURI)
	rec := l.authorize(stranger, nil)
	if rec.Code != http.StatusFound {
		t.Fatalf("authorize in the automatic pairing: %d %s", rec.Code, rec.Body)
	}
	page := url.Values{"txn": {mustQuery(rec.Header().Get("Location"), "txn")}}

	owner := l.pair()
	for range 40 { // More than the limit for all authorization requests together.
		if rec := l.authorize(stranger, nil); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "gemfingers pair --auto") {
			t.Fatalf("a stranger asked for approval: %d %s", rec.Code, rec.Body)
		}
	}
	if body := l.get("/oauth/approve", page).Body.String(); strings.Contains(body, strangerURI) {
		t.Fatal("the approval page of the stranger is still open")
	}
	l.connect(owner)

	// Another automatic pairing is for everybody again, also for an app that
	// Gemini registered in the first one.
	openAuto(t, l.p)
	l.connect(stranger)
	// Now the owner has approved it, so it may use every pairing.
	l.pair()
	l.connect(stranger)
}

// Older versions stored each registration, also those of strangers.
func TestUnapprovedClientOfAnOlderVersionNeedsAnAutomaticPairing(t *testing.T) {
	l := newLab(t)
	client := func(id string) map[string]any {
		return map[string]any{"client_id": id, "client_name": "Gemini", "redirect_uris": []string{redirectURI}, "token_endpoint_auth_method": "none"}
	}
	l.writeState(map[string]any{
		"clients":        map[string]any{"stranger": client("stranger"), "connected": client("connected")},
		"refresh_tokens": map[string]any{"r": map[string]any{"client_id": "connected", "expires_at": 4102444800}},
	})
	l.pair()
	if rec := l.authorize(app{id: "stranger", callback: redirectURI}, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("a client that nobody approved: %d %s", rec.Code, rec.Body)
	}
	l.connect(app{id: "connected", callback: redirectURI})
}

func (l *lab) writeState(state map[string]any) {
	l.Helper()
	body, _ := json.Marshal(state)
	if err := os.WriteFile(l.path, body, 0o600); err != nil {
		l.Fatal(err)
	}
	l.restart()
}

// A connection of an older version can lack a refresh token. The empty text must
// not count as one.
func TestEmptyRefreshTokenIsRefused(t *testing.T) {
	l := newLab(t)
	l.writeState(map[string]any{
		"clients":       map[string]any{"old": map[string]any{"client_id": "old", "redirect_uris": []string{redirectURI}, "token_endpoint_auth_method": "none"}},
		"access_tokens": map[string]any{"a": map[string]any{"client_id": "old", "expires_at": time.Now().Unix() + 3000}},
	})
	if !l.p.ValidAccess("a") {
		t.Fatal("the access token of the older version does not work")
	}
	if status, _, body := l.refresh(app{id: "old"}, ""); status != http.StatusBadRequest {
		t.Fatalf("tokens without a refresh token: %d %s", status, body)
	}
}

// Two IDs can come from the same second. The newest one is still the newest.
func TestIDsOfTheSameSecondKeepTheirOrder(t *testing.T) {
	l := newLab(t)
	for range 10 {
		older, newer := l.pair(), l.pair()
		text, err := l.p.Pair(false, redirectURI)
		if err != nil || !strings.Contains(text, newer.id) {
			t.Fatalf("the address went to another ID than the newest: %v\n%s", err, text)
		}
		l.connect(older)
		if _, ok := l.p.Client(newer.id); !ok {
			t.Fatal("the use of an ID removed a newer one")
		}
	}
}

func TestClientNameIsPlainText(t *testing.T) {
	p, _, _ := newPairingProvider(t, "")
	for _, name := range []string{"Gemini\u202e", "Gemini\u200b", "Gemini\u2028", "Gemini\u009b2J", "Gemini\n"} {
		if _, err := p.Register(Client{Name: name, Redirects: []string{redirectURI}}); err == nil {
			t.Errorf("accepted %q", name)
		}
	}
	if _, err := p.Register(Client{Name: "Gemini – 双子座", Redirects: []string{redirectURI}}); err != nil {
		t.Error(err)
	}
}

// The server must hear about each end, because commands and streams of the
// client can still run.
func TestOnEndNamesTheClient(t *testing.T) {
	l := newLab(t)
	ended := make(chan string, 10)
	l.p.OnEnd = func(id string) { ended <- id }
	next := func(want string) {
		t.Helper()
		select {
		case id := <-ended:
			if id != want {
				t.Fatalf("ended %q, want %q", id, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no call for %q", want)
		}
	}
	first, second := l.pair(), app{}
	l.connect(first)
	l.clock.t = l.clock.t.Add(time.Second)
	second = l.pair()
	l.connect(second)
	next(first.id) // The new connection took its place.
	l.pair()
	issued := l.exchange(second, l.approve(second, nil))
	if len(ended) != 0 {
		t.Fatal("a client that connects again has not ended")
	}
	l.p.RevokeToken("", issued.RefreshToken)
	next(second.id)
	if err := l.p.Disconnect(second.id); err != nil {
		t.Fatal(err)
	}
	next(second.id)
	if _, err := l.p.RevokeAll(); err != nil {
		t.Fatal(err)
	}
	next("")
	if slices.Contains(*l.lines, "") {
		t.Fatal("an empty line in the terminal")
	}
}
