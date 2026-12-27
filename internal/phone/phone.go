// Package phone is the approval page for the owner's phone. Tailscale shows it
// only to the devices in the owner's own network. The passkey of the phone, not
// the network, proves that the owner approves.
package phone

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"gemfingers/internal/auth"
	"gemfingers/internal/i18n"
	"gemfingers/internal/runtime"
	"gemfingers/internal/trust"
)

const (
	challengeTime = 2 * time.Minute
	maxChallenges = 32
	enrolTime     = 10 * time.Minute
	maxWrongCodes = 5
	maxBody       = 64 << 10
)

// Page is the approval page of one server.
type Page struct {
	rt     *runtime.Runtime
	say    func(text string) // For the terminal of the server.
	now    func() time.Time
	scheme string // "https", or "http" in a test with a browser.

	mu      sync.Mutex
	host    string // The name of this Mac in the tailnet. Empty while the page is off.
	address string // The Host header: the name with the port.
	why     string // Why the page is off.
	waiting map[string]challenge
	adding  *enrolment
}

// challenge is one question to a passkey. It is good for one answer about one
// item with one text.
type challenge struct {
	item, action, hash, workspace string
	enrol                         *enrolment
	until                         time.Time
}

type enrolment struct {
	code, name string
	until      time.Time
	wrong      int
}

// New returns a page that refuses everything until Open.
func New(rt *runtime.Runtime, say func(text string)) *Page {
	return &Page{
		rt: rt, say: say, scheme: "https", waiting: map[string]challenge{}, why: i18n.T("phone.starting", nil),
		// Without the monotonic part, which stands still while the Mac sleeps.
		now: func() time.Time { return time.Now().Round(0) },
	}
}

// Open lets requests in that name this host and port. From now on a request of
// Gemini waits longer, because the owner can answer it from the phone.
func (p *Page) Open(host string, port int) {
	p.mu.Lock()
	p.host, p.address, p.why = host, fmt.Sprintf("%s:%d", host, port), ""
	p.mu.Unlock()
	p.rt.OnLook(p.look)
	p.look()
}

// look tells the runtime whether a phone can approve now. "gemfingers phone remove"
// and the panel are other programs, so the list can change at any moment.
func (p *Page) look() {
	p.mu.Lock() // As for a new phone, so that the newer one of the two answers counts.
	defer p.mu.Unlock()
	s, err := loadStore()
	p.rt.SetPhonePage(err == nil && p.host != "" && s.knows(p.host))
}

// Close refuses everything from now on. why goes to the owner.
func (p *Page) Close(why string) {
	p.mu.Lock()
	p.host, p.address, p.why, p.adding = "", "", why, nil
	clear(p.waiting)
	p.mu.Unlock()
	p.rt.SetPhonePage(false)
}

// Address is where the phone finds the page, or empty while it is off.
func (p *Page) Address() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.address == "" {
		return ""
	}
	return p.scheme + "://" + p.address
}

// NewName reports whether there are phones, but all for an older name of this Mac.
// A passkey works only for the name for which it was made.
func (p *Page) NewName() bool {
	s, err := loadStore()
	p.mu.Lock()
	defer p.mu.Unlock()
	return err == nil && len(s.Phones) > 0 && p.host != "" && s.Host != p.host
}

func (p *Page) enrolled() bool {
	s, err := loadStore()
	p.mu.Lock()
	defer p.mu.Unlock()
	return err == nil && p.host != "" && s.knows(p.host)
}

// Status is for the panel: the address or else why the page is off, and whether a
// phone can approve.
func (p *Page) Status() (address, why string, ready bool) {
	address, ready = p.Address(), p.enrolled()
	p.mu.Lock()
	defer p.mu.Unlock()
	return address, p.why, ready
}

func (s store) knows(host string) bool { return len(s.Phones) > 0 && s.Host == host }

// Invitation is what one more phone needs.
type Invitation struct {
	URL   string    `json:"url"`
	Code  string    `json:"code"`
	Name  string    `json:"name"`
	Until time.Time `json:"until,omitzero"`
}

// Text is the invitation for the owner at the Mac.
func (i Invitation) Text() string {
	return i18n.T("phone.add", map[string]any{"url": i.URL, "code": i.Code, "name": i.Name})
}

