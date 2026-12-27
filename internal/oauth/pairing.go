package oauth

import (
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"time"

	"gemfingers/internal/i18n"
)

const (
	// PairingTime is how long pairing stays open.
	PairingTime = 15 * time.Minute
	// maxUnfinished is how many IDs from "gemfingers pair" may wait for their
	// connection. An ID continues to work when the owner runs the command again
	// because the time was too short. The oldest one goes first.
	maxUnfinished = 3
)

// pairing is the time in which a client may ask for approval. The owner's
// password is necessary at any time; outside this time a stranger who knows the
// address cannot even start.
type pairing struct {
	until time.Time
	// awake is the same end on the clock that nobody can set back. That one
	// stands still while the computer sleeps, so both are necessary.
	awake time.Time
	auto  bool // Clients may register themselves.
	// only is the client that the owner has just approved. Pairing is closed for
	// all others. This one may ask again until it has its tokens, because Google
	// sometimes drops the last step and offers "Try again".
	only  string
	steps map[string]bool // What the terminal already shows. See stepLocked.
}

var (
	errClosed     = &Error{"access_denied", "Pairing is closed, so no client can connect. On the computer that runs GemFingers, the owner must run: gemfingers pair --auto. Then connect again"}
	errNoRegister = &Error{"access_denied", "Automatic registration is closed. On the computer that runs GemFingers, the owner must run: gemfingers pair --auto. Then connect again"}
	errUnapproved = &Error{"access_denied", "This app registered itself and the owner has not approved it, so it cannot connect now. On the computer that runs GemFingers, the owner must run: gemfingers pair --auto. Then connect again"}
	errBusy       = &Error{"temporarily_unavailable", "Too many requests at the moment. Wait a few seconds, then try again"}
)

// Pair opens pairing and returns what the owner must read. Only the owner may
// cause this call: the command line or the web console, never a tool.
//
// The default makes a client ID and a secret, which the owner enters in Gemini.
// The text has the secret, so it goes only to the owner who asked and never to
// the log. With redirect, only that callback address can use the ID; when an ID
// still waits for its connection, redirect applies to that one. With auto,
// clients register themselves while pairing is open.
func (p *Provider) Pair(auto bool, redirect string) (string, error) {
	text, _, _, err := p.pair(auto, redirect)
	return text, err
}

// PairKeys is Pair for the panel, which has its own text around the client ID and
// the secret.
func (p *Provider) PairKeys() (id, secret string, err error) {
	_, id, secret, err = p.pair(false, "")
	return id, secret, err
}

