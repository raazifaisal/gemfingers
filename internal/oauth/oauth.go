// Package oauth is the owner-password authorization server used by Gemini on the web.
package oauth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"gemfingers/internal/auth"
	"gemfingers/internal/config"
	"gemfingers/internal/i18n"
	"gemfingers/internal/instance"
	"gemfingers/internal/trust"
)

// scope is the only one. A client gets exactly this, whatever it asks for.
const scope = "gemfingers"

const (
	accessTTL  = 60 * 60
	refreshTTL = 30 * 24 * 60 * 60 // Starts again at each use.
	// grantTTL ends a connection also when it is in use. Google wants the same
	// refresh token back each time, so a stolen copy does not show itself. This
	// bounds how long a copy that nobody notices can work. Half a year means that
	// the owner approves the connection again at most twice a year.
	grantTTL           = 180 * 24 * 60 * 60
	codeTTL            = 5 * 60
	pendingTTL         = 10 * 60
	maxClients         = 32
	maxWaiting         = 128
	maxPending         = 256
	maxGrants          = 64
	maxAccess          = 16
	maxApproveAttempts = 5

	maxNameBytes     = 200
	maxRedirects     = 10 // Gemini sends six.
	maxRedirectBytes = 1024
	maxFieldBytes    = 4096 // state and the other fields of an authorization request
)

// Client is one app that may ask for approval.
// SecretHash is empty for a public client (token_endpoint_auth_method "none").
// Secret is set only in the answer to a registration and in files that an older
// version or the owner wrote. The server keeps the hash.
type Client struct {
	ID         string   `json:"client_id"`
	Name       string   `json:"client_name,omitempty"`
	Redirects  []string `json:"redirect_uris"`
	AuthMethod string   `json:"token_endpoint_auth_method,omitempty"`
	Secret     string   `json:"client_secret,omitempty"`
	SecretHash string   `json:"client_secret_sha256,omitempty"`
	// Pinned is the exact callback address that the owner approved.
	Pinned string `json:"pinned_redirect_uri,omitempty"`
	// Manual means that "gemfingers pair" made the ID and the secret.
	Manual    bool  `json:"manual,omitempty"`
	CreatedAt int64 `json:"created_at,omitempty"`
}

// label is the name of the app for one line of the terminal. An app chooses its name,
// and an older or edited file can hold what a registration refuses today.
func (c Client) label() string {
	if name := instance.OneLine(c.Name); name != "" {
		return name
	}
	return shown(c.ID)
}

// shown keeps a stored value in its line, with control characters as text. It cuts
// nothing, because the owner compares it.
func shown(text string) string {
	return strings.Join(strings.Fields(trust.Visible([]byte(text))), " ")
}

// Code is a one-time authorization code.
type Code struct {
	ClientID      string
	ExpiresAt     int64
	RedirectURI   string
	CodeChallenge string
	Resource      string
}

// grant is one approval by the owner: a refresh token and the access tokens that
// came from it. It holds SHA-256 hashes and never the tokens.
type grant struct {
	ClientID  string           `json:"client_id"`
	Resource  string           `json:"resource,omitempty"` // Empty in files of older versions.
	Refresh   string           `json:"refresh"`
	CreatedAt int64            `json:"created_at"`
	ExpiresAt int64            `json:"expires_at"`
	UsedAt    int64            `json:"used_at,omitempty"`
	Access    map[string]int64 `json:"access"` // Access token to its expiry time.

	steps map[string]bool // The steps already shown in the terminal. Nil after a restart.
}

// Issued is the token endpoint response.
type Issued struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
	RefreshToken string `json:"refresh_token"`
}

type pending struct {
	Client    Client
	Redirect  string
	Challenge string
	Resource  string
	State     string
	Created   time.Time
	Attempts  int

	number int // The order in which the requests came.
	// ID, Code and Browser are for an app that registered itself. See ask.go.
	ID, Code string
	Browser  string // The hash of the cookie.

	Answer  answer
	Decided time.Time
	Target  string // Where the browser goes on. Empty until it comes for it.
}

