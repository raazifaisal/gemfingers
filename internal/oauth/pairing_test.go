package oauth

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeClock lets a test move the time of a provider.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func newPairingProvider(t *testing.T, path string) (*Provider, *fakeClock, *[]string) {
	t.Helper()
	p := New("owner-password-ok", "https://space.example", path, []string{"https://space.example/mcp"})
	clock, lines := &fakeClock{time.Now()}, &[]string{}
	p.now = clock.now
	p.Print = func(line string) { *lines = append(*lines, line) }
	openAuto(t, p)
	return p, clock, lines
}

// openAuto lets clients register themselves, as "gemfingers pair --auto" does.
func openAuto(t *testing.T, p *Provider) {
	t.Helper()
	if _, err := p.Pair(true, ""); err != nil {
		t.Fatal(err)
	}
}

// pageOf is the page of a request in a browser that did not make it.
func pageOf(p *Provider, txn string) string {
	return p.page(httptest.NewRequest(http.MethodGet, "/oauth/approve", nil), txn, "").body
}

func askApproval(t *testing.T, p *Provider, client Client) string {
	t.Helper()
	txn, _ := askWithCookie(t, p, client)
	return txn
}

func askWithCookie(t *testing.T, p *Provider, client Client) (txn string, cookie *http.Cookie) {
	t.Helper()
	page, cookie, err := p.Authorize(client, redirectURI, s256("verifier-1"), "", "st")
	if err != nil {
		t.Fatal(err)
	}
	return mustQuery(page, "txn"), cookie
}

func pairClient(t *testing.T, p *Provider) (Client, *Issued) {
	t.Helper()
	client, err := p.Register(Client{Name: "Gemini", AuthMethod: "none", Redirects: []string{redirectURI}})
	if err != nil {
		t.Fatal(err)
	}
	target, err := p.Approve(askApproval(t, p, client), "owner-password-ok")
	if err != nil {
		t.Fatal(err)
	}
	issued, err := p.ExchangeCode(client.ID, mustQuery(target, "code"), "verifier-1", redirectURI)
	if err != nil {
		t.Fatal(err)
	}
	return client, issued
}

func post(handler http.Handler, path, contentType, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	handler.ServeHTTP(rec, req)
	return rec
}

// The monotonic part of a time stands still while the computer sleeps. With it,
// 15 minutes of pairing that start before the night are still open in the morning.
func TestTimeLimitsCountWhileTheComputerSleeps(t *testing.T) {
	p := New("owner-password-ok", "https://space.example", "", nil)
	p.Print = func(string) {}
	openAuto(t, p)
	client, err := p.Register(Client{Name: "Gemini", AuthMethod: "none", Redirects: []string{redirectURI}})
	if err != nil {
		t.Fatal(err)
	}
	txn := askApproval(t, p, client)
	until, _ := p.PairingOpen()
	for name, end := range map[string]time.Time{"now": p.now(), "pairing": until, "approval page": p.pending[txn].Created} {
		if strings.Contains(end.String(), "m=") {
			t.Errorf("%s has a monotonic part: %s", name, end)
		}
	}
}

// Without the monotonic part, a clock that goes back would give more time.
func TestTimeLimitsEndWhenTheClockIsSetBack(t *testing.T) {
	p, clock, _ := newPairingProvider(t, "")
	client, err := p.Register(Client{Name: "Gemini", AuthMethod: "none", Redirects: []string{redirectURI}})
	if err != nil {
		t.Fatal(err)
	}
	txn := askApproval(t, p, client)
	if left := time.Until(p.pairing.awake); left > PairingTime || left < PairingTime-time.Minute || !strings.Contains(p.pairing.awake.String(), "m=") {
		t.Fatalf("the second end is %s, in %s", p.pairing.awake, left)
	}
	clock.t = clock.t.Add(-3 * time.Hour)
	p.pairing.awake = time.Now().Add(-time.Second) // 15 minutes have gone by.
	for range 2 {
		if until, open := p.PairingOpen(); open || p.RegistrationOpen() {
			t.Errorf("at %s, pairing is open until %s", clock.t, until)
		}
		clock.t = clock.t.Add(3*time.Hour + time.Minute) // The old time comes again.
	}
	clock.t = clock.t.Add(-6 * time.Hour)
	if _, err := p.Approve(txn, "owner-password-ok"); err == nil {
		t.Error("an approval page from the time before still works")
	}
	openAuto(t, p)
	if _, open := p.PairingOpen(); !open {
		t.Error("pairing does not open at the new time")
	}
}