// Link opens the page with the code in it. A browser keeps the part after # to
// itself, so the code is in no request and in no log.
func (i Invitation) Link() string { return i.URL + "#" + strings.ReplaceAll(i.Code, " ", "") }

// Add lets one more phone in. Only the control channel calls it, so nobody can
// start this from the network.
func (p *Page) Add(name string) (Invitation, error) {
	s, err := loadStore()
	if err != nil {
		return Invitation{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.host == "" {
		return Invitation{}, errors.New(p.why)
	}
	if s.Host != p.host {
		s = store{} // The phones of the old name are replaced.
	}
	if name, err = s.newName(name); err != nil {
		return Invitation{}, err
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1e8))
	if err != nil {
		return Invitation{}, err
	}
	code := fmt.Sprintf("%08d", n)
	p.adding = &enrolment{code: code, name: name, until: p.now().Add(enrolTime)}
	return Invitation{URL: p.scheme + "://" + p.address + "/enroll", Code: code[:4] + " " + code[4:], Name: name, Until: p.adding.until}, nil
}

// thing is what the owner decides about: a request, a host, or a level.
type thing struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Why    string `json:"why,omitempty"`    // The words of Gemini, so it is not in the hash.
	Before string `json:"before,omitempty"` // The steps before it.
	Reason string `json:"reason,omitempty"`
	Folder string `json:"folder,omitempty"`
	Left   string `json:"left,omitempty"`
	Length string `json:"length,omitempty"`
	Text   string `json:"text"`
	Hash   string `json:"hash"`
	Check  bool   `json:"check"` // Approving needs the passkey.

	level  runtime.Level
	time   time.Duration
	reason string // As the server has it. Reason is what the owner reads.
}

// seal sets the hash of everything that the owner reads and decides about. The
// time that is left changes all the time, so it is not in it.
func (t thing) seal() thing {
	data, _ := json.Marshal([]string{t.Kind, t.Reason, t.Folder, t.Text})
	sum := sha256.Sum256(data)
	t.Hash = hex.EncodeToString(sum[:])
	return t
}

// requests are the things that Gemini or a command caused.
func (p *Page) requests() []thing {
	list := []thing{}
	folder := trust.Visible([]byte(p.rt.Root()))
	for _, item := range p.rt.Waiting() {
		t := thing{
			ID: item.ID, Kind: i18n.T("kind."+item.Kind, nil), Folder: folder, Check: true,
			Reason: trust.Visible([]byte(i18n.Reason(item.Reason))), Text: trust.Visible([]byte(item.Text)),
			reason: item.Reason,
		}
		brief := p.rt.Brief(item)
		if brief.Why != "" {
			t.Why = i18n.T("phone.why", map[string]any{"text": trust.Visible([]byte(brief.Why))})
		}
		if len(brief.Before) > 0 {
			t.Before = i18n.T("phone.before", map[string]any{"steps": trust.Visible([]byte(strings.Join(brief.Before, " → ")))})
		}
		if item.Kind == runtime.KindHost {
			t.Reason = i18n.T("phone.host_reason", nil)
		} else {
			t.Left = p.left(item.Expires)
		}
		t.Length = i18n.T("phone.length", map[string]any{"count": grouped(len([]rune(t.Text)))})
		list = append(list, t.seal())
	}
	return list
}

func (p *Page) left(until time.Time) string {
	return i18n.T("phone.left", map[string]any{"minutes": int(until.Sub(p.now()).Round(time.Minute).Minutes())})
}

func grouped(n int) string {
	text := fmt.Sprint(n)
	for i := len(text) - 3; i > 0; i -= 3 {
		text = text[:i] + "," + text[i:]
	}
	return text
}

// levels are the buttons for the level, always the same ones. Only the owner can
// press them: Gemini has no way to ask for a level, so it cannot flood the page.
func (p *Page) levels() []thing {
	var list []thing
	add := func(l runtime.Level, d time.Duration) {
		t := thing{ID: fmt.Sprintf("level:%s:%s", l, d), Kind: "level", level: l, time: d, Check: p.rt.GivesMore(l, d)}
		t.Text = i18n.T("phone.level_"+l.String(), nil)
		switch {
		case d >= time.Hour:
			t.Text += ", " + i18n.T("phone.hours", map[string]any{"hours": int(d.Hours())})
		case d > 0:
			t.Text += ", " + i18n.T("phone.minutes", map[string]any{"minutes": int(d.Minutes())})
		case l != runtime.Look:
			t.Text += ", " + i18n.T("phone.no_limit", nil)
		}
		list = append(list, t.seal())
	}
	add(runtime.Look, 0)
	for _, d := range []time.Duration{time.Hour, 3 * time.Hour, 8 * time.Hour, 0} {
		add(runtime.Build, d)
	}
	add(runtime.Wide, runtime.WideTime)
	return list
}

