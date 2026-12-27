package phone

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/i18n"
	"gemfingers/internal/runtime"
)

const (
	testHost   = "mac.example.ts.net"
	testOrigin = "https://" + testHost + ":8444"
	owner      = "owner@example.com"
)

type lab struct {
	t     *testing.T
	rt    *runtime.Runtime
	page  *Page
	phone *fakePhone
	clock time.Time
	said  []string // In the terminal of the server.
}

// newLab has a page that is on and a phone that is not there yet.
func newLab(t *testing.T) *lab {
	t.Helper()
	i18n.Set("en")
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	cfg, err := config.Defaults()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := config.Write(cfg); err != nil {
		t.Fatal(err)
	}
	l := &lab{t: t, rt: runtime.New(1000, t.TempDir()), clock: time.Now().Round(0)}
	l.page = New(l.rt, func(text string) { l.said = append(l.said, text) })
	l.page.now = func() time.Time { return l.clock }
	l.page.Open(testHost, 8444)
	l.phone = newFakePhone(t, testHost, testOrigin)
	return l
}

// withPhone has a phone that can approve.
func withPhone(t *testing.T) *lab {
	l := newLab(t)
	if status, text := l.enrol(l.phone, l.code("")); status != http.StatusOK {
		t.Fatalf("enrolment: %d %s", status, text)
	}
	return l
}

func (l *lab) send(method, path string, body any, change func(r *http.Request)) (int, string) {
	l.t.Helper()
	var in io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			l.t.Fatal(err)
		}
		in = strings.NewReader(string(data))
	}
	r := httptest.NewRequest(method, path, in)
	r.Host = testHost + ":8444"
	r.Header.Set("Tailscale-User-Login", owner)
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", testOrigin)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	if change != nil {
		change(r)
	}
	w := httptest.NewRecorder()
	l.page.Handler().ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func (l *lab) post(path string, body any) (int, string) {
	l.t.Helper()
	return l.send(http.MethodPost, path, body, nil)
}

func (l *lab) code(name string) string {
	l.t.Helper()
	invitation, err := l.page.Add(name)
	text := invitation.Text()
	if err != nil {
		l.t.Fatal(err)
	}
	found := regexp.MustCompile(`open ` + regexp.QuoteMeta(testOrigin) + `/enroll and enter (\d{4} \d{4})\.`).FindStringSubmatch(text)
	if found == nil {
		l.t.Fatalf("no code in %q", text)
	}
	return found[1]
}

// ask returns the challenge from an answer of the server.
func ask(t *testing.T, status int, text string) string {
	t.Helper()
	var in struct{ Challenge string }
	if status != http.StatusOK || json.Unmarshal([]byte(text), &in) != nil || in.Challenge == "" {
		t.Fatalf("no challenge: %d %s", status, text)
	}
	return in.Challenge
}

func (l *lab) enrol(p *fakePhone, code string) (int, string) {
	status, text := l.post("/enroll/challenge", newPhone{Code: code})
	if status != http.StatusOK {
		return status, text
	}
	return l.finish(p, ask(l.t, status, text))
}

func (l *lab) finish(p *fakePhone, challenge string) (int, string) {
	clientData, authData, key := p.create(challenge)
	pack := base64.RawURLEncoding.EncodeToString
	return l.post("/enroll/finish", newPhone{Challenge: challenge, Credential: pack(p.id), ClientData: pack(clientData), AuthData: pack(authData), Key: pack(key)})
}

func (l *lab) state() state {
	l.t.Helper()
	status, text := l.send(http.MethodGet, "/state", nil, nil)
	var s state
	if status != http.StatusOK || json.Unmarshal([]byte(text), &s) != nil {
		l.t.Fatalf("state: %d %s", status, text)
	}
	return s
}

// request makes Gemini ask for one more command and returns what the page shows.
func (l *lab) request(command string) thing {
	l.t.Helper()
	id := l.rt.RequestApproval("s", command, "why").ID
	for _, t := range l.state().Requests {
		if t.ID == id {
			return t
		}
	}
	l.t.Fatal("the request is not on the page")
	return thing{}
}

