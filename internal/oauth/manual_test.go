package oauth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode"
)

const mcpURL = "https://space.example/mcp"

// lab is a server and what Gemini would do with it, over HTTP.
type lab struct {
	*testing.T
	p     *Provider
	mux   *http.ServeMux
	clock *fakeClock
	lines *[]string
	path  string
}

func newLab(t *testing.T) *lab {
	t.Helper()
	l := &lab{T: t, clock: &fakeClock{time.Now()}, lines: &[]string{}, path: filepath.Join(t.TempDir(), "oauth.json")}
	l.restart()
	return l
}

func (l *lab) restart() {
	l.p = New("owner-password-ok", "https://space.example", l.path, []string{mcpURL, "http://127.0.0.1:7676/mcp"})
	l.p.now = l.clock.now
	l.p.Print = func(line string) { *l.lines = append(*l.lines, line) }
	l.mux = http.NewServeMux()
	l.p.Routes(l.mux, mcpURL)
}

// app is one custom app in Gemini, with the ID and secret that the owner typed.
type app struct{ id, secret, callback string }

var pairOutput = regexp.MustCompile(`(?m)^\s*(Client ID|Client secret):\s+(\S+)$`)

// pair runs "gemfingers pair" and reads what it prints.
func (l *lab) pair() app {
	l.Helper()
	text, err := l.p.Pair(false, "")
	if err != nil {
		l.Fatal(err)
	}
	found := pairOutput.FindAllStringSubmatch(text, -1)
	if len(found) != 2 {
		l.Fatalf("the output has no ID and secret:\n%s", text)
	}
	return app{found[0][2], found[1][2], redirectURI}
}

func (l *lab) get(path string, q url.Values) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	l.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path+"?"+q.Encode(), nil))
	return rec
}

func (l *lab) authorize(a app, change func(url.Values)) *httptest.ResponseRecorder {
	q := url.Values{
		"response_type": {"code"}, "client_id": {a.id}, "redirect_uri": {a.callback}, "state": {"st"},
		"code_challenge": {s256("verifier-1")}, "code_challenge_method": {"S256"},
	}
	if change != nil {
		change(q)
	}
	return l.get("/authorize", q)
}

// approve types the password on the page and returns the code.
func (l *lab) approve(a app, change func(url.Values)) string {
	l.Helper()
	rec := l.authorize(a, change)
	if rec.Code != http.StatusFound {
		l.Fatalf("authorize %d %s", rec.Code, rec.Body)
	}
	form := url.Values{"txn": {mustQuery(rec.Header().Get("Location"), "txn")}, "owner_token": {"owner-password-ok"}}
	b := l.browser()
	b.keep(rec)
	rec = b.send(http.MethodPost, "/oauth/approve", form)
	if rec.Code != http.StatusSeeOther {
		l.Fatalf("approve %d %s", rec.Code, rec.Body)
	}
	return mustQuery(rec.Header().Get("Location"), "code")
}

func (l *lab) token(a app, form url.Values) (int, Issued, string) {
	l.Helper()
	rec := postToken(l.T, l.mux, form, a.id, a.secret, true)
	var issued Issued
	_ = json.Unmarshal(rec.Body.Bytes(), &issued)
	return rec.Code, issued, rec.Body.String()
}

func (l *lab) exchange(a app, code string) Issued {
	l.Helper()
	form := tokenBody(code, "")
	form.Set("redirect_uri", a.callback)
	status, issued, body := l.token(a, form)
	if status != http.StatusOK {
		l.Fatalf("token %d %s", status, body)
	}
	return issued
}

func (l *lab) refresh(a app, refresh string) (int, Issued, string) {
	l.Helper()
	return l.token(a, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}})
}

// connect does everything up to the first request to /mcp.
func (l *lab) connect(a app) Issued {
	l.Helper()
	issued := l.exchange(a, l.approve(a, nil))
	if !l.p.ValidAccess(issued.AccessToken) {
		l.Fatal("the new access token does not work")
	}
	return issued
}

func (l *lab) metadata() map[string]any {
	l.Helper()
	var doc map[string]any
	if err := json.Unmarshal(l.get("/.well-known/oauth-authorization-server", nil).Body.Bytes(), &doc); err != nil {
		l.Fatal(err)
	}
	return doc
}

func (l *lab) disk() string {
	data, _ := os.ReadFile(l.path)
	return string(data)
}

