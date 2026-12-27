package oauth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

const day = 24 * time.Hour

func TestCallbackForms(t *testing.T) {
	const host = "https://oauth-redirect.googleusercontent.com"
	for address, want := range map[string]bool{
		host + "/r/user_bound_custom-mcp-0a1b2c":                                       true,
		host + "/a/user_bound_custom-mcp-0a1b2c":                                       true,
		"https://oauth-redirect-sandbox.googleusercontent.com/r/user_bound_custom-mcp": true,
		"https://oauth-redirect-test.googleusercontent.com/a/x1":                       true,

		"": false,
		// Every Google developer has an address of this form.
		host + "/r/project-of-somebody-else":                            false,
		host + "/":                                                      false,
		host + "/other":                                                 false,
		host + "/r/user_bound_custom-mcp/../x":                          false,
		host + "/r/user_bound_custom-mcp?next=x":                        false,
		host + "/r/user_bound_custom-mcp#x":                             false,
		host + "/r/user_bound_custom-mcp\nx":                            false,
		host + "/a/..":                                                  false,
		host + ":444/r/user_bound_custom-mcp":                           false,
		"http://oauth-redirect.googleusercontent.com/a/x":               false,
		"https://x@oauth-redirect.googleusercontent.com/a/x":            false,
		"https://oauth-redirect-evil.googleusercontent.com/a/x":         false,
		"https://oauth-redirect.googleusercontent.com.evil.example/a/x": false,
		"https://gemini.google.com/callback":                            false,
		"http://127.0.0.1:6666/cb":                                      false,
		"http://localhost:6666/cb":                                      false,
		host + "/a/" + strings.Repeat("x", maxRedirectBytes):            false,
	} {
		if RedirectAllowed(address) != want {
			t.Errorf("%.90q allowed: %v", address, !want)
		}
	}
}