func TestPairingClosesAfterOneConnection(t *testing.T) {
	p, clock, lines := newPairingProvider(t, "")
	mux := http.NewServeMux()
	p.Routes(mux, "https://space.example/mcp")
	client, issued := pairClient(t, p)

	const body = `{"client_name":"Other","token_endpoint_auth_method":"none","redirect_uris":["` + redirectURI + `"]}`
	for range 5 {
		rec := post(mux, "/register", "application/json", body)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "gemfingers pair") {
			t.Fatalf("register after pairing closed: %d %s", rec.Code, rec.Body)
		}
	}
	// The browser of the owner gets a page that says what to do.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/authorize?client_id="+client.ID+"&redirect_uri="+url.QueryEscape(redirectURI), nil))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Header().Get("Content-Type"), "text/html") || !strings.Contains(rec.Body.String(), "gemfingers pair") {
		t.Fatalf("authorize after pairing closed: %d %s", rec.Code, rec.Body)
	}
	if refused := linesWith(*lines, "Refused a new connection"); refused != 1 {
		t.Fatalf("%d refusals in the terminal: %q", refused, *lines)
	}
	// The connected client is not affected.
	if !p.ValidAccess(issued.AccessToken) {
		t.Fatal("access token stopped working")
	}
	if _, err := p.ExchangeRefresh(client.ID, issued.RefreshToken); err != nil {
		t.Fatalf("refresh while pairing is closed: %v", err)
	}

	openAuto(t, p)
	if rec := post(mux, "/register", "application/json", body); rec.Code != http.StatusCreated {
		t.Fatalf("register after the owner opened pairing: %d %s", rec.Code, rec.Body)
	}
	clock.t = clock.t.Add(PairingTime + time.Second)
	if rec := post(mux, "/register", "application/json", body); rec.Code != http.StatusForbidden {
		t.Fatalf("register after the pairing time: %d", rec.Code)
	}
}

func linesWith(lines []string, part string) int {
	n := 0
	for _, line := range lines {
		if strings.Contains(line, part) {
			n++
		}
	}
	return n
}

// A start never opens pairing: without a client ID from the owner, an open time
// would help only a stranger.
func TestPairingOpensOnlyWhenTheOwnerOpensIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "oauth.json")
	p := New("owner-password-ok", "https://space.example", path, nil)
	if _, open := p.PairingOpen(); open {
		t.Fatal("the first start opened pairing")
	}
	p, _, _ = newPairingProvider(t, path)
	client, _ := pairClient(t, p)
	again := New("owner-password-ok", "https://space.example", path, nil)
	if _, open := again.PairingOpen(); open {
		t.Fatal("a start with a connected client opened pairing")
	}
	if err := again.Disconnect(client.ID); err != nil || len(again.Connected()) != 0 {
		t.Fatalf("the client is still connected: %v", err)
	}
	if _, open := again.PairingOpen(); open {
		t.Fatal("disconnecting a client opened pairing")
	}
}

