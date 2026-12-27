package web

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gemfingers/internal/auth"
	"gemfingers/internal/i18n"
	"gemfingers/internal/oauth"
	"gemfingers/internal/runtime"
	"gemfingers/internal/trust"
	"gemfingers/internal/watchlist"
)

const (
	cookieName   = "gemfingers_web"
	sessionTTL   = 12 * time.Hour
	maxSessions  = 64
	maxFormBytes = 64 * 1024
)

func setWebSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// With "no-referrer" a browser sends "Origin: null" for the forms of this page,
	// and the cross-origin check could not see that they are its own.
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
}

// Gate protects the audit page with the owner password.
type Gate struct {
	mu       sync.Mutex
	owner    string
	rt       *runtime.Runtime
	login    *oauth.Provider // Nil in local mode, which has no pairing.
	sessions map[string]session
	remote   bool

	// Wrong passwords count for all senders together. There is one budget for
	// requests from this computer and one for all others, so that a flood through
	// the tunnel does not close the console on this computer.
	wrongLocal  *auth.Limiter
	wrongRemote *auth.Limiter
}

// session is one browser that gave the password. It works only with the host
// name it was made for: browsers send the cookie of 127.0.0.1 to every port
// there, so a program on another port must not be able to use it at the public
// address. The host name alone does not show that: a caller behind a tunnel can
// send any Host header.
type session struct {
	expires time.Time
	awake   time.Time // The same end on the clock that nobody can set back. It stands still during sleep.
	host    string
	direct  bool
}

// NewGate returns a gate. With remote, the pages also open for requests that come
// through a tunnel or from another computer.
func NewGate(owner string, rt *runtime.Runtime, login *oauth.Provider, remote bool) *Gate {
	return &Gate{
		owner: owner, rt: rt, login: login, sessions: map[string]session{}, remote: remote,
		wrongLocal: auth.NewLimiter(10, 2*time.Second), wrongRemote: auth.NewLimiter(10, 2*time.Second),
	}
}

// briefHTML says what a request is for, in the words of Gemini.
func (g *Gate) briefHTML(item runtime.Approval) string {
	brief, out := g.rt.Brief(item), ""
	line := func(key, name, text string) {
		out += "<p style='margin:6px 0'>" + html.EscapeString(i18n.T(key, map[string]any{name: trust.Visible([]byte(text))})) + "</p>"
	}
	if brief.Why != "" {
		line("phone.why", "text", brief.Why)
	}
	if len(brief.Before) > 0 {
		line("phone.before", "steps", strings.Join(brief.Before, " → "))
	}
	return out
}

// sum is in the form of a request, and shows that the owner read this text.
func sum(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }

// Routes mounts /web and the icon files.
func (g *Gate) Routes(mux *http.ServeMux) {
	// All pages of the console go through this function. The icons do not.
	handle := func(path string, page http.HandlerFunc) { mux.HandleFunc(path, g.near(page)) }
	handle("/web/login", sameOrigin(g.signIn))
	handle("/web", g.page)
	handle("/web/", g.page)
	handle("/web/approve", g.action(func(r *http.Request) error {
		id, read := r.FormValue("approval_id"), r.FormValue("read")
		err := runtime.ErrRequestGone
		for _, item := range g.rt.Waiting() {
			if item.ID != id {
				continue
			}
			if err = runtime.ErrRequestChanged; read == "" || read == sum(item.Reason) {
				_, err = g.rt.DecideRead(id, item.Reason, true)
			}
		}
		switch {
		case errors.Is(err, runtime.ErrRequestChanged):
			return errors.New("the reason of this request has changed since you loaded the page. Nothing was approved. Go back to /web, load it again, and read the new reason")
		case err != nil:
			return errors.New("this request has expired. Nothing was approved. Ask Gemini to send the command again")
		}
		return nil
	}))
	handle("/web/deny", g.action(func(r *http.Request) error {
		g.rt.DecideApproval(r.FormValue("approval_id"), false)
		return nil
	}))
	handle("/web/kill", g.action(func(r *http.Request) error {
		runtime.KillByID(g.rt, r.FormValue("task_id"))
		return nil
	}))
	handle("/web/allow-host", g.action(func(r *http.Request) error {
		host := r.FormValue("host")
		if !slices.ContainsFunc(g.rt.BlockedHosts(), func(b runtime.BlockedHost) bool { return b.Host == host }) {
			return errors.New("this address is not in the list of blocked addresses. Go back to /web and load the page again")
		}
		return g.rt.AllowHost(host)
	}))
	handle("/web/level", g.action(g.setLevel))
	handle("/web/role", g.action(func(r *http.Request) error { return g.rt.AcceptRole(r.FormValue("approval_id"), r.FormValue("text")) }))
	handle("/web/trust", g.action(func(r *http.Request) error {
		return trust.Accept(g.rt.Root(), r.FormValue("hash"))
	}))
	if g.login != nil {
		// These answer with a text that is shown only once.
		handle("/web/pair", g.owned(func(w http.ResponseWriter, r *http.Request) {
			text, err := g.login.Pair(r.FormValue("auto") != "", "")
			answer(w, text, err)
		}))
		for path, approve := range map[string]bool{"/web/pair-approve": true, "/web/pair-deny": false} {
			handle(path, g.owned(func(w http.ResponseWriter, r *http.Request) {
				id := r.FormValue("id")
				if id == "" {
					id = "-" // Without an ID, the login takes the code alone. That is for the terminal.
				}
				text, err := g.login.Decide(id, r.FormValue("code"), approve)
				answer(w, text, err)
			}))
		}
		handle("/web/revoke-all", g.owned(func(w http.ResponseWriter, r *http.Request) {
			text, err := g.login.RevokeAll()
			answer(w, text, err)
		}))
		handle("/web/disconnect", g.action(func(r *http.Request) error {
			return g.login.Disconnect(r.FormValue("client_id"))
		}))
	}
	png := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(iconPNG)
	}
	tab := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(faviconPNG)
	}
	svg := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		_, _ = w.Write([]byte(strings.TrimSpace(iconSVG)))
	}
	mux.HandleFunc("/icon.png", png)
	mux.HandleFunc("/favicon.png", tab)
	mux.HandleFunc("/favicon.ico", tab)
	mux.HandleFunc("/icon.svg", svg)
}

// near refuses a request that did not come directly from this computer.
func (g *Gate) near(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !g.remote && !direct(r) {
			setWebSecurityHeaders(w)
			http.Error(w, i18n.T("web.not_here", nil), http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

// direct reports whether a request came straight from a program on this computer.
//
// The sender's address is not enough, because a tunnel runs on this computer too.
// The Host header is not enough either: Tailscale passes on the one that the
// caller sent, and a Cloudflare tunnel can be set to send 127.0.0.1. So a header
// that a proxy adds also counts. The caller cannot remove it, because the proxy
// adds it after the caller sent the request. No browser sends HTTP/1.0, but many
// nginx versions do by default. A proxy with HTTP/1.1 that adds no
// header and changes Host looks like this computer; docs/security.md has the
// lines for it. The password is necessary in any case.
func direct(r *http.Request) bool {
	if !localHost(r.RemoteAddr) || !localHost(r.Host) || !r.ProtoAtLeast(1, 1) {
		return false
	}
	for name := range r.Header {
		switch {
		case name == "Forwarded", name == "Via", name == "X-Real-Ip",
			strings.HasPrefix(name, "X-Forwarded-"), strings.HasPrefix(name, "Cf-"), strings.HasPrefix(name, "Tailscale-"):
			return false
		}
	}
	return true
}

// sameOrigin refuses a POST that another web page causes. The SameSite cookie
// does not stop a page on another port of the same computer.
func sameOrigin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		setWebSecurityHeaders(w)
		http.NewCrossOriginProtection().Handler(next).ServeHTTP(w, r)
	}
}

func (g *Gate) signIn(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	message := ""
	status := http.StatusOK
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
		wrong := g.wrongRemote
		if direct(r) {
			wrong = g.wrongLocal
		}
		if !wrong.Take() {
			message = i18n.T("web.too_many", nil)
			status = http.StatusTooManyRequests
		} else if err := r.ParseForm(); err == nil && auth.Match(r.FormValue("owner_token"), g.owner) {
			wrong.Return()
			token := g.issue(r)
			// Safari does not keep a Secure cookie for http://127.0.0.1.
			http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, HttpOnly: true, Secure: !localHost(r.Host), SameSite: http.SameSiteLaxMode, Path: "/web"})
			http.Redirect(w, r, "/web", http.StatusSeeOther)
			return
		} else {
			message = i18n.T("web.bad_password", nil)
			status = http.StatusUnauthorized
		}
	}
	extra := ""
	if message != "" {
		extra = "<p>" + html.EscapeString(message) + "</p>"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte("<!doctype html><meta charset=utf-8><title>GemFingers</title><main><h1>GemFingers</h1>" + extra +
		"<p>" + html.EscapeString(i18n.T("web.hint", nil)) + " <code>gemfingers password</code></p>" +
		"<form method=\"post\"><label>" + html.EscapeString(i18n.T("web.password", nil)) +
		" <input name=\"owner_token\" type=\"password\" autofocus required></label><button>" +
		html.EscapeString(i18n.T("web.enter", nil)) + "</button></form></main>"))
}