// Error is an OAuth or registration failure.
type Error struct {
	Code, Description string
}

func (e *Error) Error() string { return e.Code + ": " + e.Description }

// Provider stores clients, approval transactions, and tokens.
type Provider struct {
	mu           sync.Mutex
	OwnerToken   string
	ResourceURLs map[string]struct{}
	ApprovalBase string
	StatePath    string
	// Print shows one line to the owner in the terminal.
	Print func(line string)
	// OnRevokeAll ends what lets somebody in without this login: the static
	// bearer token. It returns a note for the owner, or "".
	OnRevokeAll func() string
	// OnEnd stops what a client still has running when its connection has ended
	// for good. An empty ID means every client.
	OnEnd func(clientID string)

	clients map[string]Client // Made or approved by the owner.
	waiting []Client          // Registered but not approved, oldest first. Never on disk.
	pending map[string]*pending
	codes   map[string]*Code
	grants  map[string]*grant // The key is the first part of each refresh token.
	pairing pairing
	asked   int // Counts the requests.

	registrations  *auth.Limiter
	authorizations *auth.Limiter
	wrongPasswords *auth.Limiter
	badTokens      *auth.Limiter
	refusals       *auth.Limiter
	problems       *auth.Limiter
	stepLines      *auth.Limiter

	now func() time.Time
}

// DefaultPath is where the server keeps the clients and the hashes.
func DefaultPath() string { return filepath.Join(config.Dir(), "oauth.json") }

// New loads the clients and the hashes of their tokens when path exists. Pairing
// is closed until the owner opens it.
func New(owner, approvalBase, statePath string, resources []string) *Provider {
	set := map[string]struct{}{}
	for _, item := range resources {
		set[item] = struct{}{}
	}
	approvalBase = strings.TrimRight(approvalBase, "/")
	set[approvalBase+"/mcp"] = struct{}{}
	p := &Provider{
		OwnerToken: owner, ResourceURLs: set, ApprovalBase: approvalBase,
		StatePath: statePath,
		Print:     func(line string) { fmt.Println(line) },
		clients:   map[string]Client{}, pending: map[string]*pending{},
		codes: map[string]*Code{}, grants: map[string]*grant{},
		// maxWaiting and maxPending are much larger than what these limits let in
		// during a minute, so a flood cannot push out the owner's own request
		// before the owner has typed the password.
		registrations:  auth.NewLimiter(20, time.Second),
		authorizations: auth.NewLimiter(30, time.Second),
		wrongPasswords: auth.NewLimiter(10, 2*time.Second),
		badTokens:      auth.NewLimiter(30, time.Second),
		refusals:       auth.NewLimiter(1, time.Minute),
		problems:       auth.NewLimiter(3, time.Minute),
		stepLines:      auth.NewLimiter(5, 10*time.Second),
		// Without the monotonic part, which stands still while the computer sleeps:
		// pairing would be open for longer than it should be.
		now: func() time.Time { return time.Now().Round(0) },
	}
	p.load()
	return p
}

