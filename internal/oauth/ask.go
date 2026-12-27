package oauth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"html"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"gemfingers/internal/i18n"
)

// An app that registered itself has no secret from the owner, and everybody who
// knows the address can register one. So its page shows a short code, and the owner
// approves the request with the same code on the computer that runs the server.
//
// Only the browser that made the request sees the code, takes the owner password, and
// goes on after the approval. Without this rule a stranger could send the owner the
// address of his own page: the owner would see the same code in both places, or type
// the password there, and the stranger would get the access.

const (
	// maxAsking is how many requests can have a code at a time. The owner must look
	// at each of them.
	maxAsking   = 5
	approvePath = "/oauth/approve"
	codeLetters = "ABCDEFGHJKMNPQRSTUVWXYZ23456789" // Without 0 O 1 I L.
)

type answer int

const (
	waiting answer = iota
	approved
	denied
)

// Asking is an open request of an app that registered itself.
type Asking struct {
	ID    string // It names the request. The address of its page is a secret of the browser.
	Code  string // As the page shows it: "ABCD EFGH".
	Name  string // What the app calls itself.
	Host  string // Where the access goes.
	Since time.Time
}

// newCodeLocked makes a code that no open request has.
func (p *Provider) newCodeLocked() string {
	for {
		code := make([]byte, 0, 9)
		for one := make([]byte, 1); len(code) < 9; {
			if _, _ = rand.Read(one); int(one[0]) >= 256/len(codeLetters)*len(codeLetters) {
				continue // Otherwise some letters would come more often than others.
			}
			if len(code) == 4 {
				code = append(code, ' ')
			}
			code = append(code, codeLetters[int(one[0])%len(codeLetters)])
		}
		if !slices.ContainsFunc(p.askingLocked(), func(a *pending) bool { return a.Code == string(code) }) {
			return string(code)
		}
	}
}

// plainCode takes away what a person can write differently.
func plainCode(code string) string {
	return strings.ToUpper(strings.NewReplacer(" ", "", "-", "", "\t", "", "\n", "").Replace(code))
}

// openLocked reports whether the owner can still approve a request. One of an app
// that registered itself ends with the pairing.
func (p *Provider) openLocked(item *pending) bool {
	return item != nil && item.Answer == waiting && (item.Client.Manual || p.pairingOpenLocked(item.Client.ID))
}

// askingLocked lists the open requests with a code, the oldest first.
func (p *Provider) askingLocked() (list []*pending) {
	for _, item := range p.pending {
		if item.Code != "" && p.openLocked(item) {
			list = append(list, item)
		}
	}
	slices.SortFunc(list, func(a, b *pending) int { return a.number - b.number })
	return list
}

// Asking lists the requests that the owner can approve with their code, the oldest
// first.
func (p *Provider) Asking() (list []Asking) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prunePendingLocked()
	for _, item := range p.askingLocked() {
		one := Asking{ID: item.ID, Code: item.Code, Name: item.Client.label(), Since: item.Created}
		if callback, err := url.Parse(item.Redirect); err == nil {
			one.Host = callback.Host
		}
		list = append(list, one)
	}
	return list
}

// Decide is the answer of the owner to the request with this code. id is the request
// that was on his screen, or "" when he typed the code of his browser. The text says
// what happened.
func (p *Provider) Decide(id, code string, approve bool) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prunePendingLocked()
	code = plainCode(code)
	asking := p.askingLocked()
	at := slices.IndexFunc(asking, func(item *pending) bool { return id == "" && plainCode(item.Code) == code || id != "" && item.ID == id })
	switch {
	case at < 0 && id == "":
		return "", errors.New(i18n.T("ask.no_code", nil))
	case at < 0:
		return "", errors.New(i18n.T("ask.over", nil))
	case plainCode(asking[at].Code) != code:
		return "", errors.New(i18n.T("ask.other_code", nil))
	case !approve:
		asking[at].Answer, asking[at].Decided = denied, p.now()
		return i18n.T("ask.denied", nil), nil
	}
	if err := p.approveLocked(asking[at]); err != nil {
		return "", err
	}
	return i18n.T("ask.approved", nil), nil
}