func TestRegistrationNeedsACallback(t *testing.T) {
	l := newLab(t)
	openAuto(t, l.p)
	for name, body := range map[string]string{
		"none":     `{"client_name":"Gemini"}`,
		"empty":    `{"client_name":"Gemini","redirect_uris":[]}`,
		"loopback": `{"client_name":"Gemini","redirect_uris":["http://127.0.0.1:6666/cb"]}`,
		"other":    `{"client_name":"Gemini","redirect_uris":["https://oauth-redirect.googleusercontent.com/r/somebody"]}`,
	} {
		if rec := post(l.mux, "/register", "application/json", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	// Older versions stored clients without any address.
	l.p.clients["old"] = Client{ID: "old", AuthMethod: "none"}
	if rec := l.authorize(app{"old", "", redirectURI}, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("a client without an address skips the check: %d", rec.Code)
	}
	if rec := l.authorize(app{"old", "", ""}, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("a request without an address: %d", rec.Code)
	}
}

func TestSixCallbacksPinTheApprovedOne(t *testing.T) {
	l := newLab(t)
	openAuto(t, l.p)
	var six []string
	for _, host := range []string{"", "-sandbox", "-test"} {
		for _, form := range []string{"r", "a"} {
			six = append(six, "https://oauth-redirect"+host+".googleusercontent.com/"+form+"/user_bound_custom-mcp-77")
		}
	}
	register := func(addresses []string) (app, []any) {
		body, _ := json.Marshal(map[string]any{"client_name": "Gemini", "redirect_uris": addresses})
		rec := post(l.mux, "/register", "application/json", string(body))
		var doc map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || rec.Code != http.StatusCreated {
			t.Fatalf("register %d %s", rec.Code, rec.Body)
		}
		id, _ := doc["client_id"].(string)
		secret, _ := doc["client_secret"].(string)
		kept, _ := doc["redirect_uris"].([]any)
		return app{id, secret, addresses[2]}, kept
	}
	// One address of a new form must not stop the others.
	if _, kept := register(append(six[:5:5], "https://oauth-redirect.googleusercontent.com/new/x")); len(kept) != 5 {
		t.Fatalf("kept %v", kept)
	}
	a, kept := register(six)
	if len(kept) != 6 {
		t.Fatalf("kept %v", kept)
	}
	l.connect(a)
	openAuto(t, l.p)
	for i, address := range six {
		rec := l.authorize(app{a.id, a.secret, address}, nil)
		if (rec.Code == http.StatusFound) != (i == 2) {
			t.Errorf("%s after the approval of %s: %d", address, a.callback, rec.Code)
		}
	}
}

func TestRefusedCallbackIsQuotedAndLimited(t *testing.T) {
	l := newLab(t)
	a := l.pair()
	a.callback = "https://evil.example/\x1b[2J\n" + strings.Repeat("x", 5000)
	for range 20 {
		l.authorize(a, nil)
	}
	n := linesWith(*l.lines, "evil.example")
	if n == 0 || n > 4 {
		t.Fatalf("%d lines for 20 refused requests", n)
	}
	for _, line := range *l.lines {
		if strings.ContainsAny(line, "\x1b\n") || len(line) > 1000 {
			t.Fatalf("unsafe line: %.200q", line)
		}
	}
}

func TestRefreshReturnsTheSameToken(t *testing.T) {
	l := newLab(t)
	a := l.pair()
	first := l.connect(a)
	seen := map[string]bool{first.AccessToken: true}
	for i := range 5 {
		l.clock.t = l.clock.t.Add(time.Hour)
		status, next, body := l.refresh(a, first.RefreshToken)
		if status != http.StatusOK || next.RefreshToken != first.RefreshToken || seen[next.AccessToken] {
			t.Fatalf("refresh %d: %d, same refresh token %v, %s", i, status, next.RefreshToken == first.RefreshToken, body)
		}
		seen[next.AccessToken] = true
		if i == 2 {
			l.restart() // Only the hash is on disk, and the client sends the token.
		}
	}
	if strings.Contains(l.disk(), first.RefreshToken) || !strings.Contains(l.disk(), tokenHash(first.RefreshToken)) {
		t.Fatal("the refresh token must be on disk as a hash only")
	}
	// It is bound to its client.
	openAuto(t, l.p)
	other, err := l.p.Register(Client{Name: "Other", AuthMethod: "none", Redirects: []string{redirectURI}})
	if err != nil {
		t.Fatal(err)
	}
	if status, _, _ := l.refresh(app{other.ID, "", ""}, first.RefreshToken); status != http.StatusBadRequest {
		t.Fatalf("another client used the token: %d", status)
	}
	// Part of it, or the ID of the connection alone, is worth nothing.
	id, _, _ := strings.Cut(first.RefreshToken, ".")
	if status, _, _ := l.refresh(a, id+".x"); status != http.StatusBadRequest {
		t.Fatalf("half a token: %d", status)
	}
}

func TestConnectionEndsWithoutUseAndAfterTheLongestTime(t *testing.T) {
	l := newLab(t)
	a := l.pair()
	first := l.connect(a)
	start := l.clock.t
	for l.clock.t.Sub(start) < 150*day {
		l.clock.t = l.clock.t.Add(29 * day)
		if status, _, body := l.refresh(a, first.RefreshToken); status != http.StatusOK {
			t.Fatalf("after %v: %d %s", l.clock.t.Sub(start), status, body)
		}
	}
	// 174 days. The new access token must not live longer than the connection.
	l.clock.t = start.Add(grantTTL*time.Second - 10*time.Minute)
	status, last, _ := l.refresh(a, first.RefreshToken)
	if status != http.StatusOK || last.ExpiresIn > 600 {
		t.Fatalf("shortly before the end: %d, expires_in %d", status, last.ExpiresIn)
	}
	l.clock.t = start.Add(grantTTL*time.Second + time.Second)
	if l.p.ValidAccess(last.AccessToken) {
		t.Fatal("an access token works after the longest time")
	}
	if status, _, body := l.refresh(a, first.RefreshToken); status != http.StatusBadRequest || !strings.Contains(body, "gemfingers pair") {
		t.Fatalf("a refresh after the longest time: %d %s", status, body)
	}

	// The app keeps its ID and secret and connects again. Then it is not used.
	l.pair()
	again := l.connect(a)
	l.clock.t = l.clock.t.Add(refreshTTL*time.Second + time.Second)
	if status, _, _ := l.refresh(a, again.RefreshToken); status != http.StatusBadRequest {
		t.Fatalf("a refresh after 30 days without use: %d", status)
	}
}

// A file from before this version has no start. The longest time must not begin
// again at each start of the server.
func TestLongestTimeSurvivesRestarts(t *testing.T) {
	l := newLab(t)
	body := `{"clients":{"c":{"client_id":"c","redirect_uris":["` + redirectURI + `"]}},
		"grants":{"g":{"client_id":"c","scopes":["old"],"refresh":"` + tokenHash("g.x") + `","previous":"x","expires_at":4102444800,"access":{}}}}`
	if err := os.WriteFile(l.path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	l.restart()
	end := l.p.grants["g"].CreatedAt + grantTTL
	time.Sleep(1100 * time.Millisecond) // load uses the real clock.
	l.restart()
	if got := l.p.grants["g"]; got.CreatedAt+grantTTL != end || got.ExpiresAt > end {
		t.Fatalf("the end moved from %d to %d", end, got.CreatedAt+grantTTL)
	}
	if status, issued, body := l.refresh(app{"c", "", ""}, "g.x"); status != http.StatusOK || issued.Scope != scope {
		t.Fatalf("a connection of an older version: %d %s", status, body)
	}
}

func TestLastUseIsShownAndNotWrittenEachTime(t *testing.T) {
	l := newLab(t)
	a := l.pair()
	issued := l.connect(a)
	before := l.disk()
	l.clock.t = l.clock.t.Add(30 * time.Minute)
	for range 50 {
		l.p.ValidAccess(issued.AccessToken)
	}
	if l.disk() != before {
		t.Fatal("a request wrote the file")
	}
	want := l.clock.t.Format("2006-01-02 15:04")
	if got := l.p.Connected(); len(got) != 1 || got[0].Used.Unix() != l.clock.t.Unix() || !strings.Contains(got[0].String(), "last used "+want) {
		t.Fatalf("last use: %v, want %s", got, want)
	}
	l.p.Save() // The server stops.
	l.restart()
	if got := l.p.Connected(); len(got) != 1 || got[0].Used.Unix() != l.clock.t.Unix() {
		t.Fatalf("last use after a restart: %v", got)
	}
}

// postTo sends a form with the ID and secret of an app in the header.
func postTo(l *lab, path string, form url.Values, a app) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(a.id, a.secret)
	rec := httptest.NewRecorder()
	l.mux.ServeHTTP(rec, req)
	return rec
}

func TestRevokeEndsTheWholeConnection(t *testing.T) {
	for name, pick := range map[string]func(old, new Issued) string{
		"refresh token": func(old, _ Issued) string { return old.RefreshToken },
		"newest access": func(_, new Issued) string { return new.AccessToken },
		"older access":  func(old, _ Issued) string { return old.AccessToken },
	} {
		t.Run(name, func(t *testing.T) {
			l := newLab(t)
			if l.metadata()["revocation_endpoint"] != "https://space.example/revoke" {
				t.Fatal("revocation_endpoint is not in the metadata")
			}
			a := l.pair()
			old := l.connect(a)
			_, new, _ := l.refresh(a, old.RefreshToken)
			rec := postTo(l, "/revoke", url.Values{"token": {pick(old, new)}}, a)
			if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
				t.Fatalf("revoke %d %s", rec.Code, rec.Body)
			}
			if l.p.ValidAccess(old.AccessToken) || l.p.ValidAccess(new.AccessToken) {
				t.Error("an access token still works")
			}
			if status, _, _ := l.refresh(a, old.RefreshToken); status != http.StatusBadRequest {
				t.Errorf("the refresh token still works: %d", status)
			}
			l.restart()
			if len(l.p.Connected()) != 0 {
				t.Error("the connection came back after a restart")
			}
			// The owner can connect the same app again.
			l.pair()
			l.connect(a)
		})
	}
}

func TestRevokeTellsAStrangerNothing(t *testing.T) {
	l := newLab(t)
	a := l.pair()
	issued := l.connect(a)
	stranger := app{"stranger", "guess", ""}
	thief := app{a.id, "guess", ""}
	openAuto(t, l.p)
	other, err := l.p.Register(Client{Name: "Other", AuthMethod: "none", Redirects: []string{redirectURI}})
	if err != nil {
		t.Fatal(err)
	}
	for name, who := range map[string]app{"unknown client": stranger, "wrong secret": thief, "another client": {other.ID, "", ""}} {
		real := postTo(l, "/revoke", url.Values{"token": {issued.RefreshToken}}, who)
		fake := postTo(l, "/revoke", url.Values{"token": {"no-such-token"}}, who)
		if real.Code != fake.Code || real.Body.String() != fake.Body.String() {
			t.Errorf("%s: %d %s for a real token, %d %s for a wrong one", name, real.Code, real.Body, fake.Code, fake.Body)
		}
	}
	// The ID of the connection is the first part of the token and not a secret.
	id, _, _ := strings.Cut(issued.RefreshToken, ".")
	if rec := post(l.mux, "/revoke", "application/x-www-form-urlencoded", "token="+id+".x"); rec.Code != http.StatusOK {
		t.Errorf("a wrong token without a client: %d", rec.Code)
	}
	if !l.p.ValidAccess(issued.AccessToken) {
		t.Fatal("a stranger ended the connection")
	}
	// The token itself is a proof, for a client that sends nothing else.
	post(l.mux, "/revoke", "application/x-www-form-urlencoded", "token="+issued.RefreshToken)
	if l.p.ValidAccess(issued.AccessToken) {
		t.Fatal("the token alone did not end the connection")
	}
}

func TestRevokeAllEndsEverything(t *testing.T) {
	l := newLab(t)
	a := l.pair()
	issued := l.connect(a)
	next := l.pair()
	code := l.approve(next, nil)
	called := false
	l.p.OnRevokeAll = func() string { called = true; return "static token deleted" }
	l.p.OnEnd = func(string) {
		if !called {
			t.Error("programs were stopped while the static token could still start new ones")
		}
	}
	text, err := l.p.RevokeAll()
	if err != nil || !called || !strings.Contains(text, "(1)") || !strings.Contains(text, "static token deleted") {
		t.Fatalf("%v %q", err, text)
	}
	if status, _, _ := l.token(next, tokenBody(code, "")); status == http.StatusOK {
		t.Error("an open code still works")
	}
	if _, open := l.p.PairingOpen(); open || l.p.ValidAccess(issued.AccessToken) {
		t.Error("pairing or a token survived")
	}
	l.restart()
	if len(l.p.clients)+len(l.p.grants) != 0 {
		t.Errorf("after a restart: %d clients, %d connections", len(l.p.clients), len(l.p.grants))
	}
}

// When the disk is full, the old connections would come back at the next start.
func TestRevokeAllSaysWhenItCannotWrite(t *testing.T) {
	l := newLab(t)
	l.connect(l.pair())
	if err := os.Mkdir(l.path+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := l.p.RevokeAll(); err == nil || !strings.Contains(err.Error(), l.path) {
		t.Fatalf("error: %v", err)
	}
}

func TestOneScopeWhateverIsAsked(t *testing.T) {
	l := newLab(t)
	if got, _ := json.Marshal(l.metadata()["scopes_supported"]); string(got) != `["gemfingers"]` {
		t.Fatalf("scopes in the metadata: %s", got)
	}
	a := l.pair()
	code := l.approve(a, func(q url.Values) { q.Set("scope", "openid admin "+strings.Repeat("x ", 5000)) })
	form := tokenBody(code, "")
	form.Set("scope", "admin")
	status, issued, body := l.token(a, form)
	if status != http.StatusOK || issued.Scope != "gemfingers" {
		t.Fatalf("token %d %s", status, body)
	}
	status, issued, body = l.token(a, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {issued.RefreshToken}, "scope": {"admin"}})
	if status != http.StatusOK || issued.Scope != "gemfingers" {
		t.Fatalf("refresh %d %s", status, body)
	}
}

func TestPKCE(t *testing.T) {
	l := newLab(t)
	without := func(q url.Values) { q.Del("code_challenge"); q.Del("code_challenge_method") }
	openAuto(t, l.p)
	public, err := l.p.Register(Client{Name: "Public", AuthMethod: "none", Redirects: []string{redirectURI}})
	if err != nil {
		t.Fatal(err)
	}
	if rec := l.authorize(app{public.ID, "", redirectURI}, without); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "S256") {
		t.Fatalf("no secret and no challenge: %d %s", rec.Code, rec.Body)
	}
	a := l.pair()
	if rec := l.authorize(a, func(q url.Values) { q.Set("code_challenge_method", "plain") }); rec.Code != http.StatusBadRequest {
		t.Fatalf("plain: %d", rec.Code)
	}
	// Somebody removed the challenge on the way, and the client still sends its verifier.
	if status, _, _ := l.token(a, tokenBody(l.approve(a, without), "")); status != http.StatusBadRequest {
		t.Fatalf("a verifier without a challenge: %d", status)
	}
	code := l.approve(a, without)
	form := tokenBody(code, "")
	form.Del("code_verifier")
	if status, _, body := l.token(a, form); status != http.StatusOK {
		t.Fatalf("a client with a secret and no PKCE: %d %s", status, body)
	}
	if n := linesWith(*l.lines, "without PKCE"); n != 1 {
		t.Fatalf("the owner is told %d times", n)
	}
}