// find looks at the present state, never at what a browser says.
func (p *Page) find(id string) (thing, bool) {
	list := p.requests()
	if strings.HasPrefix(id, "level:") {
		list = p.levels()
	}
	for _, t := range list {
		if t.ID == id {
			return t, true
		}
	}
	return thing{}, false
}

// ask keeps a new challenge and returns it as text. When there are too many, the
// oldest goes: a flood must not lock out the owner for two minutes.
func (p *Page) ask(c challenge) string {
	c.until = p.now().Add(challengeTime)
	random := make([]byte, 32)
	_, _ = rand.Read(random)
	text := base64.RawURLEncoding.EncodeToString(random)
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(p.waiting) >= maxChallenges {
		oldest := ""
		for key, other := range p.waiting {
			if oldest == "" || other.until.Before(p.waiting[oldest].until) {
				oldest = key
			}
		}
		delete(p.waiting, oldest)
	}
	p.waiting[text] = c
	return text
}

// take returns a challenge and forgets it, whatever comes next.
func (p *Page) take(text string) (challenge, ceremony, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.waiting[text]
	delete(p.waiting, text)
	random, err := base64.RawURLEncoding.DecodeString(text)
	use := ceremony{challenge: random, origin: p.scheme + "://" + p.address, host: p.host, verified: true}
	return c, use, ok && err == nil && p.host != "" && p.now().Before(c.until)
}

// refusal is an error with its HTTP status. Its text is for the owner.
type refusal struct {
	status int
	text   string
}

func (r refusal) Error() string { return r.text }

func refuse(status int, key string) error { return refusal{status, i18n.T(key, nil)} }

type decision struct {
	ID     string `json:"id"`
	Action string `json:"action"` // "approve" or "deny"
	Hash   string `json:"hash"`

	Challenge  string `json:"challenge"`
	Credential string `json:"credential"`
	ClientData string `json:"clientData"`
	AuthData   string `json:"authData"`
	Signature  string `json:"signature"`
}

// current returns the thing that the owner saw, if it still has the same text.
func (p *Page) current(in decision) (thing, error) {
	t, ok := p.find(in.ID)
	switch {
	case !ok:
		return t, refuse(http.StatusConflict, "phone.expired")
	case t.Hash != in.Hash:
		return t, refuse(http.StatusConflict, "phone.changed")
	case in.Action != "approve" && (in.Action != "deny" || t.Kind == "level"):
		return t, refuse(http.StatusBadRequest, "phone.bad_request")
	}
	return t, nil
}

func (p *Page) challenge(s store, in decision) (any, error) {
	t, err := p.current(in)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, one := range s.Phones {
		ids = append(ids, base64.RawURLEncoding.EncodeToString(one.ID))
	}
	text := p.ask(challenge{item: t.ID, action: in.Action, hash: t.Hash, workspace: p.rt.Root()})
	return map[string]any{"challenge": text, "host": s.Host, "credentials": ids}, nil
}