// approveLocked lets the client of a request in. One approval is for one request, so
// pairing closes for all others.
func (p *Provider) approveLocked(item *pending) error {
	client := item.Client
	if _, known := p.clients[client.ID]; !known && len(p.clients) >= maxClients && !p.evictIdleLocked() {
		return &Error{"access_denied", "Too many connected clients. Disconnect one on the console page of this computer, then try again"}
	}
	client.Pinned = item.Redirect
	if client.CreatedAt == 0 { // It registered itself. For the owner it begins now.
		client.CreatedAt = p.nextCreatedLocked()
	}
	p.clients[client.ID], item.Client = client, client
	p.waiting = slices.DeleteFunc(p.waiting, func(c Client) bool { return c.ID == client.ID })
	for txn, other := range p.pending {
		if other != item {
			delete(p.pending, txn)
		}
	}
	item.Answer, item.Decided = approved, p.now()
	p.pairing.only = client.ID
	_ = p.saveLocked()
	p.stepLocked(p.pairing.steps, "step.approve", client)
	return nil
}

// goOnLocked is where the browser of an approved request goes, with the code for the
// client. A second load of the page gets the same address.
func (p *Provider) goOnLocked(item *pending) string {
	if item.Target != "" {
		return item.Target
	}
	p.pruneCodesLocked()
	code := secret(32)
	p.codes[code] = &Code{
		ClientID: item.Client.ID, ExpiresAt: p.now().Unix() + codeTTL, RedirectURI: item.Redirect,
		CodeChallenge: item.Challenge, Resource: item.Resource,
	}
	q := url.Values{"code": {code}}
	if item.State != "" {
		q.Set("state", item.State)
	}
	item.Target = item.Redirect + "?" + q.Encode()
	return item.Target
}

// nextCreatedLocked is the time for a new client of the owner. Clients of the same
// second keep their order.
func (p *Provider) nextCreatedLocked() int64 {
	created := p.now().Unix()
	for _, other := range p.clients {
		created = max(created, other.CreatedAt+1)
	}
	return created
}

// pageCookie is the name of the cookie for one request, so that two open pages do
// not take it from each other.
func pageCookie(txn string) string { return "gemfingers_connect_" + tokenHash(txn)[:12] }

// markLocked gives the browser that made a request a cookie, and the request a code
// when not too many have one. The server keeps only the hash of the cookie.
func (p *Provider) markLocked(txn string, item *pending) *http.Cookie {
	if item.Client.Manual {
		return nil // Only the password.
	}
	value := secret(32)
	item.Browser = tokenHash(value)
	if len(p.askingLocked()) < maxAsking {
		item.ID, item.Code = secret(12), p.newCodeLocked()
	}
	return &http.Cookie{
		Name: pageCookie(txn), Value: value, Path: approvePath, MaxAge: int(PairingTime / time.Second),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	}
}

// fromBrowser reports whether a request to the page comes from the browser that
// asked.
func fromBrowser(r *http.Request, txn string, item *pending) bool {
	if item == nil || item.Browser == "" {
		return false
	}
	cookie, err := r.Cookie(pageCookie(txn))
	return err == nil && tokenHash(cookie.Value) == item.Browser
}

// strange reports whether a password from this browser does not count. Nobody but the
// owner can ask with an ID that he made, so its page works in each browser.
func (p *Provider) strange(r *http.Request, txn string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	item := p.pending[txn]
	return item != nil && !item.Client.Manual && !fromBrowser(r, txn, item)
}

// page is what a browser gets that opens the page of a request: the address where it
// goes on, or the text.
type page struct{ target, body, script string }

// page answers a browser that opens the page of a request. message is what was wrong
// with the password.
func (p *Provider) page(r *http.Request, txn, message string) page {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prunePendingLocked()
	item := p.pending[txn]
	mine := fromBrowser(r, txn, item)
	switch {
	case mine && item.Answer == approved:
		return page{target: p.goOnLocked(item)}
	case mine && item.Answer == denied:
		return page{body: shortPage("oauth.denied")}
	case !p.openLocked(item):
		return page{body: shortPage("oauth.expired")}
	}
	return approvalPage(txn, message, item, mine)
}

// news reports whether the page of a request must be loaded again. It tells another
// browser nothing.
func (p *Provider) news(r *http.Request, txn string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prunePendingLocked()
	item := p.pending[txn]
	return item == nil || !p.openLocked(item) && fromBrowser(r, txn, item)
}