func (g *Gate) page(w http.ResponseWriter, r *http.Request) {
	setWebSecurityHeaders(w)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !g.allow(r) {
		http.Redirect(w, r, "/web/login", http.StatusSeeOther)
		return
	}
	var rows strings.Builder
	activity := g.rt.Activity()
	for i := len(activity) - 1; i >= 0; i-- {
		call := activity[i]
		mark := i18n.T("web.ok", nil)
		if call.IsError {
			mark = i18n.T("web.error", nil)
		}
		sid := shortID(call.SessionID, 12)
		rows.WriteString("<tr><td>" + html.EscapeString(call.At) + "</td><td>" + html.EscapeString(sid) + "</td><td>" +
			html.EscapeString(call.Tool) + "</td><td><pre>" + html.EscapeString(call.Args) + "</pre></td><td>" +
			html.EscapeString(mark) + "</td><td><pre>" + html.EscapeString(call.Output) + "</pre></td></tr>")
	}
	if rows.Len() == 0 {
		rows.WriteString("<tr><td colspan=6>" + html.EscapeString(i18n.T("web.empty", nil)) + "</td></tr>")
	}
	var approvals strings.Builder
	for _, item := range g.rt.Waiting() {
		if item.Kind == runtime.KindHost || item.IsDraft() {
			continue // blockedSection and roleSection show them.
		}
		sid := shortID(item.SessionID, 12)
		approvals.WriteString("<div style='margin:8px 0;padding:8px;border:1px solid #d99;background:#fff8f8'>" + html.EscapeString(i18n.T("kind."+item.Kind, nil)) +
			" <strong>" + html.EscapeString(item.ID) + "</strong> (" + html.EscapeString(sid) + ") — " +
			html.EscapeString(trust.Visible([]byte(i18n.Reason(item.Reason)))) + g.briefHTML(item) + "<pre style='margin:6px 0'>" + html.EscapeString(trust.Visible([]byte(item.Text))) + "</pre>" +
			"<form method='post' action='/web/approve' style='display:inline;margin-right:8px'><input type='hidden' name='approval_id' value='" + html.EscapeString(item.ID) +
			"'><input type='hidden' name='read' value='" + sum(item.Reason) +
			"'><button>" + html.EscapeString(i18n.T("web.approve", nil)) + "</button></form>" +
			"<form method='post' action='/web/deny' style='display:inline'><input type='hidden' name='approval_id' value='" + html.EscapeString(item.ID) +
			"'><button>" + html.EscapeString(i18n.T("web.deny", nil)) + "</button></form></div>")
	}
	pending := "<p>" + html.EscapeString(i18n.T("web.no_approvals", nil)) + "</p>"
	if approvals.Len() > 0 {
		pending = "<h2>" + html.EscapeString(i18n.T("web.approvals", nil)) + "</h2>" + approvals.String()
	}
	var kills strings.Builder
	for _, task := range g.rt.RunningTasks() {
		kills.WriteString("<form method='post' action='/web/kill'><input type='hidden' name='task_id' value='" + html.EscapeString(task.ID) +
			"'><button>" + html.EscapeString(i18n.T("web.stop", map[string]any{"task": task.ID})) + "</button> " + html.EscapeString(task.Command) + "</form>")
	}
	running := "<p>" + html.EscapeString(i18n.T("web.idle", nil)) + "</p>"
	if kills.Len() > 0 {
		running = kills.String()
	}
	var plansHTML strings.Builder
	for _, plan := range g.rt.ActivePlans() {
		stamp := func(at time.Time) string { return " <small>(" + at.Local().Format("2006-01-02 15:04") + ")</small>" }
		plansHTML.WriteString("<div style='margin:8px 0;padding:8px;border:1px solid #cdd;background:#f8fbfc'>")
		if plan.HasSteps() {
			plansHTML.WriteString("<strong>" + html.EscapeString(plan.Goal) + "</strong>" + stamp(plan.Updated))
		}
		if len(plan.Steps) > 0 {
			plansHTML.WriteString("<ol style='margin:6px 0 4px 20px'>")
			for _, step := range plan.Steps {
				plansHTML.WriteString("<li><code>[" + html.EscapeString(step.Status) + "]</code> " + html.EscapeString(step.Title))
				if step.Note != "" {
					plansHTML.WriteString(" — <small>" + html.EscapeString(step.Note) + "</small>")
				}
				plansHTML.WriteString("</li>")
			}
			plansHTML.WriteString("</ol>")
		}
		if len(plan.Findings) > 0 {
			plansHTML.WriteString("<div style='margin-top:4px'><em>" + html.EscapeString(i18n.T("web.findings", nil)) + ":</em><ul style='margin:2px 0 0 20px'>")
			for _, f := range plan.Findings {
				plansHTML.WriteString("<li>" + html.EscapeString(f) + "</li>")
			}
			plansHTML.WriteString("</ul></div>")
		}
		if plan.Note != "" {
			plansHTML.WriteString("<div style='margin-top:4px'><em>" + html.EscapeString(i18n.T("web.note", nil)) + ":</em>" + stamp(plan.NoteUpdated) +
				"<pre style='white-space:pre-wrap'>" + html.EscapeString(trust.Visible([]byte(plan.Note))) + "</pre></div>")
		}
		plansHTML.WriteString("</div>")
	}
	plansSection := ""
	if plansHTML.Len() > 0 {
		plansSection = "<h2>" + html.EscapeString(i18n.T("web.plans", nil)) + "</h2>" + plansHTML.String()
	}
	var memHTML strings.Builder
	for _, ms := range g.rt.ActiveMemorySummaries() {
		sid := shortID(ms.SessionID, 12)
		memHTML.WriteString("<li><strong>" + html.EscapeString(sid) + "</strong>: " +
			html.EscapeString(i18n.T("web.memory_summary", map[string]any{"keys": ms.Keys, "bytes": ms.TotalBytes, "at": ms.UpdatedAt})) + "</li>")
	}
	memSection := ""
	if memHTML.Len() > 0 {
		memSection = "<h2>" + html.EscapeString(i18n.T("web.memory", nil)) + "</h2><ul style='margin:4px 0 12px 20px'>" + memHTML.String() + "</ul>"
	}
	owner := g.warningSection() + g.gitSettingsSection() + g.trustSection() + g.pairingSection() + g.blockedSection()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte("<!doctype html><meta charset=utf-8><title>GemFingers</title>" +
		"<style>body{font:14px sans-serif;margin:24px}table{border-collapse:collapse;width:100%}" +
		"td,th{border-bottom:1px solid #ddd;text-align:left;vertical-align:top;padding:6px}" +
		"pre{white-space:pre-wrap;margin:0;word-break:break-word}</style>" +
		"<h1>" + html.EscapeString(i18n.T("web.title", nil)) + "</h1>" + g.levelSection() + pending + g.roleSection() + owner + running + plansSection + memSection + g.usageSection() +
		"<h2>" + html.EscapeString(i18n.T("web.title", nil)) + "</h2><table><tr><th>" + html.EscapeString(i18n.T("web.time", nil)) + "</th><th>" + html.EscapeString(i18n.T("web.session", nil)) +
		"</th><th>" + html.EscapeString(i18n.T("web.tool", nil)) + "</th><th>" + html.EscapeString(i18n.T("web.args", nil)) +
		"</th><th>" + html.EscapeString(i18n.T("web.result", nil)) + "</th><th>" + html.EscapeString(i18n.T("web.output", nil)) +
		"</th></tr>" + rows.String() + "</table>"))
}