func (p *Provider) pair(auto bool, redirect string) (text, id, secret string, err error) {
	redirect = strings.TrimSpace(redirect)
	switch {
	case auto && redirect != "":
		return "", "", "", errors.New(i18n.T("pair.auto_redirect", nil))
	case redirect != "" && (len(redirect) > maxRedirectBytes || !ownerCallback.MatchString(redirect)):
		return "", "", "", errors.New(i18n.T("pair.redirect_form", nil))
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for txn, item := range p.pending { // Before the new time makes them open again.
		if item.Answer == waiting && !p.openLocked(item) {
			delete(p.pending, txn)
		}
	}
	p.pairing = pairing{until: p.now().Add(PairingTime), awake: time.Now().Add(PairingTime), auto: auto, steps: map[string]bool{}}
	for txn, item := range p.pending {
		if !p.mayAskLocked(item.Client) { // It is from an automatic pairing before this one.
			delete(p.pending, txn)
		}
	}
	values := map[string]any{"until": p.pairing.until.Format("15:04"), "base": p.ApprovalBase}
	if auto {
		return i18n.T("pair.auto", values), "", "", nil
	}
	waiting := p.unfinishedLocked()
	if redirect != "" && len(waiting) > 0 {
		client := waiting[len(waiting)-1]
		client.Pinned = redirect
		p.clients[client.ID] = client
		p.dropPendingLocked(client.ID) // An open approval page may have another address.
		values["id"], values["callback"] = client.ID, redirect
		return i18n.T("pair.pinned", values), "", "", p.saveLocked()
	}
	for ; len(waiting) >= maxUnfinished; waiting = waiting[1:] {
		p.removeLocked(waiting[0].ID)
	}
	// Letters and digits only, so that a double click selects the whole text.
	secret = rand.Text() + rand.Text()
	client := Client{
		ID: rand.Text(), Name: "Gemini", AuthMethod: "client_secret_basic", SecretHash: tokenHash(secret),
		Pinned: redirect, Manual: true, CreatedAt: p.nextCreatedLocked(),
	}
	p.clients[client.ID] = client
	values["id"], values["secret"] = client.ID, secret
	return i18n.T("pair.manual", values), client.ID, secret, p.saveLocked()
}

// unfinishedLocked lists the clients of the owner that have no connection, the
// oldest first.
func (p *Provider) unfinishedLocked() []Client {
	var out []Client
	for _, client := range p.clients {
		if client.Manual && !p.connectedLocked(client.ID) {
			out = append(out, client)
		}
	}
	slices.SortFunc(out, func(a, b Client) int { return int(a.CreatedAt - b.CreatedAt) })
	return out
}

func (p *Provider) connectedLocked(id string) bool {
	now := p.now().Unix()
	for _, g := range p.grants {
		if g.ClientID == id && g.ExpiresAt >= now {
			return true
		}
	}
	return false
}

// replaceOldLocked removes the older clients that the owner made or approved. It
// runs at the first request with a new token. Until then the old connection stays,
// so an attempt that fails at any step cuts nothing. A client of an older version
// can lack the time when it began. It replaces nothing.
func (p *Provider) replaceOldLocked(id string) {
	now := p.clients[id]
	if now.CreatedAt == 0 {
		return
	}
	for other, client := range p.clients {
		if other == id || !client.Manual && client.Pinned == "" || client.CreatedAt > now.CreatedAt {
			continue
		}
		if p.connectedLocked(other) {
			p.Print(i18n.T("pair.replaced", nil))
		}
		p.removeLocked(other)
	}
}

// PairingOpen reports whether a new client can connect, and until when.
func (p *Provider) PairingOpen() (time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pairing.until, p.pairingOpenLocked("")
}

// registration reports whether a client may register itself, and whether a client
// without a secret is approved.
func (p *Provider) registration() (open, public bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, client := range p.clients {
		public = public || client.AuthMethod == "none" && client.Pinned != ""
	}
	return p.pairing.auto && p.pairingOpenLocked(""), public
}

// mayRegister returns the error for an app that may not register itself now. The server
// looks here before it reads what the app sent, so a stranger cannot make it print why
// that was wrong.
func (p *Provider) mayRegister() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.mayRegisterLocked()
}

func (p *Provider) mayRegisterLocked() error {
	if p.pairing.auto && p.pairingOpenLocked("") {
		return nil
	}
	return p.refuseLocked(errNoRegister)
}

// RegistrationOpen reports whether an app needs only the address to ask.
func (p *Provider) RegistrationOpen() bool {
	open, _ := p.registration()
	return open
}

// Approved reports whether the owner has approved an app that does not have its
// access yet.
func (p *Provider) Approved() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pairing.only != "" && p.pairingOpenLocked(p.pairing.only)
}

func (p *Provider) pairingOpenLocked(clientID string) bool {
	return p.now().Before(p.pairing.until) && time.Now().Before(p.pairing.awake) &&
		(p.pairing.only == "" || p.pairing.only == clientID)
}

// mayAskLocked reports whether a client may ask for approval in this pairing.
// Only an automatic one is open to a client that the owner neither made nor
// approved. A client that an older version approved has no pinned address, but
// it has tokens.
func (p *Provider) mayAskLocked(client Client) bool {
	return p.pairing.auto || client.Manual || client.Pinned != "" || p.connectedLocked(client.ID)
}

// refuseLocked tells the owner in the terminal, at most once each minute, and
// returns the error for the sender.
func (p *Provider) refuseLocked(err *Error) error {
	if p.refusals.Take() {
		p.Print(i18n.T("pair.refused", nil))
	}
	return err
}

// stepLocked shows the owner that a connection got to a step, so that a
// connection that stops shows where. It prints each step once and no secrets.
// Without a map, for a connection from before the last start, it prints nothing.
func (p *Provider) stepLocked(steps map[string]bool, step string, client Client) {
	if steps == nil || steps[step+client.ID] {
		return
	}
	steps[step+client.ID] = true
	p.Print(i18n.T(step, map[string]any{"name": client.label(), "id": shown(client.ID), "callback": shown(client.Pinned)}))
}

// Reached shows a step that happens after the login, for the connection that the
// access token belongs to.
func (p *Provider) Reached(token, step string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if g := p.grantOfAccessLocked(token); g != nil {
		p.stepLocked(g.steps, step, p.clients[g.ClientID])
	}
}

// Connected is a client that holds tokens.
type Connected struct {
	ID, Name, Callback string
	Since, Used        time.Time // Used is zero when it never made a request.
	Expires            time.Time // The end if the client does not use it.
	End                time.Time // The end in any case.
}