func TestApprovedClientMayTryAgainUntilItHasTokens(t *testing.T) {
	p, _, _ := newPairingProvider(t, "")
	client, err := p.Register(Client{Name: "Gemini", Redirects: []string{redirectURI}})
	if err != nil {
		t.Fatal(err)
	}
	other, err := p.Register(Client{Name: "Other", Redirects: []string{redirectURI}})
	if err != nil {
		t.Fatal(err)
	}
	waiting := askApproval(t, p, other)
	if _, err := p.Approve(askApproval(t, p, client), "owner-password-ok"); err != nil {
		t.Fatal(err)
	}
	// One approval closes pairing for everybody else, also for open requests.
	if _, err := p.Approve(waiting, "owner-password-ok"); err == nil {
		t.Fatal("a second client was approved in the same pairing")
	}
	if _, _, err := p.Authorize(other, redirectURI, s256("v"), "", ""); err != errClosed {
		t.Fatalf("another client after the approval: %v", err)
	}
	if _, err := p.Register(Client{Name: "Late", Redirects: []string{redirectURI}}); err != errNoRegister {
		t.Fatalf("a registration after the approval: %v", err)
	}
	// Google never fetched the tokens, and the owner presses "Try again".
	target, err := p.Approve(askApproval(t, p, client), "owner-password-ok")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.ExchangeCode(client.ID, mustQuery(target, "code"), "verifier-1", redirectURI); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.Authorize(client, redirectURI, s256("v"), "", ""); err != errClosed {
		t.Fatalf("the client after it got its tokens: %v", err)
	}
}

func TestRegisterMakesTheClientID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "oauth.json")
	p, _, _ := newPairingProvider(t, path)
	mux := http.NewServeMux()
	p.Routes(mux, "https://space.example/mcp")
	client, issued := pairClient(t, p)
	openAuto(t, p)
	rec := post(mux, "/register", "application/json",
		`{"client_id":"`+client.ID+`","client_name":"Attacker","redirect_uris":["https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp-666"]}`)
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || rec.Code != http.StatusCreated {
		t.Fatalf("register %d %s", rec.Code, rec.Body)
	}
	if doc["client_id"] == client.ID {
		t.Fatal("a registration took over the ID of a connected client")
	}
	if kept, _ := p.Client(client.ID); kept.Name != "Gemini" {
		t.Fatalf("the connected client changed: %+v", kept)
	}
	if _, err := p.ExchangeRefresh(client.ID, issued.RefreshToken); err != nil {
		t.Fatalf("the connected client stopped working: %v", err)
	}
}