// Register accepts a client that the owner has not approved yet. It stays in
// memory. The server always makes the client ID, so a registration can never
// replace another client.
func (p *Provider) Register(client Client) (Client, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.mayRegisterLocked(); err != nil { // It can have closed since the first look.
		return Client{}, err
	}
	if !p.registrations.Take() {
		p.showNotRegisteredLocked("reg.busy", "")
		return Client{}, errBusy
	}
	hidden := func(r rune) bool { return !unicode.IsPrint(r) } // Also marks that turn the text around.
	if len(client.Name) > maxNameBytes || strings.ContainsFunc(client.Name, hidden) {
		p.showNotRegisteredLocked("reg.name", "")
		return Client{}, &Error{"invalid_client_metadata", fmt.Sprintf("client_name must be at most %d bytes of plain text", maxNameBytes)}
	}
	if len(client.Redirects) > maxRedirects {
		p.showNotRegisteredLocked("reg.many", "")
		return Client{}, &Error{"invalid_redirect_uri", fmt.Sprintf("At most %d redirect URIs are allowed", maxRedirects)}
	}
	if len(client.Redirects) == 0 {
		p.showNotRegisteredLocked("reg.none", "")
	}
	// Gemini sends several addresses at once. One with a new form must not stop
	// the others, so the answer names only the accepted ones.
	var redirects []string
	for _, address := range client.Redirects {
		if RedirectAllowed(address) {
			redirects = append(redirects, address)
		} else {
			p.showRefusedLocked("pair.bad_callback", client, address)
		}
	}
	if len(redirects) == 0 {
		return Client{}, &Error{"invalid_redirect_uri", "redirect_uris must have at least one callback address of Gemini (https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp...). The owner can see refused addresses in the terminal of the server"}
	}
	client.ID, client.Redirects, client.Pinned, client.Manual = rand.Text(), redirects, "", false
	kept := client
	kept.Secret, kept.SecretHash = "", tokenHash(client.Secret)
	if len(p.waiting) >= maxWaiting {
		p.waiting = p.waiting[1:]
	}
	p.waiting = append(p.waiting, kept)
	return client, nil
}

// Authorize starts an approval transaction and returns the approval page URL.
// The cookie is for the browser that asked, and nil when the owner made the client.
func (p *Provider) Authorize(client Client, redirect, challenge, resource, state string) (string, *http.Cookie, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.pairingOpenLocked(client.ID) {
		return "", nil, p.refuseLocked(errClosed)
	}
	if !p.mayAskLocked(client) {
		return "", nil, errUnapproved
	}
	if !p.authorizations.Take() {
		return "", nil, errBusy
	}
	if err := p.checkRedirectLocked(client, redirect); err != nil {
		return "", nil, err
	}
	if challenge == "" && client.SecretHash == "" {
		return "", nil, &Error{"invalid_request", "A client without a secret must send code_challenge with code_challenge_method S256 (PKCE)"}
	}
	if len(state)+len(challenge) > maxFieldBytes {
		return "", nil, &Error{"invalid_request", "The authorization request is too large. state and code_challenge together must stay under 4096 bytes"}
	}
	if resource == "" {
		resource = p.ApprovalBase + "/mcp"
	}
	if _, ok := p.ResourceURLs[resource]; !ok {
		return "", nil, &Error{"invalid_target", "This server is not the requested resource. Use the address that gemfingers url prints as the MCP server URL in Gemini"}
	}
	p.prunePendingLocked()
	if len(p.pending) >= maxPending {
		p.dropOldestPendingLocked()
	}
	txn := secret(24)
	p.asked++
	item := &pending{
		Client: client, Redirect: redirect, Challenge: challenge,
		Resource: resource, State: state, Created: p.now(), number: p.asked,
	}
	cookie := p.markLocked(txn, item)
	p.pending[txn] = item
	if p.stepLines.Take() { // In an automatic pairing, strangers get here too.
		if item.Code != "" {
			p.Print(i18n.T("step.ask", map[string]any{"name": client.label(), "code": item.Code}))
		} else {
			p.stepLocked(p.pairing.steps, "step.authorize", client)
		}
		if challenge == "" {
			p.stepLocked(p.pairing.steps, "pair.no_pkce", client)
		}
	}
	return p.ApprovalBase + approvePath + "?txn=" + url.QueryEscape(txn), cookie, nil
}

// Approve checks the owner password and returns the redirect with the code. The caller
// has checked that the password comes from the browser that asked. See strange.
func (p *Provider) Approve(txn, password string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prunePendingLocked()
	item := p.pending[txn]
	if !p.openLocked(item) {
		return "", &Error{"invalid_request", "This approval request has expired. Start again in Gemini"}
	}
	// The first try of each request does not use the shared budget. Otherwise a
	// stranger who sends wrong passwords could keep the owner out. The limit on
	// /authorize bounds the number of first tries.
	first := item.Attempts == 0
	if !first && !p.wrongPasswords.Take() {
		return "", errBusy
	}
	if !auth.Match(password, p.OwnerToken) {
		item.Attempts++
		if item.Attempts >= maxApproveAttempts {
			delete(p.pending, txn)
			return "", &Error{"access_denied", "Too many failed attempts; start authorization again"}
		}
		return "", &Error{"access_denied", "The owner password was not accepted"}
	}
	if !first {
		p.wrongPasswords.Return()
	}
	if err := p.approveLocked(item); err != nil {
		return "", err
	}
	return p.goOnLocked(item), nil
}