// String is one line for the owner.
func (c Connected) String() string {
	const form = "2006-01-02 15:04"
	used := i18n.T("conn.never", nil)
	if !c.Used.IsZero() {
		used = c.Used.Format(form)
	}
	return i18n.T("conn.line", map[string]any{
		"name": c.Name, "id": shown(c.ID), "callback": shown(c.Callback), "since": c.Since.Format(form), "used": used,
		"expires": c.Expires.Format(form), "end": c.End.Format(form),
	})
}

// Connected lists the clients that hold tokens, in a stable order.
func (p *Provider) Connected() []Connected {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pruneGrantsLocked()
	out := make([]Connected, 0, len(p.grants))
	for _, g := range p.grants {
		client := p.clients[g.ClientID]
		c := Connected{
			ID: g.ClientID, Name: client.label(), Callback: client.Pinned, Since: time.Unix(g.CreatedAt, 0),
			Expires: time.Unix(g.ExpiresAt, 0), End: time.Unix(g.CreatedAt+grantTTL, 0),
		}
		if g.UsedAt > 0 {
			c.Used = time.Unix(g.UsedAt, 0)
		}
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b Connected) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// Disconnect removes a client and all its tokens. Its ID and secret are worth
// nothing after that.
func (p *Provider) Disconnect(id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.clients[id]; !ok {
		return nil
	}
	p.removeLocked(id)
	return p.saveLocked()
}

// DisconnectOne is Disconnect for an owner who chose the client from a list. The
// text says what happened.
func (p *Provider) DisconnectOne(id string) (string, error) {
	for _, client := range p.Connected() {
		if client.ID == id {
			return i18n.T("conn.ended", map[string]any{"name": client.Name}), p.Disconnect(id)
		}
	}
	return "", errors.New(i18n.T("conn.gone", nil))
}

// RevokeAll ends every connection and every way in except the owner's password,
// and returns what the owner must read.
func (p *Provider) RevokeAll() (string, error) {
	p.mu.Lock()
	n := len(p.grants)
	clear(p.clients)
	clear(p.grants)
	clear(p.codes)
	clear(p.pending)
	p.waiting, p.pairing = nil, pairing{}
	err := p.saveLocked()
	p.mu.Unlock()
	text := i18n.T("revoke.done", map[string]any{"count": n})
	if p.OnRevokeAll != nil {
		if note := p.OnRevokeAll(); note != "" {
			text += "\n" + note
		}
	}
	if p.OnEnd != nil { // Last, when nobody has a token to start something new.
		p.OnEnd("")
	}
	return text, err
}

// RevokeToken ends the whole connection that a token belongs to (RFC 7009). The
// client stays known, so the owner can connect it again with the same ID and
// secret. The caller learns nothing: the answer is the same for a token that does
// not exist. Without a client ID the token itself is the proof, because who has
// it could do much more than end it.
func (p *Provider) RevokeToken(clientID, token string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	g, hash := p.grantOfLocked(token), tokenHash(token)
	if g == nil || clientID != "" && clientID != g.ClientID {
		return
	}
	if _, access := g.Access[hash]; !access && hash != g.Refresh {
		return
	}
	p.dropGrantsLocked(g.ClientID)
	p.endedLocked(g.ClientID)
	_ = p.saveLocked()
	p.Print(i18n.T("pair.revoked", map[string]any{"name": p.clients[g.ClientID].label()}))
}

// Save writes when each connection was last used. The server calls it when it
// stops; in between, a refresh writes the same file about once an hour.
func (p *Provider) Save() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.grants) > 0 {
		_ = p.saveLocked()
	}
}

func (p *Provider) removeLocked(id string) {
	delete(p.clients, id)
	p.dropGrantsLocked(id)
	p.dropPendingLocked(id)
	p.endedLocked(id)
}

// endedLocked calls OnEnd without waiting, because OnEnd stops programs and may
// ask this provider who a token belongs to.
func (p *Provider) endedLocked(id string) {
	if p.OnEnd != nil && id != "" { // Tokens of older versions can lack the ID.
		go p.OnEnd(id)
	}
}

func (p *Provider) dropPendingLocked(clientID string) {
	for txn, item := range p.pending {
		if item.Client.ID == clientID {
			delete(p.pending, txn)
		}
	}
}

// dropGrantsLocked ends the connection of a client: its tokens and codes.
func (p *Provider) dropGrantsLocked(clientID string) {
	for id, g := range p.grants {
		if g.ClientID == clientID {
			delete(p.grants, id)
		}
	}
	for key, code := range p.codes {
		if code.ClientID == clientID {
			delete(p.codes, key)
		}
	}
}