// A new kind of request needs a name for the owner.
func TestEachKindOfRequestHasAName(t *testing.T) {
	defer i18n.Set("en")
	for _, language := range []string{"en", "zh"} {
		l := withPhone(t)
		i18n.Set(language)
		for _, kind := range []string{runtime.KindCommand, runtime.KindFile, runtime.KindRole} {
			l.rt.RequestKind("s", kind, "text of "+kind, "why")
		}
		l.rt.NoteBlockedHost("files.example")
		list := l.state().Requests
		if len(list) != 4 {
			t.Fatalf("%d of 4 requests are on the page", len(list))
		}
		for _, item := range list {
			if item.Kind == "" || strings.HasPrefix(item.Kind, "kind.") {
				t.Errorf("%s: %q has no name", language, item.Text)
			}
		}
	}
}

// The page counts only what a step down really ends, as the console does.
func TestThePageSaysWhatLookStops(t *testing.T) {
	l := withPhone(t)
	if l.rt.SetSandbox(true); !l.rt.SandboxActive() {
		t.Skip("no sandbox")
	}
	defer l.rt.KillAll()
	start := func() {
		t.Helper()
		if _, err := runtime.RunCommand(l.rt, l.rt.Session("s"), "sleep 30", false, 200, false); err != nil {
			t.Fatal(err)
		}
	}
	start()
	if s := l.state(); s.Stops != "Look stops 1 running command(s)." {
		t.Fatalf("in build: %q", s.Stops)
	}
	if status, text := l.post("/decide", about(l.state().Levels[0], "approve")); status != http.StatusOK || len(l.rt.RunningTasks()) != 0 {
		t.Fatalf("down to look: %d %s, running %v", status, text, l.rt.RunningTasks())
	}
	start() // With the rights of Look.
	if err := l.rt.SetLevel(runtime.Build, 0); err != nil {
		t.Fatal(err)
	}
	if s := l.state(); s.Stops != "" {
		t.Fatalf("a command of look counts: %q", s.Stops)
	}
}

func (l *lab) approves(command string) bool {
	_, ok := l.rt.ConsumeApproval("s", command)
	return ok
}

func about(t thing, action string) decision { return decision{ID: t.ID, Action: action, Hash: t.Hash} }

func (l *lab) challengeFor(t thing) string {
	l.t.Helper()
	status, text := l.post("/challenge", about(t, "approve"))
	return ask(l.t, status, text)
}

// signed is the whole answer of a phone.
func signed(p *fakePhone, t thing, challenge string) decision {
	clientData, authData, signature := p.use(challenge)
	pack := base64.RawURLEncoding.EncodeToString
	in := about(t, "approve")
	in.Challenge, in.Credential, in.ClientData, in.AuthData, in.Signature = challenge, pack(p.id), pack(clientData), pack(authData), pack(signature)
	return in
}

func TestOnlyTheOwnersDevicesGetAnAnswer(t *testing.T) {
	l := withPhone(t)
	l.request("rm -rf secret-name")
	for name, change := range map[string]func(r *http.Request){
		"another host":                 func(r *http.Request) { r.Host = "evil.example:8444" },
		"the name without the port":    func(r *http.Request) { r.Host = testHost },
		"the public port":              func(r *http.Request) { r.Host = testHost + ":443" },
		"the address of this computer": func(r *http.Request) { r.Host = "127.0.0.1:7710" },
		"the public internet":          func(r *http.Request) { r.Header.Set("Tailscale-Funnel-Request", "?1") },
		"the internet, empty header":   func(r *http.Request) { r.Header.Set("Tailscale-Funnel-Request", "") },
		"no login":                     func(r *http.Request) { r.Header.Del("Tailscale-User-Login") },
		"an empty login":               func(r *http.Request) { r.Header.Set("Tailscale-User-Login", "") },
		"another login":                func(r *http.Request) { r.Header.Set("Tailscale-User-Login", "guest@example.com") },
		"two logins":                   func(r *http.Request) { r.Header.Add("Tailscale-User-Login", "guest@example.com") },
	} {
		for _, path := range []string{"/", "/state", "/enroll", "/page.js", "/nothing"} {
			if status, text := l.send(http.MethodGet, path, nil, change); status != http.StatusForbidden || strings.Contains(text, "secret-name") {
				t.Errorf("%s: %s gave %d %s", name, path, status, text)
			}
		}
		if status, _ := l.send(http.MethodPost, "/challenge", decision{}, change); status != http.StatusForbidden {
			t.Errorf("%s: a POST gave %d", name, status)
		}
	}
	if status, text := l.send(http.MethodGet, "/", nil, nil); status != http.StatusOK || !strings.Contains(text, "GemFingers approvals") {
		t.Fatalf("the owner: %d %s", status, text)
	}
	l.page.Close("off")
	if status, _ := l.send(http.MethodGet, "/state", nil, nil); status != http.StatusForbidden {
		t.Errorf("a closed page answered with %d", status)
	}
}