// ExchangeCode turns a code into tokens. redirect must be the callback address
// of the authorization request. Google documents that it sends it, so a request
// without it is refused as well.
func (p *Provider) ExchangeCode(clientID, code, verifier, redirect string) (*Issued, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	found := p.codes[code]
	if found == nil || found.ExpiresAt < p.now().Unix() || found.ClientID != clientID {
		return nil, &Error{"invalid_grant", "Unknown or expired authorization code. Start the connection again in Gemini"}
	}
	delete(p.codes, code)
	if redirect != found.RedirectURI {
		return nil, &Error{"invalid_grant", "redirect_uri must be the same as in the authorization request. Start the connection again in Gemini"}
	}
	// A verifier without a challenge means that somebody removed the challenge on
	// the way, so it is refused too.
	if (found.CodeChallenge != "" || verifier != "") && !pkce(found.CodeChallenge, verifier) {
		return nil, &Error{"invalid_grant", "PKCE verification failed: code_verifier does not belong to code_challenge. Start the connection again in Gemini"}
	}
	client := p.clients[clientID]
	steps := p.pairing.steps
	p.pairing = pairing{}
	p.dropPendingLocked(clientID)
	// A client has one connection. A new one takes the place of its older one.
	p.dropGrantsLocked(clientID)
	p.pruneGrantsLocked()
	for len(p.grants) >= maxGrants {
		p.dropOldestGrantLocked()
	}
	id, now := secret(16), p.now().Unix()
	refresh := id + "." + secret(32)
	g := &grant{
		ClientID: clientID, Resource: found.Resource, Refresh: tokenHash(refresh),
		CreatedAt: now, Access: map[string]int64{}, steps: map[string]bool{},
	}
	p.grants[id] = g
	p.stepLocked(steps, "step.token", client)
	return p.issueLocked(g, refresh), nil
}

// ExchangeRefresh makes a new access token. The answer has the same refresh
// token: Google writes that a server "must avoid rotating the Refresh Token".
// The caller has checked the client and its secret.
func (p *Provider) ExchangeRefresh(clientID, refresh string) (*Issued, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	g := p.grantOfLocked(refresh)
	if g == nil || g.Refresh != tokenHash(refresh) || g.ClientID != clientID || g.ExpiresAt < p.now().Unix() || !p.oursLocked(g) {
		return nil, &Error{"invalid_grant", "This connection has ended. The owner must run: gemfingers pair --auto. Then press Connect in Gemini again"}
	}
	return p.issueLocked(g, refresh), nil
}

// ValidAccess reports whether a bearer token is current.
func (p *Provider) ValidAccess(token string) bool {
	_, ok := p.AccessClient(token)
	return ok
}