func TestNothingIsWrittenBeforeAnApproval(t *testing.T) {
	path := filepath.Join(t.TempDir(), "oauth.json")
	p, _, _ := newPairingProvider(t, path)
	for range 15 {
		client, err := p.Register(Client{Name: "Stranger", Redirects: []string{redirectURI}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Approve(askApproval(t, p, client), "wrong"); err == nil {
			t.Fatal("wrong password accepted")
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("oauth.json exists before an approval: %v", err)
	}
	pairClient(t, p)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "Stranger") {
		t.Fatalf("clients without an approval are on disk:\n%s", data)
	}
}

func TestRegistrationSizeLimits(t *testing.T) {
	p, _, _ := newPairingProvider(t, "")
	long := "https://oauth-redirect.googleusercontent.com/r/" + strings.Repeat("a", maxRedirectBytes)
	for name, client := range map[string]Client{
		"name":      {Name: strings.Repeat("n", maxNameBytes+1), Redirects: []string{redirectURI}},
		"control":   {Name: "Gemini\x1b[2J", Redirects: []string{redirectURI}},
		"redirects": {Redirects: strings.Split(strings.Repeat(redirectURI+" ", maxRedirects)+redirectURI, " ")},
		"redirect":  {Redirects: []string{long}},
	} {
		if _, err := p.Register(client); err == nil {
			t.Errorf("%s: a registration over the limit was accepted", name)
		}
	}
	client, err := p.Register(Client{Name: "Gemini", Redirects: []string{redirectURI}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.Authorize(client, redirectURI, s256("v"), "", strings.Repeat("s", maxFieldBytes+1)); err == nil {
		t.Error("an authorization request over the limit was accepted")
	}
}

// A stranger fills both lists. The newest request always finds a place, and those of
// the owner stay: the one with a code, and the one with an ID from "gemfingers pair".
func TestFullListsDropTheOldest(t *testing.T) {
	p, clock, _ := newPairingProvider(t, "")
	id, _, err := p.PairKeys()
	if err != nil {
		t.Fatal(err)
	}
	openAuto(t, p)
	keys, _ := p.Client(id)
	keysTxn := askApproval(t, p, keys)
	owner, err := p.Register(Client{Name: "Gemini", Redirects: []string{redirectURI}})
	if err != nil {
		t.Fatal(err)
	}
	ownerTxn := askApproval(t, p, owner)
	var txns []string
	flood := func(n int) {
		for range n {
			p.registrations.Return() // The rate limit has its own test.
			p.authorizations.Return()
			client, err := p.Register(Client{Name: "Stranger", Redirects: []string{redirectURI}})
			if err != nil {
				t.Fatal(err)
			}
			clock.t = clock.t.Add(time.Millisecond)
			txns = append(txns, askApproval(t, p, client))
		}
	}
	flood(maxPending - 2)
	if len(p.waiting) != maxWaiting || len(p.pending) != maxPending {
		t.Fatalf("%d waiting, %d pending", len(p.waiting), len(p.pending))
	}
	flood(1)
	// The stranger has the other four codes. The first one without a code goes.
	if p.pending[txns[maxAsking-1]] != nil || p.pending[txns[maxAsking]] == nil || p.pending[txns[0]] == nil || p.pending[txns[len(txns)-1]] == nil {
		t.Error("another request was dropped than the oldest one without a code")
	}
	flood(2 * maxPending)
	if p.pending[ownerTxn] == nil || p.pending[keysTxn] == nil || len(p.pending) != maxPending {
		t.Errorf("after the flood: with a code %v, with an ID %v, %d requests", p.pending[ownerTxn] != nil, p.pending[keysTxn] != nil, len(p.pending))
	}
	late, err := p.Register(Client{Name: "Gemini", Redirects: []string{redirectURI}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Approve(askApproval(t, p, late), "owner-password-ok"); err != nil {
		t.Fatalf("a full list kept the owner out: %v", err)
	}
}

func TestRequestLimitsIgnoreHeaders(t *testing.T) {
	p, _, _ := newPairingProvider(t, "")
	mux := http.NewServeMux()
	p.Routes(mux, "https://space.example/mcp")
	client, err := p.Register(Client{Name: "Gemini", Redirects: []string{redirectURI}})
	if err != nil {
		t.Fatal(err)
	}
	limited := func(method, target, contentType, body string) int {
		n := 0
		for i := range 60 {
			req := httptest.NewRequest(method, target, strings.NewReader(body))
			req.Header.Set("Content-Type", contentType)
			req.Header.Set("CF-Connecting-IP", fmt.Sprintf("203.0.113.%d", i))
			req.Header.Set("X-Forwarded-For", fmt.Sprintf("198.51.100.%d", i))
			req.RemoteAddr = fmt.Sprintf("192.0.2.%d:1000", i)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code == http.StatusTooManyRequests {
				n++
			}
		}
		return n
	}
	q := url.Values{"client_id": {client.ID}, "redirect_uri": {redirectURI}, "code_challenge": {s256("v")}}
	for name, n := range map[string]int{
		"/register":  limited(http.MethodPost, "/register", "application/json", `{"client_name":"x","redirect_uris":["`+redirectURI+`"]}`),
		"/authorize": limited(http.MethodGet, "/authorize?"+q.Encode(), "", ""),
		"/token":     limited(http.MethodPost, "/token", "application/x-www-form-urlencoded", "grant_type=refresh_token&client_id=x&refresh_token=y"),
	} {
		if n < 20 {
			t.Errorf("%s: only %d of 60 requests were limited", name, n)
		}
	}
}

// Garbage at /token must not stop a connected client.
func TestTokenFloodDoesNotStopAConnectedClient(t *testing.T) {
	p, _, _ := newPairingProvider(t, "")
	mux := http.NewServeMux()
	p.Routes(mux, "https://space.example/mcp")
	client, issued := pairClient(t, p)
	bad := url.Values{"grant_type": {"refresh_token"}, "client_id": {client.ID}, "refresh_token": {"garbage"}}
	code := 0
	for range 100 {
		code = post(mux, "/token", "application/x-www-form-urlencoded", bad.Encode()).Code
	}
	if code != http.StatusTooManyRequests {
		t.Fatalf("the flood was not limited: %d", code)
	}
	bad.Set("refresh_token", issued.RefreshToken)
	if rec := post(mux, "/token", "application/x-www-form-urlencoded", bad.Encode()); rec.Code != http.StatusOK {
		t.Fatalf("the connected client got %d %s", rec.Code, rec.Body)
	}
}

func TestWrongPasswordLimitForAllApprovalRequests(t *testing.T) {
	p, _, _ := newPairingProvider(t, "")
	mux := http.NewServeMux()
	p.Routes(mux, "https://space.example/mcp")
	stranger, err := p.Register(Client{Name: "Stranger", Redirects: []string{redirectURI}})
	if err != nil {
		t.Fatal(err)
	}
	try := func(txn string, cookie *http.Cookie, password string) int {
		form := url.Values{"txn": {txn}, "owner_token": {password}}
		r, w := httptest.NewRequest(http.MethodPost, "/oauth/approve", strings.NewReader(form.Encode())), httptest.NewRecorder()
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(cookie)
		mux.ServeHTTP(w, r)
		return w.Code
	}
	checked, limited := 0, 0
	for range 10 {
		txn, cookie := askWithCookie(t, p, stranger)
		for range maxApproveAttempts {
			switch try(txn, cookie, "wrong") {
			case http.StatusUnauthorized:
				checked++
			case http.StatusTooManyRequests:
				limited++
			}
		}
	}
	// One first try for each of the 10 requests, and 10 from the shared budget.
	if checked > 22 || limited < 28 {
		t.Fatalf("%d passwords checked, %d refused", checked, limited)
	}
	// The budget is empty, and the owner still gets in.
	owner, err := p.Register(Client{Name: "Gemini", Redirects: []string{redirectURI}})
	if err != nil {
		t.Fatal(err)
	}
	txn, cookie := askWithCookie(t, p, owner)
	if code := try(txn, cookie, "owner-password-ok"); code != http.StatusSeeOther {
		t.Fatalf("the owner got %d", code)
	}
}

func TestOnlyHashesAreOnDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "oauth.json")
	p, _, _ := newPairingProvider(t, path)
	client, first := pairClient(t, p)
	second, err := p.ExchangeRefresh(client.ID, first.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tokens := range []*Issued{first, second} {
		if strings.Contains(string(data), tokens.AccessToken) || strings.Contains(string(data), tokens.RefreshToken) {
			t.Fatal("a token is on disk as plain text")
		}
	}
	if !strings.Contains(string(data), tokenHash(second.AccessToken)) {
		t.Fatal("the hash of the token is missing")
	}
}

// An attacked older version stored up to 256 clients that nobody approved.
func TestLoadDropsMostUnapprovedClientsOfOlderVersions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "oauth.json")
	clients := map[string]any{"live": map[string]any{"client_id": "live", "redirect_uris": []string{redirectURI}}}
	for i := range 255 {
		clients[fmt.Sprintf("junk-%d", i)] = map[string]any{"client_name": strings.Repeat("x", 60000)}
	}
	body, _ := json.Marshal(map[string]any{
		"clients":        clients,
		"refresh_tokens": map[string]any{"r": map[string]any{"client_id": "live", "expires_at": 4102444800}},
	})
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	p := New("owner-password-ok", "https://space.example", path, nil)
	if _, ok := p.Client("live"); !ok || len(p.clients) > maxClients {
		t.Fatalf("live client kept: %v, %d clients", ok, len(p.clients))
	}
	if info, err := os.Stat(path); err != nil || info.Size() > int64(len(body))/7 {
		t.Fatalf("the file is still %d bytes", info.Size())
	}
}