// pairingSection shows who is connected and lets the owner connect a new client.
func (g *Gate) pairingSection() string {
	if g.login == nil {
		return ""
	}
	text := "<h2>" + html.EscapeString(i18n.T("web.pairing", nil)) + "</h2>"
	if until, open := g.login.PairingOpen(); open {
		key := "web.pairing_open"
		if g.login.RegistrationOpen() {
			key = "web.pairing_auto"
		}
		text += "<p>" + html.EscapeString(i18n.T(key, map[string]any{"until": until.Format("15:04")})) + "</p>"
	} else {
		text += "<p>" + html.EscapeString(i18n.T("web.pairing_closed", nil)) + "</p><form method='post' action='/web/pair'><button name='auto' value='1'>" +
			html.EscapeString(i18n.T("panel.pair", nil)) + "</button> <button>" + html.EscapeString(i18n.T("panel.pair_keys", nil)) + "</button></form>"
	}
	asking := g.login.Asking()
	for _, one := range asking {
		text += "<form method='post' action='/web/pair-approve'><input type='hidden' name='id' value='" + html.EscapeString(one.ID) +
			"'><input type='hidden' name='code' value='" + html.EscapeString(one.Code) + "'><p><strong>" + html.EscapeString(i18n.T("panel.ask_row", map[string]any{"code": one.Code})) +
			"</strong><br>" + html.EscapeString(i18n.T("panel.ask_about", map[string]any{"at": one.Since.Format("15:04:05"), "host": one.Host, "name": trust.Visible([]byte(one.Name))})) +
			"</p><button>" + html.EscapeString(i18n.T("panel.ask_yes", nil)) + "</button> <button formaction='/web/pair-deny'>" + html.EscapeString(i18n.T("panel.ask_no", nil)) + "</button></form>"
	}
	if len(asking) > 0 {
		text += "<p>" + html.EscapeString(i18n.T("panel.ask_warn", nil)) + "</p>"
	}
	connected := g.login.Connected()
	for _, client := range connected {
		text += "<form method='post' action='/web/disconnect'><input type='hidden' name='client_id' value='" + html.EscapeString(client.ID) +
			"'><button>" + html.EscapeString(i18n.T("web.disconnect", nil)) + "</button> " + html.EscapeString(client.String()) + "</form>"
	}
	if len(connected) == 0 {
		text += "<p>" + html.EscapeString(i18n.T("conn.none", nil)) + "</p>"
	}
	return text + "<form method='post' action='/web/revoke-all'><button>" + html.EscapeString(i18n.T("web.revoke_all", nil)) + "</button></form>"
}