// decide does what the owner chose. Approving and more rights need the passkey;
// saying no and fewer rights do not.
func (p *Page) decide(s store, in decision) (string, error) {
	var asked challenge
	verified := false
	if in.Challenge != "" { // Before everything else: one challenge, one try.
		c, use, fresh := p.take(in.Challenge)
		if !fresh {
			return "", refuse(http.StatusForbidden, "phone.again")
		}
		use.kind = "webauthn.get"
		asked, verified = c, c.enrol == nil && s.verify(use, in) == nil
	}
	t, err := p.current(in) // After the check of the passkey, so just before the decision.
	if err != nil {
		return "", err
	}
	if in.Action == "approve" && t.Check {
		same := asked.item == t.ID && asked.action == in.Action && asked.hash == t.Hash && asked.workspace == p.rt.Root()
		if !verified || !same {
			return "", refuse(http.StatusForbidden, "phone.not_verified")
		}
	}
	if t.Kind == "level" {
		if err := p.rt.SetLevel(t.level, t.time); err != nil {
			return "", refusal{http.StatusConflict, err.Error()}
		}
		return i18n.T("phone.level_set", map[string]any{"level": t.Text}), nil
	}
	waits, err := p.rt.DecideRead(t.ID, t.reason, in.Action == "approve")
	switch {
	case errors.Is(err, runtime.ErrRequestGone):
		return "", refuse(http.StatusConflict, "phone.expired")
	case errors.Is(err, runtime.ErrRequestChanged): // Since p.current.
		return "", refuse(http.StatusConflict, "phone.changed")
	case err != nil:
		return "", refusal{http.StatusConflict, err.Error()}
	case in.Action == "deny":
		return i18n.T("phone.denied", nil), nil
	case waits:
		return i18n.T("phone.approved_now", nil), nil
	}
	return i18n.T("phone.approved", nil), nil
}

func (s store) verify(use ceremony, in decision) error {
	id, clientData, authData, signature := unpack(in.Credential), unpack(in.ClientData), unpack(in.AuthData), unpack(in.Signature)
	for _, one := range s.Phones {
		if len(id) > 0 && string(one.ID) == string(id) {
			key, err := parseKey(one.Key)
			if err != nil {
				return err
			}
			return use.checkUse(key, clientData, authData, signature)
		}
	}
	return errPasskey
}

// unpack returns nothing for text that is not base64url. All checks refuse that.
func unpack(text string) []byte {
	data, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil {
		return nil
	}
	return data
}

type newPhone struct {
	Code       string `json:"code"`
	Challenge  string `json:"challenge"`
	Credential string `json:"credential"`
	ClientData string `json:"clientData"`
	AuthData   string `json:"authData"`
	Key        string `json:"publicKey"`
}

// checkCode is the first step of a new phone.
func (p *Page) checkCode(in newPhone) (any, error) {
	code := strings.Map(func(r rune) rune {
		if r < '0' || r > '9' {
			return -1
		}
		return r
	}, in.Code)
	p.mu.Lock()
	open := p.adding
	if open != nil && !p.now().Before(open.until) {
		open, p.adding = nil, nil
	}
	if open == nil {
		p.mu.Unlock()
		return nil, refuse(http.StatusForbidden, "phone.no_code")
	}
	if !auth.Match(code, open.code) {
		if open.wrong++; open.wrong >= maxWrongCodes {
			p.adding = nil
		}
		p.mu.Unlock()
		return nil, refuse(http.StatusForbidden, "phone.wrong_code")
	}
	host := p.host
	p.mu.Unlock()
	return map[string]any{"challenge": p.ask(challenge{enrol: open}), "host": host, "name": open.name}, nil
}

// addPhone is the second step: it stores the new passkey.
func (p *Page) addPhone(in newPhone, login string) (string, error) {
	asked, use, fresh := p.take(in.Challenge)
	use.kind = "webauthn.create"
	id, key := unpack(in.Credential), unpack(in.Key)
	p.mu.Lock()
	defer p.mu.Unlock()
	if !fresh || asked.enrol == nil || asked.enrol != p.adding || !p.now().Before(asked.enrol.until) {
		return "", refuse(http.StatusForbidden, "phone.no_code")
	}
	if use.checkNew(unpack(in.ClientData), unpack(in.AuthData), id, key) != nil {
		return "", refuse(http.StatusForbidden, "phone.not_verified")
	}
	err := change(func(s *store) error {
		if !s.knows(p.host) {
			*s = store{Host: p.host, Login: login}
		}
		if s.Login != login {
			return refuse(http.StatusForbidden, "phone.not_here")
		}
		name, err := s.newName(asked.enrol.name)
		if err != nil {
			return err
		}
		s.Phones = append(s.Phones, phone{ID: id, Key: key, Name: name, Added: p.now().Format("2006-01-02 15:04")})
		return nil
	})
	if err != nil {
		return "", err
	}
	p.adding = nil
	p.rt.SetPhonePage(true)
	p.say(i18n.T("phone.added_terminal", map[string]any{"name": asked.enrol.name, "login": trust.Visible([]byte(login))}))
	return i18n.T("phone.added", nil), nil
}
