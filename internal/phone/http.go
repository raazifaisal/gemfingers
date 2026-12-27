package phone

import (
	"bytes"
	"cmp"
	_ "embed"
	"encoding/json"
	"errors"
	"html/template"
	"mime"
	"net/http"
	"strings"

	"gemfingers/internal/i18n"
	"gemfingers/internal/runtime"
	"gemfingers/internal/trust"
	"gemfingers/internal/web"
)

var (
	//go:embed page.html
	pageHTML string
	//go:embed page.js
	pageJS []byte
	//go:embed page.css
	pageCSS []byte

	pageTemplate = template.Must(template.New("page").Funcs(template.FuncMap{
		"t": func(key string) string { return i18n.T("phone."+key, nil) },
	}).Parse(pageHTML))
)

const manifest = `{"name":"GemFingers approvals","short_name":"Approvals","start_url":"/","scope":"/","display":"standalone","icons":[{"src":"/icon.png","sizes":"512x512","type":"image/png"}]}`

// Handler serves the page. It has no password and no cookie: the network lets
// the owner's devices look, and the passkey approves.
func (p *Page) Handler() http.Handler {
	mux := http.NewServeMux()
	file := func(path, kind string, body func() []byte) {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", kind)
			_, _ = w.Write(body())
		})
	}
	file("/page.js", "text/javascript; charset=utf-8", func() []byte { return pageJS })
	file("/page.css", "text/css; charset=utf-8", func() []byte { return pageCSS })
	file("/icon.png", "image/png", web.PNG)
	file("/manifest.webmanifest", "application/manifest+json", func() []byte { return []byte(manifest) })
	file("/enroll", "text/html; charset=utf-8", func() []byte { return render("enroll") })
	mux.HandleFunc("POST /enroll/challenge", answer(func(r *http.Request, in newPhone) (any, error) { return p.checkCode(in) }))
	mux.HandleFunc("POST /enroll/finish", answer(func(r *http.Request, in newPhone) (any, error) {
		text, err := p.addPhone(in, login(r))
		return map[string]string{"text": text}, err
	}))

	// All that shows or decides something is only for a login with a phone.
	owned := func(next func(s store, r *http.Request, in decision) (any, error)) func(*http.Request, decision) (any, error) {
		return func(r *http.Request, in decision) (any, error) {
			s, err := p.known()
			if err != nil {
				return nil, err
			}
			return next(s, r, in)
		}
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		if _, err := p.known(); err != nil {
			fail(w, err)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(render("approvals"))
	})
	state := owned(func(_ store, _ *http.Request, _ decision) (any, error) { return p.state(), nil })
	mux.HandleFunc("GET /state", func(w http.ResponseWriter, r *http.Request) {
		out, err := state(r, decision{})
		reply(w, out, err)
	})
	mux.HandleFunc("POST /challenge", answer(owned(func(s store, _ *http.Request, in decision) (any, error) { return p.challenge(s, in) })))
	mux.HandleFunc("POST /decide", answer(owned(func(s store, _ *http.Request, in decision) (any, error) {
		text, err := p.decide(s, in)
		return map[string]string{"text": text}, err
	})))
	return p.guard(http.NewCrossOriginProtection().Handler(mux))
}

func render(view string) []byte {
	var b bytes.Buffer
	_ = pageTemplate.Execute(&b, map[string]any{"View": view, "Language": i18n.Current()})
	return b.Bytes()
}

// guard is a filter in front of everything. The headers of Tailscale are true
// only for requests that come through Tailscale: another program on this Mac can
// write them too. So they are never the proof that the owner approves.
func (p *Page) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; manifest-src 'self'; frame-ancestors 'none'; form-action 'none'; base-uri 'none'")
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		p.mu.Lock()
		address := p.address
		p.mu.Unlock()
		s, err := loadStore()
		_, public := r.Header["Tailscale-Funnel-Request"]
		who := login(r)
		switch {
		case address == "" || r.Host != address || public || who == "":
			http.Error(w, i18n.T("phone.not_here", nil), http.StatusForbidden)
		case err != nil:
			fail(w, refuse(http.StatusInternalServerError, "phone.broken"))
		case len(s.Phones) > 0 && p.isHost(s.Host) && who != s.Login:
			http.Error(w, i18n.T("phone.not_here", nil), http.StatusForbidden)
		default:
			r.Body = http.MaxBytesReader(w, r.Body, maxBody)
			next.ServeHTTP(w, r)
		}
	})
}

func (p *Page) isHost(host string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.host != "" && p.host == host
}

// login is the Tailscale user of a request, or empty when it is not clear.
func login(r *http.Request) string {
	if all := r.Header["Tailscale-User-Login"]; len(all) == 1 {
		return strings.TrimSpace(all[0])
	}
	return ""
}

// known returns the phones, or an error when there is none for this name.
func (p *Page) known() (store, error) {
	s, err := loadStore()
	if err != nil {
		return s, refuse(http.StatusInternalServerError, "phone.broken")
	}
	if len(s.Phones) == 0 || !p.isHost(s.Host) {
		return s, refuse(http.StatusForbidden, "phone.no_phone")
	}
	return s, nil
}

// answer reads JSON and nothing else. A page of another site can send a form
// without a question to this server, but not JSON.
func answer[T any](do func(r *http.Request, in T) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in T
		kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || kind != "application/json" {
			fail(w, refuse(http.StatusUnsupportedMediaType, "phone.bad_request"))
			return
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			fail(w, refuse(http.StatusBadRequest, "phone.bad_request"))
			return
		}
		out, err := do(r, in)
		reply(w, out, err)
	}
}

func reply(w http.ResponseWriter, out any, err error) {
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func fail(w http.ResponseWriter, err error) {
	var known refusal
	if errors.As(err, &known) {
		http.Error(w, known.text, known.status)
		return
	}
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

type state struct {
	Level    string   `json:"level"`
	Stops    string   `json:"stops,omitempty"` // What a change to Look ends.
	Levels   []thing  `json:"levels"`
	Requests []thing  `json:"requests"`
	Steps    []string `json:"steps,omitempty"` // What Gemini does now, the newest step first.
}

// steps are the last calls of Gemini.
func (p *Page) steps() (lines []string) {
	const most = 8
	for _, step := range p.rt.Steps() {
		if len(lines) == most {
			break
		}
		mark := "✓"
		switch {
		case step.End.IsZero():
			mark = "▸"
		case step.Failed:
			mark = "✗"
		}
		text := strings.Join(strings.Fields(p.rt.ForLog(cmp.Or(step.Text, step.Tool))), " ")
		if letters := []rune(text); len(letters) > 140 {
			text = string(letters[:139]) + "…"
		}
		lines = append(lines, mark+" "+step.Start.Local().Format("15:04:05")+" "+trust.Visible([]byte(text)))
	}
	return lines
}

func (p *Page) state() state {
	now, until := p.rt.Level()
	s := state{Levels: p.levels(), Requests: p.requests(), Steps: p.steps(), Level: i18n.T("phone.level_"+now.String(), nil)}
	if !until.IsZero() {
		s.Level += ", " + p.left(until)
	}
	if n := len(p.rt.StoppedBy(runtime.Look)); n > 0 {
		s.Stops = i18n.T("phone.stops", map[string]any{"count": n})
	}
	return s
}