// AccessClient returns the OAuth client id of a current access token.
// Static bearer tokens are not access tokens and return false.
func (p *Provider) AccessClient(token string) (string, bool) {
	if p == nil || token == "" {
		return "", false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	g := p.grantOfAccessLocked(token)
	if g == nil {
		return "", false
	}
	first := g.UsedAt == 0
	g.UsedAt = p.now().Unix() // Goes to disk with the next refresh, about once an hour.
	if first {
		p.replaceOldLocked(g.ClientID)
		_ = p.saveLocked()
	}
	return g.ClientID, true
}

// grantOfAccessLocked finds the connection of a current access token that was
// made for this server.
func (p *Provider) grantOfAccessLocked(token string) *grant {
	hash, now := tokenHash(token), p.now().Unix()
	for _, g := range p.grants {
		if expires, ok := g.Access[hash]; ok && expires >= now && p.oursLocked(g) {
			return g
		}
	}
	return nil
}

// oursLocked reports whether the tokens were made for the address that this
// server has now. Older versions did not store it.
func (p *Provider) oursLocked(g *grant) bool {
	_, ok := p.ResourceURLs[g.Resource]
	return ok || g.Resource == ""
}

// Client returns a client that is approved or waits for approval.
func (p *Provider) Client(id string) (Client, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.clients[id]; ok {
		return c, true
	}
	for _, c := range p.waiting {
		if c.ID == id {
			return c, true
		}
	}
	return Client{}, false
}

// grantOfLocked finds the grant that a token belongs to. Refresh tokens start
// with the ID of the grant; those of older versions and access tokens do not.
func (p *Provider) grantOfLocked(token string) *grant {
	if token == "" { // A connection of an older version can lack a refresh token.
		return nil
	}
	if id, _, ok := strings.Cut(token, "."); ok {
		return p.grants[id]
	}
	hash := tokenHash(token)
	for _, g := range p.grants {
		if _, access := g.Access[hash]; access || hash == g.Refresh {
			return g
		}
	}
	return nil
}

// issueLocked makes a new access token and writes the state to disk.
func (p *Provider) issueLocked(g *grant, refresh string) *Issued {
	now := p.now().Unix()
	end := g.CreatedAt + grantTTL
	expires := min(now+accessTTL, end)
	issued := &Issued{
		AccessToken: secret(32), TokenType: "Bearer", ExpiresIn: int(expires - now),
		Scope: scope, RefreshToken: refresh,
	}
	for len(g.Access) >= maxAccess {
		oldest := ""
		for hash, expires := range g.Access {
			if oldest == "" || expires < g.Access[oldest] {
				oldest = hash
			}
		}
		delete(g.Access, oldest)
	}
	g.Access[tokenHash(issued.AccessToken)] = expires
	g.ExpiresAt = min(now+refreshTTL, end)
	p.pruneGrantsLocked()
	_ = p.saveLocked()
	return issued
}

// evictIdleLocked removes one approved client that has no tokens.
func (p *Provider) evictIdleLocked() bool {
	active := map[string]bool{}
	for _, g := range p.grants {
		active[g.ClientID] = true
	}
	for _, code := range p.codes {
		active[code.ClientID] = true
	}
	for id := range p.clients {
		if !active[id] {
			delete(p.clients, id)
			return true
		}
	}
	return false
}

func (p *Provider) prunePendingLocked() {
	now := p.now()
	oldest := now.Add(-pendingTTL * time.Second)
	for key, item := range p.pending {
		old := item.Created.Before(oldest)
		if item.Answer != waiting { // Its page still has to hear of the answer.
			old = item.Decided.Before(now.Add(-codeTTL * time.Second))
		}
		// Later than now: the clock was set back, by more than a small correction.
		if old || item.Created.After(now.Add(time.Minute)) {
			delete(p.pending, key)
		}
	}
}

// dropOldestPendingLocked makes room for a new request. First it takes one of those that
// a stranger can send in any number: they have neither a code nor an ID that the owner
// made.
func (p *Provider) dropOldestPendingLocked() {
	drop, many := "", false
	for key, item := range p.pending {
		one := item.Code == "" && !item.Client.Manual
		if drop == "" || one && !many || one == many && item.number < p.pending[drop].number {
			drop, many = key, one
		}
	}
	delete(p.pending, drop)
}

func (p *Provider) pruneCodesLocked() {
	now := p.now().Unix()
	for key, item := range p.codes {
		if item.ExpiresAt < now {
			delete(p.codes, key)
		}
	}
}

// pruneGrantsLocked forgets expired tokens. A grant without tokens is not in use.
func (p *Provider) pruneGrantsLocked() {
	now := p.now().Unix()
	for id, g := range p.grants {
		for hash, expires := range g.Access {
			if expires < now {
				delete(g.Access, hash)
			}
		}
		if len(g.Access) == 0 && g.ExpiresAt < now {
			delete(p.grants, id)
		}
	}
}

func (p *Provider) dropOldestGrantLocked() {
	oldest := ""
	for id, g := range p.grants {
		if oldest == "" || g.ExpiresAt < p.grants[oldest].ExpiresAt {
			oldest = id
		}
	}
	delete(p.grants, oldest)
}

func (p *Provider) load() {
	if p.StatePath == "" {
		return
	}
	data, err := os.ReadFile(p.StatePath)
	if err != nil {
		return
	}
	// Decode each section on its own. A Python oauth.json carries extra client
	// fields and token expires_at values that are floats, strings, or null. One
	// bad token must not throw away the clients.
	var root map[string]json.RawMessage
	if json.Unmarshal(data, &root) != nil {
		return
	}
	p.loadClients(root["clients"])
	for id, blob := range objectMap(root["grants"]) {
		var g grant
		if json.Unmarshal(blob, &g) == nil && g.ClientID != "" {
			if g.Access == nil {
				g.Access = map[string]int64{}
			}
			if g.UsedAt == 0 {
				g.steps = map[string]bool{}
			}
			p.grants[id] = &g
		}
	}
	migrated := p.loadOldTokens(root["access_tokens"], root["refresh_tokens"])
	now := p.now().Unix()
	for _, g := range p.grants {
		// Older versions did not store the start, so the longest life starts now.
		if g.CreatedAt == 0 {
			g.CreatedAt, migrated = now, true
		}
		g.ExpiresAt = min(g.ExpiresAt, g.CreatedAt+grantTTL)
		for hash, expires := range g.Access {
			g.Access[hash] = min(expires, now+accessTTL)
		}
	}
	p.pruneGrantsLocked()
	// Older versions stored every registration, also from strangers. Keep the
	// clients that have tokens and only a few of the others.
	for len(p.clients) > maxClients && p.evictIdleLocked() {
		migrated = true
	}
	if migrated {
		_ = p.saveLocked()
	}
}

func (p *Provider) loadClients(raw json.RawMessage) {
	for id, blob := range objectMap(raw) {
		client, ok := decodeClient(id, blob)
		if !ok {
			continue
		}
		if client.Secret != "" {
			client.Secret, client.SecretHash = "", tokenHash(client.Secret)
		}
		p.clients[id] = client
	}
}

// loadOldTokens reads the tokens that older versions stored as plain text. It
// reports whether there were any, so that the file is written again without them.
func (p *Provider) loadOldTokens(access, refresh json.RawMessage) bool {
	now := p.now().Unix()
	byClient := map[string]*grant{}
	add := func(tok *token) *grant {
		g := &grant{ClientID: tok.ClientID, Resource: tok.Resource, ExpiresAt: tok.ExpiresAt, Access: map[string]int64{}}
		p.grants[secret(16)] = g
		byClient[tok.ClientID] = g
		return g
	}
	for key, blob := range objectMap(refresh) {
		if tok, ok := decodeToken(key, blob); ok && tok.ExpiresAt >= now {
			add(tok).Refresh = tokenHash(tok.Token)
		}
	}
	for key, blob := range objectMap(access) {
		if tok, ok := decodeToken(key, blob); ok && tok.ExpiresAt >= now {
			g := byClient[tok.ClientID]
			if g == nil {
				g = add(tok)
			}
			g.Access[tokenHash(tok.Token)] = tok.ExpiresAt
		}
	}
	return len(access)+len(refresh) > 0
}

func objectMap(raw json.RawMessage) map[string]json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var objects map[string]json.RawMessage
	if json.Unmarshal(raw, &objects) != nil {
		return nil
	}
	return objects
}