// warningSection lists changes to files that start programs by themselves.
func (g *Gate) warningSection() string {
	warnings := watchlist.Warnings(g.rt.Root())
	if len(warnings) == 0 {
		return ""
	}
	text := "<h2>" + html.EscapeString(i18n.T("web.warnings", nil)) + "</h2><p>" + html.EscapeString(i18n.T("web.warnings_hint", nil)) + "</p><ul>"
	for _, item := range slices.Backward(warnings) {
		text += "<li><small>" + item.Time.Format("15:04:05") + "</small> " + html.EscapeString(trust.Visible([]byte(item.Text))) + "</li>"
	}
	return text + "</ul>"
}

// gitSettingsSection names the removed Git settings. The values stay on the Mac,
// because one can hold a password and this page can be open to the internet.
func (g *Gate) gitSettingsSection() string {
	list, err := watchlist.ReadGrants(g.rt.Root())
	if err != nil || len(list.Removed) == 0 {
		return ""
	}
	text := "<h2>" + html.EscapeString(i18n.T("web.git_settings", nil)) + "</h2><ul>"
	for _, item := range slices.Backward(list.Removed) {
		text += "<li><small>" + item.When.Local().Format("2006-01-02 15:04") + "</small> <code>" + html.EscapeString(trust.Visible([]byte(item.File+" "+item.ShortKey()))) + "</code></li>"
	}
	return text + "</ul><p>" + html.EscapeString(i18n.T("web.git_settings_hint", nil)) + " <code>" + html.EscapeString(watchlist.Command(g.rt.Root(), "")) + "</code></p>"
}