func TestTokenNeedsTheCallbackOfTheRequest(t *testing.T) {
	l := newLab(t)
	a := l.pair()
	for name, change := range map[string]func(url.Values){
		"missing": func(q url.Values) { q.Del("redirect_uri") },
		"other":   func(q url.Values) { q.Set("redirect_uri", redirectURI+"-2") },
	} {
		code := l.approve(a, nil)
		form := tokenBody(code, "")
		change(form)
		if status, _, body := l.token(a, form); status != http.StatusBadRequest || !strings.Contains(body, "redirect_uri") {
			t.Errorf("%s: %d %s", name, status, body)
		}
		if status, _, _ := l.token(a, tokenBody(code, "")); status == http.StatusOK {
			t.Errorf("%s: the code works a second time", name)
		}
	}
}

// The server moved to another address. A token for the old one must not work,
// or a token could be used at a server that it was not made for.
func TestTokenWorksOnlyForItsResource(t *testing.T) {
	l := newLab(t)
	if rec := l.authorize(l.pair(), func(q url.Values) { q.Set("resource", "https://other.example/mcp") }); rec.Code != http.StatusBadRequest {
		t.Fatalf("a request for another server: %d", rec.Code)
	}
	a := l.pair()
	issued := l.connect(a) // The request names no resource, so it is this server.
	moved := New("owner-password-ok", "https://moved.example", l.path, []string{"https://moved.example/mcp"})
	if moved.ValidAccess(issued.AccessToken) {
		t.Error("the access token works at another address")
	}
	if _, err := moved.ExchangeRefresh(a.id, issued.RefreshToken); err == nil {
		t.Error("the refresh token works at another address")
	}
	l.restart()
	if !l.p.ValidAccess(issued.AccessToken) {
		t.Error("the token stopped working at its own address")
	}
}