func decodeClient(id string, blob json.RawMessage) (Client, bool) {
	var loose map[string]any
	if json.Unmarshal(blob, &loose) != nil {
		return Client{}, false
	}
	client := Client{ID: id}
	if value, ok := loose["client_id"].(string); ok && value != "" {
		client.ID = value
	}
	if value, ok := loose["client_name"].(string); ok {
		client.Name = value
	}
	if value, ok := loose["token_endpoint_auth_method"].(string); ok {
		client.AuthMethod = value
	}
	if value, ok := loose["client_secret"].(string); ok {
		client.Secret = value
	}
	if value, ok := loose["client_secret_sha256"].(string); ok {
		client.SecretHash = value
	}
	if value, ok := loose["pinned_redirect_uri"].(string); ok {
		client.Pinned = value
	}
	if value, ok := loose["manual"].(bool); ok {
		client.Manual = value
	}
	if value, ok := loose["created_at"].(float64); ok {
		client.CreatedAt = int64(value)
	}
	switch uris := loose["redirect_uris"].(type) {
	case []any:
		for _, item := range uris {
			if text, ok := item.(string); ok && text != "" {
				client.Redirects = append(client.Redirects, text)
			}
		}
	case string:
		if uris != "" {
			client.Redirects = []string{uris}
		}
	}
	if client.ID == "" {
		return Client{}, false
	}
	return client, true
}