func TestManualClientConnects(t *testing.T) {
	l := newLab(t)
	text, err := l.p.Pair(false, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{mcpURL, "https://space.example/authorize", "https://space.example/token"} {
		if !strings.Contains(text, want) {
			t.Errorf("the steps do not name %s:\n%s", want, text)
		}
	}
	a := l.pair()
	if len(a.secret) < 40 {
		t.Fatalf("short secret: %d characters", len(a.secret))
	}
	issued := l.connect(a)
	if strings.Contains(l.disk(), a.secret) || !strings.Contains(l.disk(), tokenHash(a.secret)) {
		t.Fatal("the secret must be on disk as a hash only")
	}
	for _, line := range *l.lines {
		if strings.Contains(line, a.secret) || strings.Contains(line, issued.AccessToken) || strings.Contains(line, issued.RefreshToken) {
			t.Fatalf("a secret is in the terminal: %q", line)
		}
	}
	if _, open := l.p.PairingOpen(); open {
		t.Fatal("pairing stays open after the connection")
	}
}

func TestManualClientAlwaysNeedsItsSecret(t *testing.T) {
	l := newLab(t)
	a := l.pair()
	code := l.approve(a, nil)
	for name, secret := range map[string]string{"none": "", "wrong": "wrong"} {
		if status, _, _ := l.token(app{a.id, secret, a.callback}, tokenBody(code, "")); status != http.StatusUnauthorized {
			t.Errorf("%s secret in the header: %d", name, status)
		}
		form := tokenBody(code, a.id)
		form.Set("client_secret", secret)
		if rec := postToken(t, l.mux, form, "", "", false); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s secret in the form: %d", name, rec.Code)
		}
	}
	// Both documented ways work: this one in the form, the refresh in the header.
	form := tokenBody(code, a.id)
	form.Set("client_secret", a.secret)
	rec := postToken(t, l.mux, form, "", "", false)
	var issued Issued
	if err := json.Unmarshal(rec.Body.Bytes(), &issued); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("client_secret_post: %d %s", rec.Code, rec.Body)
	}
	if status, _, _ := l.refresh(app{a.id, "wrong", a.callback}, issued.RefreshToken); status != http.StatusUnauthorized {
		t.Fatalf("a refresh with a wrong secret: %d", status)
	}
	if status, _, body := l.refresh(a, issued.RefreshToken); status != http.StatusOK {
		t.Fatalf("client_secret_basic: %d %s", status, body)
	}
	if n := linesWith(*l.lines, "secret is wrong"); n == 0 {
		t.Fatal("the owner is not told that the secret is wrong")
	}
}

func TestAutomaticRegistrationIsOffByDefault(t *testing.T) {
	l := newLab(t)
	const body = `{"client_name":"Gemini","redirect_uris":["` + redirectURI + `"]}`
	check := func(when string, open bool) {
		t.Helper()
		_, advertised := l.metadata()["registration_endpoint"]
		rec := post(l.mux, "/register", "application/json", body)
		if advertised != open || (rec.Code == http.StatusCreated) != open {
			t.Fatalf("%s: endpoint in the metadata %v, register %d %s", when, advertised, rec.Code, rec.Body)
		}
		if !open && !strings.Contains(rec.Body.String(), "gemfingers pair") {
			t.Fatalf("%s: the answer does not say what to do: %s", when, rec.Body)
		}
	}
	check("before pairing", false)
	l.pair()
	check("manual pairing", false)
	openAuto(t, l.p)
	check("automatic pairing", true)
	l.clock.t = l.clock.t.Add(PairingTime + time.Second)
	check("after the time", false)
}

func TestOldConnectionStaysUntilTheNewOneWorks(t *testing.T) {
	l := newLab(t)
	old := l.pair()
	first := l.connect(old)
	works := func(step string, want bool) {
		t.Helper()
		status, issued, _ := l.refresh(old, first.RefreshToken)
		if (status == http.StatusOK) != want || want && !l.p.ValidAccess(issued.AccessToken) {
			t.Fatalf("%s: the old connection works: %v", step, !want)
		}
	}
	next := l.pair()
	works("new ID made", true)
	code := l.approve(next, nil)
	works("new one approved", true)
	issued := l.exchange(next, code)
	works("new one has tokens", true)
	if !l.p.ValidAccess(issued.AccessToken) {
		t.Fatal("the new connection does not work")
	}
	works("new one made its first request", false)
	if len(l.p.Connected()) != 1 {
		t.Fatalf("connections: %v", l.p.Connected())
	}
	if _, known := l.p.Client(old.id); known {
		t.Fatal("the old client is still known")
	}
}

// The time was too short, so the owner runs the command again. What Gemini
// already has must still work, also after a restart of the server.
func TestUnfinishedIDWorksInTheNextPairing(t *testing.T) {
	l := newLab(t)
	a := l.pair()
	l.clock.t = l.clock.t.Add(PairingTime + time.Second)
	rec := l.authorize(a, nil)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "keeps its client ID and secret") {
		t.Fatalf("closed page for a known ID: %d %s", rec.Code, rec.Body)
	}
	l.restart()
	l.pair()
	l.connect(a)

	// Only the newest few stay, so the file cannot grow.
	for range 5 {
		l.clock.t = l.clock.t.Add(time.Second)
		l.pair()
	}
	if len(l.p.clients) != maxUnfinished+1 {
		t.Fatalf("%d clients are stored", len(l.p.clients))
	}
}

