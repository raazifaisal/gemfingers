package oauth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// browser keeps cookies as a browser does.
type browser struct {
	l       *lab
	cookies map[string]*http.Cookie
}

func (l *lab) browser() *browser { return &browser{l, map[string]*http.Cookie{}} }

func (b *browser) send(method, address string, form url.Values) *httptest.ResponseRecorder {
	b.l.Helper()
	target, err := url.Parse(address)
	if err != nil {
		b.l.Fatal(err)
	}
	r := httptest.NewRequest(method, address, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, cookie := range b.cookies {
		if strings.HasPrefix(target.Path, cookie.Path) {
			r.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
		}
	}
	w := httptest.NewRecorder()
	b.l.mux.ServeHTTP(w, r)
	b.keep(w)
	return w
}

func (b *browser) keep(w *httptest.ResponseRecorder) {
	for _, cookie := range w.Result().Cookies() {
		b.cookies[cookie.Name] = cookie
	}
}

// password sends a password from the page of a request.
func (b *browser) password(page, text string) *httptest.ResponseRecorder {
	b.l.Helper()
	return b.send(http.MethodPost, "/oauth/approve", url.Values{"txn": {mustQuery(page, "txn")}, "owner_token": {text}})
}

// ask presses Connect in Gemini, up to the page of this server. It returns the
// address of the page and the request as the owner sees it on his computer.
func (b *browser) ask(a app) (page string, asking Asking) {
	b.l.Helper()
	before := b.l.p.Asking()
	w := b.send(http.MethodGet, "/authorize?"+url.Values{
		"response_type": {"code"}, "client_id": {a.id}, "redirect_uri": {a.callback}, "state": {"st"},
		"code_challenge": {s256("verifier-1")}, "code_challenge_method": {"S256"},
	}.Encode(), nil)
	if w.Code != http.StatusFound {
		b.l.Fatalf("authorize %d %s", w.Code, w.Body)
	}
	for _, one := range b.l.p.Asking() {
		if !slices.Contains(before, one) {
			asking = one
		}
	}
	return strings.TrimPrefix(w.Header().Get("Location"), "https://space.example"), asking
}

// news is what the script of the page asks for. It reports whether the page must
// be loaded again.
func (b *browser) news(page string) bool {
	b.l.Helper()
	w := b.send(http.MethodGet, page+"&news=1", nil)
	if w.Code != http.StatusNoContent && w.Code != http.StatusOK || w.Body.Len() > 0 {
		b.l.Fatalf("news: %d %s", w.Code, w.Body)
	}
	return w.Code == http.StatusOK
}

// registerAs registers an app that sends its secret in one way.
func (l *lab) registerAs(method, callback string) app {
	l.Helper()
	body, _ := json.Marshal(map[string]any{"client_name": "Gemini", "token_endpoint_auth_method": method, "redirect_uris": []string{callback}})
	rec := post(l.mux, "/register", "application/json", string(body))
	var answer struct {
		ID     string `json:"client_id"`
		Secret string `json:"client_secret"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || rec.Code != http.StatusCreated || (answer.Secret == "") != (method == "none") {
		l.Fatalf("register %d %s", rec.Code, rec.Body)
	}
	return app{answer.ID, answer.Secret, callback}
}

func (l *lab) decide(a Asking, approve bool) string {
	l.Helper()
	text, err := l.p.Decide(a.ID, a.Code, approve)
	if err != nil {
		l.Fatalf("decide %s: %v", a.Code, err)
	}
	return text
}

const (
	password = `name="owner_token"`
	overText = "This request is over"
	// asksForNews is in the script of a page that waits for the answer to its code.
	asksForNews = "news=1"
)

// The address alone is enough: the app registers itself, the owner compares the
// code, and the page goes on. Then the mode is closed, and the tokens continue.
func TestConnectWithTheAddressOnly(t *testing.T) {
	for _, method := range []string{"none", "client_secret_post", "client_secret_basic"} {
		t.Run(method, func(t *testing.T) {
			l := newLab(t)
			old := l.pair()
			before := l.connect(old)
			l.clock.t = l.clock.t.Add(time.Second)

			openAuto(t, l.p)
			a, b := l.registerAs(method, redirectURI), l.browser()
			page, asking := b.ask(a)
			if !regexp.MustCompile(`^[A-HJKMNP-Z2-9]{4} [A-HJKMNP-Z2-9]{4}$`).MatchString(asking.Code) || asking.ID == "" || strings.Contains(page, asking.ID) ||
				asking.Host != "oauth-redirect.googleusercontent.com" || asking.Name != "Gemini" || !asking.Since.Equal(l.clock.t) {
				t.Fatalf("the request: %+v", asking)
			}
			w := b.send(http.MethodGet, page, nil)
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), asking.Code) || !strings.Contains(w.Body.String(), password) || !strings.Contains(w.Body.String(), redirectURI) {
				t.Fatalf("the page: %d %s", w.Code, w.Body)
			}
			if b.news(page) {
				t.Fatal("news before the owner decided")
			}
			if text := l.decide(asking, true); !strings.Contains(text, "Approved") {
				t.Errorf("the owner reads %q", text)
			}
			if len(l.p.Asking()) != 0 || len(l.p.codes) != 0 {
				t.Error("the request is still open, or a code exists before its browser came")
			}
			for range 3 { // Only the page itself goes on. The question does not use the approval up.
				if !b.news(page) {
					t.Fatal("no news after the approval")
				}
			}
			w = b.send(http.MethodGet, page, nil)
			target := w.Header().Get("Location")
			if w.Code != http.StatusSeeOther || !strings.HasPrefix(target, redirectURI+"?") || mustQuery(target, "state") != "st" {
				t.Fatalf("the page did not go on: %d %s", w.Code, target)
			}
			if again := b.send(http.MethodGet, page, nil).Header().Get("Location"); again != target {
				t.Errorf("a second load before the tokens leads to %q", again)
			}

			token := func(form url.Values) (int, Issued, string) {
				if method != "client_secret_basic" {
					form.Set("client_id", a.id)
				}
				if method == "client_secret_post" {
					form.Set("client_secret", a.secret)
				}
				rec := postToken(t, l.mux, form, a.id, a.secret, method == "client_secret_basic")
				var issued Issued
				_ = json.Unmarshal(rec.Body.Bytes(), &issued)
				return rec.Code, issued, rec.Body.String()
			}
			status, issued, body := token(tokenBody(mustQuery(target, "code"), ""))
			if status != http.StatusOK {
				t.Fatalf("token %d %s", status, body)
			}
			if !l.p.ValidAccess(before.AccessToken) {
				t.Fatal("the old connection ended before the new one was used")
			}
			if !l.p.ValidAccess(issued.AccessToken) || l.p.ValidAccess(before.AccessToken) || linesWith(*l.lines, "earlier one has ended") != 1 {
				t.Error("the new connection must take the place of the old one at its first request")
			}
			if _, ok := l.p.Client(old.id); ok {
				t.Error("the ID of the old connection is still there")
			}
			if w := b.send(http.MethodGet, page, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), overText) {
				t.Errorf("the page after the login: %d %s", w.Code, w.Body)
			}
			if _, open := l.p.PairingOpen(); open || l.metadata()["registration_endpoint"] != nil {
				t.Error("the mode is still open")
			}
			for i := range 2 {
				l.clock.t = l.clock.t.Add(PairingTime * 5)
				status, next, body := token(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {issued.RefreshToken}})
				if status != http.StatusOK || !l.p.ValidAccess(next.AccessToken) {
					t.Fatalf("refresh %d after the mode closed: %d %s", i, status, body)
				}
				l.restart()
			}
			if method != "none" {
				a.secret = "wrong"
				if status, _, _ := token(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {issued.RefreshToken}}); status != http.StatusUnauthorized {
					t.Errorf("a refresh with a wrong secret: %d", status)
				}
			}
			if got := fmt.Sprint(l.metadata()["token_endpoint_auth_methods_supported"]); strings.Contains(got, "none") != (method == "none") {
				t.Errorf("the methods in the metadata: %s", got)
			}

			// And the other way round: an ID and a secret replace the app that registered itself.
			l.clock.t = l.clock.t.Add(time.Second)
			l.connect(l.pair())
			if _, ok := l.p.Client(a.id); ok {
				t.Error("the app that registered itself is still connected")
			}
		})
	}
}

// A stranger asks at the same time as the owner. He gets nothing.
func TestAStrangerWhoAsksAtTheSameTime(t *testing.T) {
	l := newLab(t)
	openAuto(t, l.p)
	mine, his := l.browser(), l.browser()
	myApp, hisApp := l.registerAs("none", redirectURI), l.registerAs("none", strangerURI)
	hisPage, hisAsking := his.ask(hisApp)
	page, asking := mine.ask(myApp)
	if asking.Code == hisAsking.Code || asking.ID == hisAsking.ID {
		t.Fatal("two requests look the same")
	}
	if all := l.p.Asking(); len(all) != 2 || all[0].ID != hisAsking.ID || all[1].ID != asking.ID {
		t.Fatalf("the oldest one must be first: %+v", all)
	}

	// He sends the owner the address of his page, or opens the one of the owner.
	for name, w := range map[string]*httptest.ResponseRecorder{
		"his page in the browser of the owner": mine.send(http.MethodGet, hisPage, nil),
		"the page of the owner in his browser": his.send(http.MethodGet, page, nil),
	} {
		if text := w.Body.String(); strings.Contains(text, asking.Code) || strings.Contains(text, hisAsking.Code) || strings.Contains(text, "<script") || !strings.Contains(text, "another browser") {
			t.Errorf("%s shows a code, or does not say why not:\n%s", name, text)
		}
	}

	// The code of one request does not approve the other one.
	for _, wrong := range []Asking{{ID: hisAsking.ID, Code: asking.Code}, {ID: asking.ID, Code: hisAsking.Code}, {ID: asking.ID}, {ID: "x", Code: asking.Code}, {}, {Code: "ABCD"}} {
		for _, approve := range []bool{true, false} {
			if text, err := l.p.Decide(wrong.ID, wrong.Code, approve); err == nil {
				t.Errorf("%+v was accepted: %s", wrong, text)
			}
		}
	}
	if len(l.p.Asking()) != 2 || len(l.p.clients) != 0 {
		t.Fatal("a wrong answer has changed something")
	}

	l.decide(asking, true)
	if his.news(page) || mine.news(hisPage) != true { // Mine shows that his request is over.
		t.Error("a browser without the cookie learns that the request was approved")
	}
	w := his.send(http.MethodGet, page, nil)
	if w.Code != http.StatusOK || w.Header().Get("Location") != "" || strings.Contains(w.Body.String(), asking.Code) {
		t.Fatalf("the page went on in another browser: %d %s", w.Code, w.Body)
	}
	if w := his.send(http.MethodPost, "/oauth/approve", url.Values{"txn": {mustQuery(page, "txn")}, "owner_token": {"guess"}}); w.Code == http.StatusSeeOther {
		t.Fatal("a wrong password in another browser leads on")
	}
	if w := his.send(http.MethodGet, hisPage, nil); !strings.Contains(w.Body.String(), overText) || !his.news(hisPage) {
		t.Errorf("the stranger does not see that it is over: %s", w.Body)
	}
	if _, err := l.p.Decide(hisAsking.ID, hisAsking.Code, true); err == nil {
		t.Error("a second request was approved in the same pairing")
	}
	if _, err := l.p.Decide(asking.ID, asking.Code, true); err == nil {
		t.Error("one approval worked two times")
	}
	if rec := l.authorize(hisApp, nil); rec.Code != http.StatusForbidden {
		t.Errorf("the stranger asks again: %d", rec.Code)
	}
	if rec := post(l.mux, "/register", "application/json", `{"redirect_uris":["`+strangerURI+`"]}`); rec.Code != http.StatusForbidden {
		t.Errorf("a registration after the approval: %d", rec.Code)
	}
	if status, _, _ := l.token(hisApp, tokenBody("x", "")); status == http.StatusOK {
		t.Error("the stranger got tokens")
	}
	target := mine.send(http.MethodGet, page, nil).Header().Get("Location")
	if !strings.HasPrefix(target, redirectURI+"?") {
		t.Fatalf("the access of the owner goes to %q", target)
	}
	// The code of the owner is worth nothing for another app.
	if status, _, _ := l.token(hisApp, tokenBody(mustQuery(target, "code"), "")); status == http.StatusOK {
		t.Error("the stranger used the code of the owner")
	}
	l.exchange(myApp, mustQuery(target, "code"))
}

// A stranger sends the owner the address of his page, and the owner types the password
// there. It counts only in the browser that asked, also for a request without a code.
func TestThePasswordCountsOnlyInTheBrowserThatAsked(t *testing.T) {
	for name, others := range map[string]int{"with a code": 0, "without a code": maxAsking} {
		t.Run(name, func(t *testing.T) {
			l := newLab(t)
			before := l.connect(l.pair())
			l.clock.t = l.clock.t.Add(time.Second)
			openAuto(t, l.p)
			program, his := l.browser(), l.registerAs("none", strangerURI)
			for range others {
				l.browser().ask(his)
			}
			page, asking := program.ask(his)
			if (asking.Code == "") != (others > 0) {
				t.Fatalf("the request: %+v", asking)
			}
			owner := l.browser()
			w := owner.send(http.MethodGet, page, nil)
			if text := w.Body.String(); w.Code != http.StatusOK || !strings.Contains(text, "another browser") || strings.Contains(text, "<form") || strings.Contains(text, "If you approve") || strings.Contains(text, password) || strings.Contains(text, "<script") {
				t.Errorf("the page in the browser of the owner: %d\n%s", w.Code, text)
			}
			w = owner.password(page, "owner-password-ok")
			if text := w.Body.String(); w.Code != http.StatusForbidden || w.Header().Get("Location") != "" || !strings.Contains(text, "another browser") || strings.Contains(text, password) {
				t.Errorf("the password in another browser: %d %s\n%s", w.Code, w.Header().Get("Location"), text)
			}
			w = program.send(http.MethodGet, page, nil)
			if w.Code != http.StatusOK || w.Header().Get("Location") != "" {
				t.Errorf("the program of the stranger goes on: %d %s", w.Code, w.Header().Get("Location"))
			}
			if len(l.p.codes) != 0 || len(l.p.clients) != 1 || l.p.Approved() || !l.p.ValidAccess(before.AccessToken) {
				t.Error("something was approved, or the connection of the owner has ended")
			}
		})
	}
}

// Somebody who knows the address of the page cannot end the request with wrong
// passwords, and he cannot use up the tries.
func TestWrongPasswordsInAnotherBrowserChangeNothing(t *testing.T) {
	l := newLab(t)
	openAuto(t, l.p)
	b := l.browser()
	page, _ := b.ask(l.registerAs("none", redirectURI))
	for range 40 {
		if w := l.browser().password(page, "wrong"); w.Code != http.StatusForbidden {
			t.Fatalf("a wrong password in another browser: %d", w.Code)
		}
	}
	for range 2 {
		if w := b.password(page, "wrong"); w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), password) {
			t.Fatalf("a mistake of the owner: %d %s", w.Code, w.Body)
		}
	}
	if w := b.password(page, "owner-password-ok"); w.Code != http.StatusSeeOther {
		t.Errorf("the password of the owner: %d %s", w.Code, w.Body)
	}
}

func TestTheCookieBelongsToOneRequest(t *testing.T) {
	l := newLab(t)
	openAuto(t, l.p)
	a, b := l.registerAs("none", redirectURI), l.browser()
	first, one := b.ask(a)
	for _, cookie := range b.cookies {
		if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != "/oauth/approve" || cookie.MaxAge <= 0 || cookie.MaxAge > 15*60 || len(cookie.Value) < 32 {
			t.Errorf("the cookie: %+v", cookie)
		}
		for _, item := range l.p.pending {
			if strings.Contains(fmt.Sprintf("%+v", *item), cookie.Value) {
				t.Error("the server keeps the value of the cookie and not only its hash")
			}
		}
	}
	second, two := b.ask(a) // The owner presses Connect again. Both tabs are open.
	if len(b.cookies) != 2 || one.Code == two.Code {
		t.Fatalf("%d cookies for two requests", len(b.cookies))
	}
	for page, asking := range map[string]Asking{first: one, second: two} {
		if w := b.send(http.MethodGet, page, nil); !strings.Contains(w.Body.String(), asking.Code) {
			t.Errorf("a page does not show its code %s:\n%s", asking.Code, w.Body)
		}
	}
	// The value of one cookie under the name of the other one.
	var names []string
	for name := range b.cookies {
		names = append(names, name)
	}
	wrong := l.browser()
	for i, name := range names {
		value := *b.cookies[names[1-i]]
		value.Name = name
		wrong.cookies[name] = &value
	}
	l.decide(two, true)
	if w := wrong.send(http.MethodGet, second, nil); w.Code != http.StatusOK || wrong.news(second) {
		t.Errorf("the cookie of the first request opens the second one: %d", w.Code)
	}
	if w := b.send(http.MethodGet, first, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), overText) {
		t.Errorf("the first request goes on with the approval of the second: %d", w.Code)
	}
	if w := b.send(http.MethodGet, second, nil); w.Code != http.StatusSeeOther {
		t.Errorf("the approved request does not go on: %d", w.Code)
	}
}

func TestADeniedRequest(t *testing.T) {
	l := newLab(t)
	openAuto(t, l.p)
	a, b := l.registerAs("none", redirectURI), l.browser()
	page, asking := b.ask(a)
	if text := l.decide(asking, false); !strings.Contains(text, "Denied") {
		t.Errorf("the owner reads %q", text)
	}
	if !b.news(page) {
		t.Error("the page does not hear of it")
	}
	w := b.send(http.MethodGet, page, nil)
	if text := w.Body.String(); w.Code != http.StatusOK || !strings.Contains(text, "was denied") || strings.Contains(text, password) || strings.Contains(text, "<script") {
		t.Errorf("the page after a denial: %d %s", w.Code, text)
	}
	if _, err := l.p.Approve(mustQuery(page, "txn"), "owner-password-ok"); err == nil {
		t.Error("the password approves a request that the owner denied")
	}
	if _, err := l.p.Decide(asking.ID, asking.Code, true); err == nil {
		t.Error("a denied request was approved")
	}
	// The mode is still open, because it can have been the request of a stranger.
	page, asking = b.ask(a)
	l.decide(asking, true)
	if w := b.send(http.MethodGet, page, nil); w.Code != http.StatusSeeOther {
		t.Errorf("the next request: %d", w.Code)
	}
}

func TestAnApprovalAfterTheEnd(t *testing.T) {
	for name, end := range map[string]func(l *lab){
		"of the request":        func(l *lab) { l.clock.t = l.clock.t.Add(pendingTTL*time.Second + time.Second) },
		"of the mode":           func(l *lab) { l.p.pairing.until = l.clock.t.Add(-time.Second) },
		"another way":           func(l *lab) { l.pair() },
		"everything is revoked": func(l *lab) { _, _ = l.p.RevokeAll() },
		"a restart":             func(l *lab) { l.restart(); openAuto(t, l.p) },
	} {
		t.Run(name, func(t *testing.T) {
			l := newLab(t)
			openAuto(t, l.p)
			b := l.browser()
			page, asking := b.ask(l.registerAs("none", redirectURI))
			end(l)
			if len(l.p.Asking()) != 0 {
				t.Error("the request is still in the list")
			}
			if _, err := l.p.Decide(asking.ID, asking.Code, true); err == nil {
				t.Error("it was approved")
			}
			if _, err := l.p.Decide("", asking.Code, true); err == nil {
				t.Error("it was approved in the terminal")
			}
			if _, err := l.p.Approve(mustQuery(page, "txn"), "owner-password-ok"); err == nil {
				t.Error("it was approved with the password")
			}
			w := b.send(http.MethodGet, page, nil)
			if !b.news(page) || w.Code != http.StatusOK || !strings.Contains(w.Body.String(), overText) || strings.Contains(w.Body.String(), password) {
				t.Errorf("the page does not say it: %d %s", w.Code, w.Body)
			}
		})
	}
}

// A request that ended with the mode stays over when the owner opens the mode again. One
// that is still open stays open.
func TestAnEndedRequestDoesNotComeBack(t *testing.T) {
	l := newLab(t)
	openAuto(t, l.p)
	l.clock.t = l.clock.t.Add(8 * time.Minute)
	mine, his := l.browser(), l.browser()
	a := l.registerAs("none", redirectURI)
	page, one := mine.ask(a)
	hisPage, hisOne := his.ask(l.registerAs("none", strangerURI))
	l.clock.t = l.clock.t.Add(8 * time.Minute) // The mode is over, and the requests are younger than 10 minutes.
	if w := mine.send(http.MethodGet, page, nil); !strings.Contains(w.Body.String(), overText) || len(l.p.Asking()) != 0 {
		t.Fatal("the requests are not over at the end of the mode")
	}

	openAuto(t, l.p)
	if list := l.p.Asking(); len(list) != 0 {
		t.Errorf("requests of the time before are open again: %+v", list)
	}
	for _, old := range []Asking{one, hisOne} {
		if text, err := l.p.Decide(old.ID, old.Code, true); err == nil {
			t.Errorf("a request of the time before was approved: %s", text)
		}
	}
	for b, address := range map[*browser]string{mine: page, his: hisPage} {
		if w := b.send(http.MethodGet, address, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), overText) {
			t.Errorf("a page of the time before: %d %s", w.Code, w.Body)
		}
	}

	page, one = mine.ask(a)
	l.clock.t = l.clock.t.Add(time.Minute)
	openAuto(t, l.p) // Again, while the request is open.
	if list := l.p.Asking(); len(list) != 1 || list[0].Code != one.Code {
		t.Fatalf("the open request has gone: %+v", list)
	}
	l.decide(one, true)
	if w := mine.send(http.MethodGet, page, nil); w.Code != http.StatusSeeOther {
		t.Errorf("the approved request does not go on: %d %s", w.Code, w.Body)
	}
}

// The owner approves one second before the end, and the page asks after it.
func TestAnApprovedRequestSurvivesTheEndOfTheMode(t *testing.T) {
	l := newLab(t)
	openAuto(t, l.p)
	b := l.browser()
	page, asking := b.ask(l.registerAs("none", redirectURI))
	l.clock.t = l.clock.t.Add(pendingTTL*time.Second - time.Second)
	l.decide(asking, true)
	l.p.pairing.until = l.clock.t
	l.clock.t = l.clock.t.Add(5 * time.Second)
	if w := b.send(http.MethodGet, page, nil); w.Code != http.StatusSeeOther {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

// The owner approves, and chooses the other way before his browser goes on.
func TestAnApprovedRequestSurvivesTheOtherWay(t *testing.T) {
	l := newLab(t)
	openAuto(t, l.p)
	b, a := l.browser(), l.registerAs("none", redirectURI)
	page, asking := b.ask(a)
	l.decide(asking, true)
	l.pair()
	w := b.send(http.MethodGet, page, nil)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if issued := l.exchange(a, mustQuery(w.Header().Get("Location"), "code")); !l.p.ValidAccess(issued.AccessToken) {
		t.Error("the app has no access")
	}
}

// The owner approves, and then he ends everything before the browser or the app comes
// for the access.
func TestTheOwnerTakesAnApprovalBack(t *testing.T) {
	for name, end := range map[string]func(l *lab, a app){
		"revoke":     func(l *lab, _ app) { _, _ = l.p.RevokeAll() },
		"disconnect": func(l *lab, a app) { _ = l.p.Disconnect(a.id) },
	} {
		for _, late := range []bool{false, true} { // Has the browser gone on already?
			l := newLab(t)
			openAuto(t, l.p)
			a, b := l.registerAs("none", redirectURI), l.browser()
			page, asking := b.ask(a)
			l.decide(asking, true)
			code := "none"
			if late {
				code = mustQuery(b.send(http.MethodGet, page, nil).Header().Get("Location"), "code")
			}
			end(l, a)
			if w := b.send(http.MethodGet, page, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), overText) {
				t.Errorf("%s, %v: the page goes on: %d %s", name, late, w.Code, w.Header().Get("Location"))
			}
			form := tokenBody(code, "")
			form.Set("client_id", a.id)
			if w := postToken(t, l.mux, form, "", "", false); w.Code == http.StatusOK || len(l.p.grants) != 0 {
				t.Errorf("%s, %v: tokens after the end: %d %s", name, late, w.Code, w.Body)
			}
			if l.p.Approved() && name == "revoke" {
				t.Errorf("%s, %v: the panel would still wait for the app", name, late)
			}
		}
	}
}

// At most five codes, so that the owner can look at all of them. More requests can
// not push one of them out, and the password still works for each request.
func TestAtMostFiveCodes(t *testing.T) {
	l := newLab(t)
	openAuto(t, l.p)
	stranger := l.registerAs("none", strangerURI)
	for range maxAsking {
		l.browser().ask(stranger)
	}
	before := l.p.Asking()
	b := l.browser()
	page, asking := b.ask(l.registerAs("none", redirectURI))
	if len(before) != maxAsking || asking.ID != "" || !slices.Equal(l.p.Asking(), before) {
		t.Fatalf("%d codes, and then %+v", len(before), l.p.Asking())
	}
	w := b.send(http.MethodGet, page, nil)
	if text := w.Body.String(); !strings.Contains(text, "Too many apps ask") || !strings.Contains(text, password) || strings.Contains(text, asksForNews) || strings.Contains(text, "Or type") {
		t.Errorf("the page without a code:\n%s", text)
	}
	l.decide(before[0], false)
	if _, asking = b.ask(l.registerAs("none", redirectURI)); asking.ID == "" {
		t.Error("no code after the owner denied one")
	}
	w = b.password(page, "owner-password-ok")
	target := w.Header().Get("Location")
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(target, redirectURI+"?") {
		t.Errorf("the password for a request without a code: %d %s", w.Code, target)
	}
	if again := b.send(http.MethodGet, page, nil).Header().Get("Location"); again != target {
		t.Errorf("a second load leads to %q", again)
	}
}

// The second way on the same page.
func TestThePasswordOnThePageWithTheCode(t *testing.T) {
	l := newLab(t)
	openAuto(t, l.p)
	a, b := l.registerAs("none", redirectURI), l.browser()
	page, asking := b.ask(a)
	w := b.send(http.MethodPost, page, url.Values{"txn": {mustQuery(page, "txn")}, "owner_token": {"wrong"}})
	if text := w.Body.String(); w.Code != http.StatusUnauthorized || !strings.Contains(text, asking.Code) || !strings.Contains(text, "not accepted") || !strings.Contains(text, "<script") {
		t.Fatalf("after a wrong password: %d %s", w.Code, text)
	}
	w = b.send(http.MethodPost, page, url.Values{"txn": {mustQuery(page, "txn")}, "owner_token": {"owner-password-ok"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("the password: %d", w.Code)
	}
	if _, err := l.p.Decide(asking.ID, asking.Code, true); err == nil {
		t.Error("the panel approves what the password has approved")
	}
	l.exchange(a, mustQuery(w.Header().Get("Location"), "code"))

	// An ID and a secret from the owner need no code.
	page, asking = b.ask(l.pair())
	if w := b.send(http.MethodGet, page, nil); asking.ID != "" || len(b.cookies) != 1 || strings.Contains(w.Body.String(), asksForNews) || strings.Contains(w.Body.String(), "Or type") || !strings.Contains(w.Body.String(), password) {
		t.Errorf("the page for an ID and a secret: %+v %s", asking, w.Body)
	}
}

// scriptOf is the script of a page. The policy must allow this one and no other.
func scriptOf(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	policy := w.Header().Get("Content-Security-Policy")
	found := regexp.MustCompile(`(?s)<script>(.*?)</script>`).FindAllStringSubmatch(w.Body.String(), -1)
	if len(found) != 1 || !strings.Contains(policy, "script-src '"+scriptHash(found[0][1])+"'; connect-src 'self'") || !strings.HasPrefix(policy, "default-src 'none'") || strings.Contains(policy, "form-action") {
		t.Fatalf("%d scripts, policy %q", len(found), policy)
	}
	return found[0][1]
}

// pretendPage is the part of a browser that the script of the page uses. Each line
// that it writes is one step: what the page did after it.
const pretendPage = `
const heard={},did=[];let tick=()=>{},answer=()=>{};
const on=(name,f)=>(heard[name]??=[]).push(f),fire=(name,e)=>(heard[name]??[]).forEach(f=>f(e));
globalThis.addEventListener=on;
globalThis.document={forms:[{txn:{value:"T"},addEventListener:on}],addEventListener:on};
globalThis.location={replace:to=>did.push("goes to "+to)};
globalThis.fetch=()=>{did.push("asks");return new Promise(r=>answer=status=>r({status}))};
globalThis.setInterval=f=>{tick=f};
const click=()=>{let sent=true;fire("submit",{preventDefault(){sent=false}});did.push(sent?"sends":"sends nothing")};
const step=async(name,f)=>{f();await new Promise(r=>setImmediate(r));console.log(name+": "+did.splice(0).join(", "))};
`

// The browser waits for the app after the right password, and the old page is still
// there. When it loads itself, or sends the form again, the login is cancelled.
func TestThePageDoesNotCancelTheLogin(t *testing.T) {
	t.Setenv("PATH", os.Getenv("PATH")+":/opt/homebrew/bin:/usr/local/bin")
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	l := newLab(t)
	manual, _ := l.browser().ask(l.pair())
	pages := map[string]*httptest.ResponseRecorder{"an ID and a secret": l.browser().send(http.MethodGet, manual, nil)}
	openAuto(t, l.p)
	a := l.registerAs("none", redirectURI)
	for range maxAsking + 1 {
		b, name := l.browser(), "with a code"
		page, asking := b.ask(a)
		if asking.Code == "" {
			name = "without a code"
		}
		pages[name] = b.send(http.MethodGet, page, nil)
	}
	for name, w := range pages {
		t.Run(name, func(t *testing.T) {
			run := func(steps, want string) {
				t.Helper()
				ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
				defer stop()
				out, err := exec.CommandContext(ctx, node, "-e", pretendPage+scriptOf(t, w)+"\n(async()=>{"+steps+"})()").CombinedOutput()
				if got := strings.TrimSpace(string(out)); err != nil || got != want {
					t.Errorf("%v\n%s\n--- want\n%s", err, got, want)
				}
			}
			run(`await step("click",click);await step("second click",click);
				await step("back to the old page",()=>fire("pageshow",{persisted:true}));await step("click",click)`,
				"click: sends\nsecond click: sends nothing\nback to the old page: \nclick: sends")
			if name != "with a code" {
				return
			}
			run(`await step("time",()=>tick());await step("no news",()=>answer(204));await step("time",()=>tick());await step("news",()=>answer(200));
				await step("time",()=>tick());await step("click",click)`,
				"time: asks\nno news: \ntime: asks\nnews: goes to ?txn=T\ntime: \nclick: sends nothing")
			run(`await step("time",()=>tick());await step("click",click);await step("news",()=>answer(200));
				await step("time",()=>tick());await step("the page is seen",()=>fire("visibilitychange"));
				await step("back to the old page",()=>fire("pageshow",{persisted:true}));await step("time",()=>tick())`,
				"time: asks\nclick: sends\nnews: \ntime: \nthe page is seen: \nback to the old page: \ntime: asks")
		})
	}
}

// The script of the page is the only one that may run, and nothing sends the
// browser to another server.
func TestThePolicyOfThePage(t *testing.T) {
	l := newLab(t)
	openAuto(t, l.p)
	b := l.browser()
	page, asking := b.ask(l.registerAs("none", redirectURI))
	scriptOf(t, b.send(http.MethodGet, page, nil))
	l.decide(asking, false)
	for _, address := range []string{page, "/oauth/approve?txn=x"} {
		if policy := b.send(http.MethodGet, address, nil).Header().Get("Content-Security-Policy"); strings.Contains(policy, "script-src") {
			t.Errorf("a page without a script allows one: %q", policy)
		}
	}
}

// The owner types the code as he likes.
func TestTheCodeInTheTerminal(t *testing.T) {
	for name, form := range map[string]func(string) string{
		"as shown": func(s string) string { return s }, "small": strings.ToLower,
		"together": func(s string) string { return strings.ReplaceAll(s, " ", "") }, "hyphen": func(s string) string { return " " + strings.ReplaceAll(s, " ", "-") + "\n" },
	} {
		l := newLab(t)
		openAuto(t, l.p)
		_, asking := l.browser().ask(l.registerAs("none", redirectURI))
		if linesWith(*l.lines, "gemfingers pair --approve "+asking.Code) != 1 {
			t.Errorf("the terminal does not name the code: %q", *l.lines)
		}
		if text, err := l.p.Decide("", form(asking.Code), true); err != nil {
			t.Errorf("%s: %q %v", name, text, err)
		}
	}
}

// Gemini does not show why a registration failed, so the terminal does.
func TestTheTerminalSaysWhyARegistrationWasRefused(t *testing.T) {
	good := `"redirect_uris":["` + redirectURI + `"]`
	for body, want := range map[string]string{
		`{"token_endpoint_auth_method":"private_key_jwt",` + good + `}`:                                   `"private_key_jwt"`,
		`{"token_endpoint_auth_method":"\u001b[2J` + strings.Repeat("x", 5000) + `",` + good + `}`:        `\x1b[2J`,
		`{"client_name":"Gemini","redirect_uris":["https://oauth-redirect.googleusercontent.com/new/x"]}`: "oauth-redirect.googleusercontent.com/new/x",
		`{"client_name":"Gemini"}`: "no callback address",
		`{"redirect_uris":["` + strings.Repeat(redirectURI+`","`, maxRedirects) + redirectURI + `"]}`: "too many callback addresses",
		`{"client_name":"Gemini\u001b[2J",` + good + `}`:                                              "name",
		`{"client_name":"` + strings.Repeat("G", 10000) + `",` + good + `}`:                           "name",
		`not JSON`: "JSON",
	} {
		l := newLab(t)
		openAuto(t, l.p)
		for range 20 {
			if rec := post(l.mux, "/register", "application/json", body); rec.Code != http.StatusBadRequest {
				t.Errorf("%.80s: %d %s", body, rec.Code, rec.Body)
			}
		}
		if n := linesWith(*l.lines, want); n == 0 || n > 4 {
			t.Errorf("%.80s: %d lines with %q: %.300q", body, n, want, *l.lines)
		}
		for _, line := range *l.lines {
			if strings.ContainsAny(line, "\x1b\n") || len(line) > 1000 {
				t.Errorf("unsafe line: %.200q", line)
			}
		}
	}
}

// While the mode is closed, the terminal says only that. The reasons are for the app of
// the owner, and nobody uses up their lines before it comes.
func TestARegistrationWhileTheModeIsClosed(t *testing.T) {
	l := newLab(t)
	good := `"redirect_uris":["` + redirectURI + `"]`
	for range 6 {
		for _, body := range []string{`{"token_endpoint_auth_method":"x",` + good + `}`, "not JSON", `{` + good + `}`} {
			if rec := post(l.mux, "/register", "application/json", body); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "gemfingers pair --auto") {
				t.Errorf("%.40s: %d %s", body, rec.Code, rec.Body)
			}
		}
	}
	if len(*l.lines) != 1 || linesWith(*l.lines, "choose Gemini") != 1 {
		t.Errorf("the terminal: %q", *l.lines)
	}
	openAuto(t, l.p)
	a := l.registerAs("none", redirectURI)
	a.callback = "https://oauth-redirect.googleusercontent.com/new/form"
	if rec := l.authorize(a, nil); rec.Code != http.StatusBadRequest || linesWith(*l.lines, "/new/form") != 1 {
		t.Errorf("the owner does not see his refused address: %d %q", rec.Code, *l.lines)
	}
}

// Two connected apps of an older version have no time of creation. The first one
// that is used must not end the other.
func TestAppsOfAnOlderVersionDoNotReplaceEachOther(t *testing.T) {
	l := newLab(t)
	client := func(id string) map[string]any {
		return map[string]any{"client_id": id, "redirect_uris": []string{redirectURI}, "pinned_redirect_uri": redirectURI, "token_endpoint_auth_method": "none"}
	}
	grant := func(id string) map[string]any {
		return map[string]any{"client_id": id, "refresh": tokenHash(id + ".r"), "expires_at": 4102444800, "created_at": l.clock.t.Unix(), "access": map[string]any{tokenHash("access-" + id): 4102444800}}
	}
	l.writeState(map[string]any{
		"clients": map[string]any{"a": client("a"), "b": client("b")}, "grants": map[string]any{"a": grant("a"), "b": grant("b")},
	})
	if !l.p.ValidAccess("access-a") || !l.p.ValidAccess("access-b") {
		t.Fatal("an app of an older version ended the other one")
	}
	openAuto(t, l.p)
	b, a := l.browser(), l.registerAs("none", redirectURI)
	page, asking := b.ask(a)
	l.decide(asking, true)
	l.p.ValidAccess(l.exchange(a, mustQuery(b.send(http.MethodGet, page, nil).Header().Get("Location"), "code")).AccessToken)
	if l.p.ValidAccess("access-a") || l.p.ValidAccess("access-b") {
		t.Error("the new app did not take their place")
	}
}