// token is an access or refresh token as older versions stored it.
type token struct {
	Token, ClientID, Resource string
	ExpiresAt                 int64
}

func decodeToken(key string, blob json.RawMessage) (*token, bool) {
	var loose map[string]json.RawMessage
	if json.Unmarshal(blob, &loose) != nil {
		return nil, false
	}
	tok := &token{Token: key}
	if raw, ok := loose["token"]; ok {
		var text string
		if json.Unmarshal(raw, &text) == nil && text != "" {
			tok.Token = text
		}
	}
	if raw, ok := loose["client_id"]; ok {
		var text string
		if json.Unmarshal(raw, &text) == nil {
			tok.ClientID = text
		}
	}
	if raw, ok := loose["resource"]; ok {
		var text string
		if json.Unmarshal(raw, &text) == nil {
			tok.Resource = text
		}
	}
	if raw, ok := loose["expires_at"]; ok {
		expires, ok := decodeExpires(raw)
		if !ok {
			return nil, false
		}
		tok.ExpiresAt = expires
	} else {
		tok.ExpiresAt = time.Now().Unix() + refreshTTL
	}
	return tok, true
}

// decodeExpires accepts the shapes Python's oauth.json actually contains:
// an int, a float (including 123.0), a numeric string, an RFC3339 timestamp, or null.
func decodeExpires(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return time.Now().Unix() + refreshTTL, true
	}
	var whole int64
	if json.Unmarshal(raw, &whole) == nil {
		return whole, true
	}
	var number float64
	if json.Unmarshal(raw, &number) == nil {
		return int64(number), true
	}
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return 0, false
	}
	if whole, err := strconv.ParseInt(text, 10, 64); err == nil {
		return whole, true
	}
	if number, err := strconv.ParseFloat(text, 64); err == nil {
		return int64(number), true
	}
	if stamp, err := time.Parse(time.RFC3339, text); err == nil {
		return stamp.Unix(), true
	}
	return 0, false
}

// saveLocked writes the state to disk. It tells the owner when that fails,
// because the next start then has an older state.
func (p *Provider) saveLocked() error {
	if p.StatePath == "" {
		return nil
	}
	body, err := json.MarshalIndent(map[string]any{"clients": p.clients, "grants": p.grants}, "", "  ")
	if err == nil {
		err = os.MkdirAll(filepath.Dir(p.StatePath), 0o700)
	}
	temp := p.StatePath + ".tmp"
	if err == nil {
		err = os.WriteFile(temp, append(body, '\n'), 0o600)
	}
	if err == nil {
		err = os.Rename(temp, p.StatePath)
	}
	if err != nil {
		err = errors.New(i18n.T("pair.not_saved", map[string]any{"path": p.StatePath, "error": err}))
		p.Print(err.Error())
	}
	return err
}

func pkce(challenge, verifier string) bool {
	if verifier == "" {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	got := base64.RawURLEncoding.EncodeToString(sum[:])
	return hmac.Equal([]byte(got), []byte(challenge))
}

// tokenHash is the form in which tokens and client secrets are kept. They are
// long random strings, so a plain hash cannot be reversed by guessing.
func tokenHash(token string) string {
	if token == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func secret(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return base64.RawURLEncoding.EncodeToString(buf)
}