const pageHead = `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width">`

func shortPage(key string) string {
	return pageHead + "<title>GemFingers</title><p>" + html.EscapeString(i18n.T(key, nil)) + "</p>"
}

// sendOnce is for each page with the form. The page stays until the app has answered,
// and that can take seconds. A second click in this time would cancel the login. A
// browser can show the old page again after Back, and then the button works again.
const sendOnce = `let done=false;document.forms[0].addEventListener("submit",e=>{if(done)e.preventDefault();done=true});
addEventListener("pageshow",e=>{if(e.persisted)done=false});
`

// waitScript waits for the owner's answer, until the form is sent. A page that loads
// itself again and again would lose the password that he types.
const waitScript = `{const page="?txn="+encodeURIComponent(document.forms[0].txn.value);
const look=async()=>{try{const a=await fetch(page+"&news=1");if(a.status===200&&!done){done=true;location.replace(page)}}catch{}};
setInterval(()=>done||look(),2000);document.addEventListener("visibilitychange",()=>done||look())}`

// scriptHash allows exactly one script in a Content-Security-Policy.
func scriptHash(script string) string {
	sum := sha256.Sum256([]byte(script))
	return "sha256-" + base64.StdEncoding.EncodeToString(sum[:])
}

// approvalPage is the page of an open request: the code and the form for the owner
// password. Another browser than the one that asked gets neither.
func approvalPage(txn, message string, item *pending, mine bool) page {
	text := func(key string) string { return html.EscapeString(i18n.T(key, nil)) }
	out := page{}
	var b strings.Builder
	b.WriteString(pageHead + "<title>" + text("oauth.title") + "</title>" +
		"<style>body{font:16px sans-serif;max-width:40em;margin:2em auto;padding:0 1em}dt{margin-top:.8em;color:#555}dd{margin:0}code{word-break:break-all}" +
		".code{font:bold 2.4em monospace;letter-spacing:.08em;margin:.4em 0}</style>" +
		"<main><h1>" + text("oauth.title") + "</h1>")
	if message != "" {
		b.WriteString("<p><strong>" + html.EscapeString(message) + "</strong></p>")
	}
	b.WriteString("<p><strong>" + text("oauth.did_you") + "</strong></p>")
	focus := ""
	form := true
	switch {
	case item.Client.Manual:
		focus = " autofocus"
	case !mine:
		form = false
		b.WriteString("<p>" + text("oauth.other_browser") + "</p>")
	case item.Code == "":
		b.WriteString("<p>" + text("oauth.too_many") + "</p>")
	default:
		b.WriteString("<p>" + text("oauth.same_code") + `</p><p class="code">` + item.Code + "</p><p>" + text("oauth.goes_on") + "</p>")
	}
	match := text("oauth.callback_new")
	if item.Client.Pinned != "" { // Authorize refused every other address.
		match = text("oauth.callback_same")
	}
	if match = "<br>" + match; !form {
		match = "" // It is about an approval.
	}
	b.WriteString("<dl><dt>" + text("oauth.started") + "</dt><dd>" + item.Created.Format("15:04:05") +
		"</dd><dt>" + text("oauth.client") + "</dt><dd>" + html.EscapeString(item.Client.Name) + " <code>" + html.EscapeString(item.Client.ID) +
		"</code></dd><dt>" + text("oauth.callback") + "</dt><dd><code>" + html.EscapeString(item.Redirect) + "</code>" + match + "</dd></dl>")
	if !form {
		out.body = b.String() + "</main>"
		return out
	}
	out.script = sendOnce
	b.WriteString("<p>")
	if item.Code != "" {
		out.script += waitScript
		b.WriteString(text("oauth.or_password") + " ")
	}
	b.WriteString(text("oauth.hint") + ` <code>gemfingers password</code></p><form method="post"><input type="hidden" name="txn" value="` +
		html.EscapeString(txn) + `"><label>` + text("oauth.password") + ` <input name="owner_token" type="password"` + focus + ` required></label> <button type="submit">` +
		text("oauth.approve") + "</button></form></main><script>" + out.script + "</script>")
	out.body = b.String()
	return out
}