// trustSection shows the instruction files that wait for the owner. The button
// accepts exactly the text on this page: the form carries its hash.
func (g *Gate) trustSection() string {
	set, waiting := trust.Pending(g.rt.Root())
	if !waiting {
		return ""
	}
	text := "<h2>" + html.EscapeString(i18n.T("web.trust", nil)) + "</h2><p>" + html.EscapeString(i18n.T("web.trust_hint", nil)) + "</p>"
	for _, file := range set.Files {
		text += "<details><summary><code>" + html.EscapeString(trust.Visible([]byte(file.Path))) + "</code></summary><pre>" +
			html.EscapeString(trust.Visible(file.Data)) + "</pre></details>"
	}
	for _, name := range set.Skipped {
		text += "<p><code>" + html.EscapeString(trust.Visible([]byte(name))) + "</code> " + html.EscapeString(i18n.T("web.trust_skipped", nil)) + "</p>"
	}
	return text + "<form method='post' action='/web/trust'><input type='hidden' name='hash' value='" + html.EscapeString(set.Hash) +
		"'><button>" + html.EscapeString(i18n.T("web.trust_accept", nil)) + "</button></form>"
}

// blockedSection lists the internet addresses that commands tried and did not get.
func (g *Gate) blockedSection() string {
	blocked := g.rt.BlockedHosts()
	if len(blocked) == 0 {
		return ""
	}
	text := "<h2>" + html.EscapeString(i18n.T("web.blocked", nil)) + "</h2><p>" + html.EscapeString(i18n.T("web.blocked_hint", nil)) + "</p>"
	for _, item := range blocked {
		text += "<form method='post' action='/web/allow-host'><input type='hidden' name='host' value='" + html.EscapeString(item.Host) +
			"'><button>" + html.EscapeString(i18n.T("web.allow", nil)) + "</button> <code>" + html.EscapeString(item.Host) + "</code> <small>" +
			html.EscapeString(i18n.T("web.tries", map[string]any{"tries": item.Tries, "at": item.Last.Format("15:04:05")})) + "</small></form>"
	}
	return text
}

// answer shows a text for the owner on a page of its own.
func answer(w http.ResponseWriter, text string, err error) {
	if err != nil {
		text = strings.TrimSpace(text + "\n" + err.Error())
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte("<!doctype html><meta charset=utf-8><title>GemFingers</title><pre style='white-space:pre-wrap;font-size:15px'>" +
		html.EscapeString(text) + "</pre><p><a href='/web'>" + html.EscapeString(i18n.T("web.back", nil)) + "</a></p>"))
}

// action does something for the owner and returns to the console.
func (g *Gate) action(do func(r *http.Request) error) http.HandlerFunc {
	return g.owned(func(w http.ResponseWriter, r *http.Request) {
		if err := do(r); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, "/web", http.StatusSeeOther)
	})
}

// owned is a POST that only a signed-in owner can cause from this page.
func (g *Gate) owned(next http.HandlerFunc) http.HandlerFunc {
	return sameOrigin(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !g.allow(r) {
			http.Redirect(w, r, "/web/login", http.StatusSeeOther)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
		_ = r.ParseForm()
		next(w, r)
	})
}

func (g *Gate) allow(r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	if err != nil || c.Value == "" {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	found, ok := g.sessions[c.Value]
	now := time.Now()
	if ok && (found.expires.Before(now) || found.awake.Before(now)) {
		delete(g.sessions, c.Value)
		return false
	}
	return ok && found.host == r.Host && found.direct == direct(r)
}

func (g *Gate) issue(r *http.Request) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now().Round(0) // The monotonic part stands still while the computer sleeps.
	for key, found := range g.sessions {
		if found.expires.Before(now) {
			delete(g.sessions, key)
		}
	}
	for len(g.sessions) >= maxSessions {
		for key := range g.sessions {
			delete(g.sessions, key)
			break
		}
	}
	buf := make([]byte, 24)
	_, _ = rand.Read(buf)
	token := base64.RawURLEncoding.EncodeToString(buf)
	g.sessions[token] = session{expires: now.Add(sessionTTL), awake: time.Now().Add(sessionTTL), host: r.Host, direct: direct(r)}
	return token
}

func shortID(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return string([]rune(s)[:maxRunes])
}

func localHost(host string) bool {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
}