func TestStepsAreShownOnce(t *testing.T) {
	l := newLab(t)
	l.metadata()
	if len(*l.lines) != 0 {
		t.Fatalf("lines without a pairing: %q", *l.lines)
	}
	a := l.pair()
	for range 3 {
		l.metadata()
		l.get("/.well-known/oauth-protected-resource/mcp", nil)
		l.authorize(a, nil)
	}
	issued := l.connect(a)
	for range 3 {
		l.p.Reached(issued.AccessToken, "step.initialize")
		l.p.Reached(issued.AccessToken, "step.tool")
		l.p.Reached("not-a-token", "step.tool")
	}
	var steps []string
	for _, line := range *l.lines {
		if _, rest, ok := strings.Cut(line, "Step "); ok {
			steps = append(steps, rest[:1])
		}
	}
	if got := strings.Join(steps, ""); got != "123456" {
		t.Fatalf("steps %s:\n%s", got, strings.Join(*l.lines, "\n"))
	}
	l.restart()
	l.p.Reached(issued.AccessToken, "step.initialize")
	if n := linesWith(*l.lines, "Step 5"); n != 1 {
		t.Fatalf("the step shows again after a restart: %d", n)
	}
}

func TestApprovalPageHelpsTheOwnerDecide(t *testing.T) {
	l := newLab(t)
	a := l.pair()
	rec := l.authorize(a, nil)
	page := l.get("/oauth/approve", url.Values{"txn": {mustQuery(rec.Header().Get("Location"), "txn")}})
	for _, want := range []string{
		redirectURI, "no address is set for this client yet", l.clock.t.Format("15:04:05"), a.id,
		"Did you press Connect in Gemini in the last few minutes? If not, close this page.",
	} {
		if !strings.Contains(page.Body.String(), want) {
			t.Errorf("the page does not say %q:\n%s", want, page.Body)
		}
	}
	// Browsers apply form-action to every redirect after the form. Google answers
	// the first one with a second, so form-action would stop the login.
	for _, rec := range []string{page.Header().Get("Content-Security-Policy"), l.get("/oauth/approve", nil).Header().Get("Content-Security-Policy")} {
		if rec == "" || strings.Contains(rec, "form-action") {
			t.Errorf("Content-Security-Policy: %q", rec)
		}
	}
}