func TestCallbackIsPinned(t *testing.T) {
	l := newLab(t)
	a := l.pair()
	first := l.connect(a)
	l.restart()
	l.pair()
	const other = redirectURI + "-0bad"
	rec := l.authorize(app{a.id, a.secret, other}, nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "gemfingers pair") {
		t.Fatalf("another address on the same host: %d %s", rec.Code, rec.Body)
	}
	if linesWith(*l.lines, other) != 1 {
		t.Fatalf("the owner does not see the refused address: %q", *l.lines)
	}
	// The same address is allowed, and the page says so.
	rec = l.authorize(a, nil)
	page := l.get("/oauth/approve", url.Values{"txn": {mustQuery(rec.Header().Get("Location"), "txn")}}).Body.String()
	if rec.Code != http.StatusFound || !strings.Contains(page, "already set for this client") {
		t.Fatalf("the pinned address: %d %s", rec.Code, page)
	}
	if status, _, body := l.refresh(a, first.RefreshToken); status != http.StatusOK {
		t.Fatalf("the connection suffered: %d %s", status, body)
	}
}

func TestCallbackPinnedByTheOwner(t *testing.T) {
	const changed = "https://oauth-redirect.googleusercontent.com/r/new-form-of-google-77"
	l := newLab(t)
	for _, bad := range []string{"https://evil.example/r/x", "https://oauth-redirect.googleusercontent.com/", "http://127.0.0.1:1/cb", changed + "?x=1"} {
		if _, err := l.p.Pair(false, bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if _, err := l.p.Pair(true, changed); err == nil {
		t.Error("accepted --auto together with --redirect")
	}
	// After "pair", the owner gives the address that Gemini shows. The ID stays.
	a := l.pair()
	a.callback = changed
	if rec := l.authorize(a, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("an unknown form without the owner: %d", rec.Code)
	}
	text, err := l.p.Pair(false, " "+changed+"\n")
	if err != nil || !strings.Contains(text, a.id) || pairOutput.MatchString(text) {
		t.Fatalf("%v\n%s", err, text)
	}
	if rec := l.authorize(app{a.id, a.secret, redirectURI}, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("another address than the owner's: %d", rec.Code)
	}
	l.connect(a)
	// Without an unfinished ID, the flag makes a new one that is pinned at once.
	text, err = l.p.Pair(false, redirectURI)
	found := pairOutput.FindAllStringSubmatch(text, -1)
	if err != nil || len(found) != 2 {
		t.Fatalf("%v\n%s", err, text)
	}
	if client, _ := l.p.Client(found[0][2]); client.Pinned != redirectURI {
		t.Fatalf("not pinned: %+v", client)
	}
}

// A file of an older version, or an edited one, can hold what a registration refuses
// today. It must not control the terminal of the owner.
func TestStoredTextStaysInItsLine(t *testing.T) {
	l := newLab(t)
	a := l.pair()
	issued := l.connect(a)
	const bad = "\x1b]0;owned\x07\x1b[2J\u202e\r\n\u2028\t"
	l.p.mu.Lock()
	client := l.p.clients[a.id]
	client.Name, client.Pinned = bad+strings.Repeat("n", 10000), a.callback+bad+"end"
	l.p.clients[a.id] = client
	err := l.p.saveLocked()
	l.p.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	l.restart()
	list := l.p.Connected()
	if len(list) != 1 || list[0].ID != a.id {
		t.Fatalf("connections: %v", list)
	}
	*l.lines = nil
	l.p.showProblem(a.id, os.ErrInvalid)
	l.p.showRefusedLocked("pair.other_callback", client, a.callback)
	l.p.RevokeToken("", issued.AccessToken)
	lines := append(*l.lines, list[0].String())
	if len(lines) != 4 {
		t.Fatalf("%d lines: %q", len(lines), lines)
	}
	for _, line := range lines {
		if strings.ContainsFunc(line, func(r rune) bool { return !unicode.IsPrint(r) }) || len(line) > 1000 || !strings.Contains(line, "<U+001B>]0;owned") {
			t.Errorf("%d letters: %.300q", len(line), line)
		}
	}
	if !strings.Contains(lines[3], a.callback+"<U+001B>") || !strings.HasSuffix(lines[3], "end") {
		t.Errorf("the address is not complete: %q", lines[3])
	}
	client.Name, client.ID = " \n", "id\x1b"
	if got := client.label(); got != "id<U+001B>" {
		t.Errorf("without a name: %q", got)
	}
}