func TestNothingIsShownBeforeThereIsAPhone(t *testing.T) {
	l := newLab(t)
	l.rt.RequestApproval("s", "rm -rf secret-name", "why")
	for _, path := range []string{"/", "/state"} {
		if status, text := l.send(http.MethodGet, path, nil, nil); status != http.StatusForbidden || !strings.Contains(text, "gemfingers phone add") || strings.Contains(text, "secret-name") {
			t.Errorf("%s: %d %s", path, status, text)
		}
	}
	// A list that was edited by hand, or cut, opens nothing.
	for _, text := range []string{`{"rpId":"` + testHost + `","login":"","phones":[]}`, `{"rpId":`, ``} {
		if err := os.WriteFile(storePath(), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if status, text := l.send(http.MethodGet, "/state", nil, nil); status == http.StatusOK {
			t.Errorf("shown: %s", text)
		}
	}
}

func TestOtherPagesCannotSend(t *testing.T) {
	l := withPhone(t)
	item := l.request("rm -rf build")
	deny := about(item, "deny") // Needs no Face ID, so only these rules protect it.
	for name, change := range map[string]func(r *http.Request){
		"the public page of this Mac": func(r *http.Request) {
			r.Header.Set("Origin", "https://"+testHost)
			r.Header.Set("Sec-Fetch-Site", "same-site")
		},
		"the same in an old browser": func(r *http.Request) {
			r.Header.Set("Origin", "https://"+testHost)
			r.Header.Del("Sec-Fetch-Site")
		},
		"another site":            func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"a form":                  func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
		"a form with a JSON tail": func(r *http.Request) { r.Header.Set("Content-Type", "text/plain; application/json") },
		"no type":                 func(r *http.Request) { r.Header.Del("Content-Type") },
	} {
		if status, _ := l.send(http.MethodPost, "/decide", deny, change); status == http.StatusOK {
			t.Errorf("%s: accepted", name)
		}
	}
	if status, _ := l.send(http.MethodGet, "/decide", nil, nil); status != http.StatusMethodNotAllowed {
		t.Errorf("a GET decided: %d", status)
	}
	if status, _ := l.post("/decide", decision{ID: strings.Repeat("x", maxBody)}); status != http.StatusBadRequest {
		t.Errorf("a very long request: %d", status)
	}
	if len(l.state().Requests) != 1 {
		t.Fatal("the request is gone")
	}
	if status, text := l.post("/decide", deny); status != http.StatusOK || !strings.Contains(text, "Denied.") || len(l.state().Requests) != 0 {
		t.Fatalf("the owner cannot deny: %d %s", status, text)
	}
}

func TestOneFaceIDApprovesOneRequest(t *testing.T) {
	l := withPhone(t)
	item, other := l.request("rm -rf build"), l.request("rm -rf other")
	if item.Kind != "Command" || item.Reason != "why" || item.Folder != l.rt.Root() || item.Left != "30 min left" || item.Length != "12 characters" || !item.Check {
		t.Fatalf("the page shows %+v", item)
	}
	challenge := l.challengeFor(item)
	answer := signed(l.phone, item, challenge)
	status, text := l.post("/decide", answer)
	if status != http.StatusOK || !strings.Contains(text, "Approved. Go back to Gemini and write: go on.") {
		t.Fatalf("approve: %d %s", status, text)
	}
	if l.approves("rm -rf other") || !l.approves("rm -rf build") {
		t.Fatal("the wrong command was approved")
	}
	// The same answer again, now for the request that still waits.
	answer.ID, answer.Hash = other.ID, other.Hash
	if status, _ := l.post("/decide", answer); status == http.StatusOK || l.approves("rm -rf other") {
		t.Fatal("one Face ID approved two requests")
	}
}

func TestApproveWithoutTheRightPasskeyIsRefused(t *testing.T) {
	l := withPhone(t)
	item, other := l.request("rm -rf build"), l.request("rm -rf other")
	stranger := newFakePhone(t, testHost, testOrigin)
	twin := newFakePhone(t, testHost, testOrigin)
	twin.id = l.phone.id // Another key under the ID that the server knows.
	lie := func(change func(p *fakePhone)) func() decision {
		return func() decision {
			p := *l.phone
			change(&p)
			return signed(&p, item, l.challengeFor(item))
		}
	}
	for name, make := range map[string]func() decision{
		"no passkey at all": func() decision { return about(item, "approve") },
		"an unknown phone":  func() decision { return signed(stranger, item, l.challengeFor(item)) },
		"another key":       func() decision { return signed(twin, item, l.challengeFor(item)) },
		"no phone named":    func() decision { in := signed(l.phone, item, l.challengeFor(item)); in.Credential = ""; return in },
		"an own challenge": func() decision {
			return signed(l.phone, item, base64.RawURLEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
		},
		"a challenge of another":  func() decision { return signed(l.phone, item, l.challengeFor(other)) },
		"the public page":         lie(func(p *fakePhone) { p.origin = "https://" + testHost }),
		"in a frame":              lie(func(p *fakePhone) { p.crossOrigin = `,"crossOrigin":true` }),
		"the making of a passkey": lie(func(p *fakePhone) { p.kind = "webauthn.create" }),
		"another host":            lie(func(p *fakePhone) { p.host = "evil.ts.net" }),
		"no check of the user":    lie(func(p *fakePhone) { p.flags = flagTouched }),
		"a signed other challenge": func() decision {
			in := signed(l.phone, item, l.challengeFor(other))
			in.Challenge = l.challengeFor(item)
			return in
		},
		"after two minutes": func() decision {
			in := signed(l.phone, item, l.challengeFor(item))
			l.clock = l.clock.Add(challengeTime)
			return in
		},
	} {
		in := make()
		if status, text := l.post("/decide", in); status != http.StatusForbidden || l.approves("rm -rf build") || l.approves("rm -rf other") {
			t.Errorf("%s: %d %s", name, status, text)
		}
		// A challenge is gone after one try, also when the try was wrong.
		if in.Challenge != "" {
			if status, _ := l.post("/decide", signed(l.phone, item, in.Challenge)); status == http.StatusOK {
				t.Errorf("%s: the challenge worked a second time", name)
			}
		}
	}
	// A challenge for a new phone is no challenge for an approval.
	status, text := l.post("/enroll/challenge", newPhone{Code: l.code("second")})
	if status, _ := l.post("/decide", signed(l.phone, item, ask(t, status, text))); status == http.StatusOK {
		t.Error("approved with the challenge of an enrolment")
	}
	if len(l.state().Requests) != 2 {
		t.Fatal("a refused answer must leave the requests alone")
	}
}

func TestTheTextThatWasReadIsTheTextThatIsApproved(t *testing.T) {
	l := withPhone(t)
	item := l.request("rm -rf build \u202egnp.x\x07")
	if item.Text != "rm -rf build <U+202E>gnp.x<U+0007>" {
		t.Fatalf("something is hidden: %q", item.Text)
	}
	long := l.request("echo " + strings.Repeat("a ", 5000) + "; rm -rf ~")
	if !strings.HasSuffix(long.Text, "; rm -rf ~") || long.Length != "10,015 characters" {
		t.Fatalf("a long text is cut: %s", long.Length)
	}
	old := item
	old.Hash = long.Hash // What the page had loaded is not what waits now.
	if status, text := l.post("/challenge", about(old, "approve")); status != http.StatusConflict || !strings.Contains(text, "has changed") {
		t.Fatalf("another text: %d %s", status, text)
	}
	in := signed(l.phone, item, l.challengeFor(item))
	in.Hash = long.Hash
	if status, _ := l.post("/decide", in); status != http.StatusConflict || l.approves("rm -rf build \u202egnp.x\x07") {
		t.Fatal("approved with another text")
	}
	in = signed(l.phone, item, l.challengeFor(item))
	in.Action = "ok"
	if status, _ := l.post("/decide", in); status != http.StatusBadRequest {
		t.Fatalf("an unknown action: %d", status)
	}
}

func TestARequestThatIsGoneIsNotApproved(t *testing.T) {
	l := withPhone(t)
	item := l.request("rm -rf build")
	in := signed(l.phone, item, l.challengeFor(item))
	l.rt.DecideApproval(item.ID, false)
	status, text := l.post("/decide", in)
	if status != http.StatusConflict || !strings.Contains(text, "This request has expired. Ask Gemini to send it again.") || strings.Contains(text, "Approved") {
		t.Fatalf("%d %s", status, text)
	}
}

func TestAHostIsAllowedOnlyWithThePasskey(t *testing.T) {
	l := withPhone(t)
	l.rt.NoteBlockedHost("files.example")
	host := l.state().Requests[0]
	if host.Kind != "Internet address" || host.Text != "files.example" || host.Left != "" || !strings.Contains(host.Reason, "send data") {
		t.Fatalf("%+v", host)
	}
	if status, _ := l.post("/decide", about(host, "approve")); status != http.StatusForbidden || len(l.rt.Policy().AllowHosts) != 0 {
		t.Fatal("allowed without the passkey")
	}
	if status, text := l.post("/decide", signed(l.phone, host, l.challengeFor(host))); status != http.StatusOK || !slices.Contains(l.rt.Policy().AllowHosts, "files.example") {
		t.Fatalf("%d %s", status, text)
	}
}

func TestMoreRightsNeedThePasskeyAndFewerDoNot(t *testing.T) {
	l := withPhone(t)
	choice := func(l2 runtime.Level, d time.Duration) thing {
		t.Helper()
		for _, c := range l.state().Levels {
			if c.ID == "level:"+l2.String()+":"+d.String() {
				return c
			}
		}
		t.Fatalf("no button for %s %s", l2, d)
		return thing{}
	}
	l.rt.SetSandbox(true) // Without it there is no Wide.
	type step struct {
		from  runtime.Level
		for_  time.Duration
		after runtime.Level // What comes after Wide.
		to    runtime.Level
		d     time.Duration
		check bool
	}
	const h = time.Hour
	const build, look, wide = runtime.Build, runtime.Look, runtime.Wide
	for _, s := range []step{
		{build, 0, 0, look, 0, false},
		{build, 0, 0, build, h, false},
		{build, 3 * h, 0, build, h, false},
		{build, h, 0, build, 3 * h, true},
		{build, 8 * h, 0, build, 0, true},
		{build, 0, 0, wide, runtime.WideTime, true},
		{look, 0, 0, build, h, true},
		{look, 0, 0, build, 0, true},
		{look, 0, 0, wide, runtime.WideTime, true},
		{wide, 0, build, wide, runtime.WideTime, true},
		{wide, 0, build, look, 0, false},
		{wide, 0, build, build, h, false},
		{wide, 0, build, build, 0, false},
		{wide, 0, look, build, h, true}, // Look would have come back in 30 minutes.
	} {
		if (s.from == wide || s.to == wide) && (!l.rt.SandboxActive() || goruntime.GOOS != "darwin") {
			continue
		}
		if s.from == wide {
			if err := l.rt.SetLevel(s.after, 0); err != nil {
				t.Fatal(err)
			}
		}
		if err := l.rt.SetLevel(s.from, s.for_); err != nil {
			t.Fatal(err)
		}
		was, wasUntil := l.rt.Level()
		c := choice(s.to, s.d)
		if c.Check != s.check {
			t.Errorf("%v %v to %v %v: check %v", s.from, s.for_, s.to, s.d, c.Check)
			continue
		}
		status, text := l.post("/decide", about(c, "approve"))
		if now, until := l.rt.Level(); s.check && (status != http.StatusForbidden || now != was || !until.Equal(wasUntil)) {
			t.Errorf("%v to %v without the passkey: %d %s", s.from, s.to, status, text)
		}
		if s.check {
			status, text = l.post("/decide", signed(l.phone, c, l.challengeFor(c)))
		}
		now, until := l.rt.Level()
		if status != http.StatusOK || now != s.to || (s.d == 0) != until.IsZero() {
			t.Errorf("%v %v to %v %v: %d %s, now %v %v", s.from, s.for_, s.to, s.d, status, text, now, until)
		}
	}
	// The challenge for one step is not good for a bigger one.
	_ = l.rt.SetLevel(runtime.Look, 0)
	small, big := choice(runtime.Build, h), choice(runtime.Wide, runtime.WideTime)
	if status, _ := l.post("/decide", signed(l.phone, big, l.challengeFor(small))); status != http.StatusForbidden {
		t.Errorf("Face ID for Build opened Wide: %d", status)
	}
	if now, _ := l.rt.Level(); now != runtime.Look {
		t.Errorf("the level is %v", now)
	}
	if status, _ := l.post("/challenge", decision{ID: "level:wide:9h0m0s", Action: "approve"}); status != http.StatusConflict {
		t.Errorf("an invented level: %d", status)
	}
}

func TestAFloodOfChallengesHasALimit(t *testing.T) {
	l := withPhone(t)
	item := l.request("rm -rf build")
	for range 3 * maxChallenges {
		l.challengeFor(item)
		l.clock = l.clock.Add(time.Millisecond)
	}
	if n := len(l.page.waiting); n != maxChallenges {
		t.Fatalf("%d challenges are kept", n)
	}
	if status, text := l.post("/decide", signed(l.phone, item, l.challengeFor(item))); status != http.StatusOK {
		t.Fatalf("the owner is locked out: %d %s", status, text)
	}
}

func TestEnrolment(t *testing.T) {
	l := newLab(t)
	if status, text := l.enrol(l.phone, "12345678"); status != http.StatusForbidden || !strings.Contains(text, "gemfingers phone add") {
		t.Fatalf("without a code from the Mac: %d %s", status, text)
	}
	code := l.code("")
	if status, _ := l.enrol(l.phone, ""); status != http.StatusForbidden {
		t.Fatal("an empty code")
	}
	l.clock = l.clock.Add(enrolTime)
	if status, _ := l.enrol(l.phone, code); status != http.StatusForbidden {
		t.Fatal("after 10 minutes")
	}
	code = l.code("")
	wrong := "0000 0000"
	if code == wrong {
		wrong = "0000 0001"
	}
	for range maxWrongCodes {
		if status, _ := l.enrol(l.phone, wrong); status != http.StatusForbidden {
			t.Fatal("a wrong code")
		}
	}
	if status, _ := l.enrol(l.phone, code); status != http.StatusForbidden {
		t.Fatal("the right code after 5 wrong ones")
	}

	// The time also ends between the code and Face ID.
	status, text := l.post("/enroll/challenge", newPhone{Code: l.code("")})
	late := ask(t, status, text)
	l.clock = l.clock.Add(enrolTime - time.Second)
	if status, _ := l.finish(l.phone, late); status != http.StatusForbidden {
		t.Fatal("a late phone")
	}

	code = l.code("")
	bad := *l.phone
	bad.flags = flagTouched
	if status, _ := l.enrol(&bad, code); status != http.StatusForbidden {
		t.Fatal("a phone without Face ID")
	}
	status, text = l.post("/enroll/challenge", newPhone{Code: code})
	second := ask(t, status, text) // A thief who saw the code is quick, but not quicker than the owner.
	if status, text := l.enrol(l.phone, strings.ReplaceAll(code, " ", "")); status != http.StatusOK {
		t.Fatalf("the owner: %d %s", status, text)
	}
	if status, _ := l.finish(newFakePhone(t, testHost, testOrigin), second); status != http.StatusForbidden {
		t.Fatal("one code let two phones in")
	}
	if status, _ := l.enrol(newFakePhone(t, testHost, testOrigin), code); status != http.StatusForbidden {
		t.Fatal("a used code")
	}
	if info, err := os.Stat(storePath()); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("phone.json: %v %v", info, err)
	}
	if len(l.said) != 1 || !strings.Contains(l.said[0], "phone") || !strings.Contains(l.said[0], owner) {
		t.Fatalf("the terminal must name the new phone: %q", l.said)
	}
}

func TestAPhoneThatIsRemovedIsOutAtOnce(t *testing.T) {
	l := withPhone(t)
	second := newFakePhone(t, testHost, testOrigin)
	if status, text := l.enrol(second, l.code("Second phone")); status != http.StatusOK {
		t.Fatalf("%d %s", status, text)
	}
	if text, err := List(); err != nil || !strings.Contains(text, "  phone  (") || !strings.Contains(text, "  Second phone  (") || !strings.Contains(text, owner) {
		t.Fatalf("%q %v", text, err)
	}
	if _, err := l.page.Add("second PHONE"); err == nil {
		t.Fatal("two phones with one name")
	}
	if _, err := l.page.Add("a\nb"); err == nil {
		t.Fatal("a name with a new line")
	}
	item := l.request("rm -rf build")
	in := signed(l.phone, item, l.challengeFor(item))
	if _, err := Remove("phone"); err != nil {
		t.Fatal(err)
	}
	if status, _ := l.post("/decide", in); status != http.StatusForbidden || l.approves("rm -rf build") {
		t.Fatal("a removed phone approved")
	}
	if status, text := l.post("/decide", signed(second, item, l.challengeFor(item))); status != http.StatusOK {
		t.Fatalf("the other phone: %d %s", status, text)
	}
	if _, err := Remove("phone"); err == nil {
		t.Fatal("removed twice")
	}
	if _, err := Remove("Second phone"); err != nil {
		t.Fatal(err)
	}
	if status, _ := l.send(http.MethodGet, "/state", nil, nil); status != http.StatusForbidden {
		t.Fatal("the page is open without a phone")
	}
	if _, err := os.Stat(storePath()); !os.IsNotExist(err) {
		t.Fatal("an empty list stays")
	}
}

// Somebody with whom the Mac is shared in Tailscale has a login too.
func TestAnotherLoginCannotAddAPhone(t *testing.T) {
	l := withPhone(t)
	guest := func(r *http.Request) { r.Header.Set("Tailscale-User-Login", "guest@example.com") }
	if status, _ := l.send(http.MethodPost, "/enroll/challenge", newPhone{Code: l.code("x")}, guest); status != http.StatusForbidden {
		t.Fatalf("got %d", status)
	}
}

func TestANewNameOfTheMacNeedsANewPhone(t *testing.T) {
	l := withPhone(t)
	l.page.Open("new.example.ts.net", 8444)
	here := func(r *http.Request) { r.Host = "new.example.ts.net:8444" }
	if status, text := l.send(http.MethodGet, "/state", nil, here); status != http.StatusForbidden || !strings.Contains(text, "phone add") {
		t.Fatalf("%d %s", status, text)
	}
	if !l.page.NewName() {
		t.Fatal("the terminal must say it")
	}
	l.page.Open(testHost, 8444)
	if l.page.NewName() {
		t.Fatal("the old name is right")
	}
}

func TestThePageKeepsStrangersOut(t *testing.T) {
	l := withPhone(t)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Host = testHost + ":8444"
	r.Header.Set("Tailscale-User-Login", owner)
	w := httptest.NewRecorder()
	l.page.Handler().ServeHTTP(w, r)
	policy := w.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "script-src 'self'", "style-src 'self'", "connect-src 'self'", "frame-ancestors 'none'", "form-action 'none'"} {
		if !strings.Contains(policy, want) {
			t.Errorf("%s is missing in %s", want, policy)
		}
	}
	if w.Header().Get("Access-Control-Allow-Origin") != "" || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Set-Cookie") != "" {
		t.Errorf("headers: %v", w.Header())
	}
	for _, bad := range []string{" style=", "<script>", " onclick="} { // The policy would block them.
		if strings.Contains(w.Body.String(), bad) {
			t.Errorf("%q is in the page", bad)
		}
	}
	i18n.Set("zh")
	defer i18n.Set("en")
	if status, text := l.send(http.MethodGet, "/", nil, nil); status != http.StatusOK || !strings.Contains(text, `<html lang="zh">`) || !strings.Contains(text, "没有等待你处理的请求。") {
		t.Errorf("Chinese: %d %s", status, text)
	}
}

// The reason is what the owner must understand before he approves.
func TestTheReasonIsInTheLanguageOfTheOwner(t *testing.T) {
	defer i18n.Set("en")
	l := withPhone(t)
	i18n.Set("zh")
	l.rt.RequestKind("s", runtime.KindCommand, "git push", "git push sends the project to another computer")
	list := l.state().Requests
	if len(list) != 1 || list[0].Reason != "git push 会把项目发送到另一台电脑" {
		t.Fatalf("%+v", list)
	}
	if status, text := l.post("/decide", signed(l.phone, list[0], l.challengeFor(list[0]))); status != http.StatusOK || !l.approves("git push") {
		t.Errorf("the approval: %d %s", status, text)
	}
}
