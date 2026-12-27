package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/term"

	"gemfingers/internal/auth"
	"gemfingers/internal/config"
	"gemfingers/internal/logfile"
)

const (
	requestLogName = "requests.log"
	maxLoggedField = 120 // Bytes in the log, so that a long value does not push out the rest.
	maxLoggedLine  = 500
)

// statusCapture records the response status and a small prefix of the body
// for diagnostics without altering what the client receives.
type statusCapture struct {
	http.ResponseWriter
	status int
	buf    bytes.Buffer
}

func (w *statusCapture) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusCapture) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if w.buf.Len() < 4096 {
		w.buf.Write(p)
	}
	return w.ResponseWriter.Write(p)
}

// Flush forwards streaming (SSE) responses without buffering them.
func (w *statusCapture) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusCapture) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// requestLogSink stores one line for each request, at a limited rate, and shows it
// in the terminal. Anybody who knows the address can cause a line, so without a
// limit a flood would write to the disk without end: at most one line in 10 seconds
// for requests without a login, after the first 200.
type requestLogSink struct {
	mu       sync.Mutex
	file     *logfile.File
	maxBytes int64
	lines    *auth.Limiter // For requests with a login.
	others   *auth.Limiter
	skipped  int
	screen   *terminal // Nil without a terminal: nothing shortens a file such as nohup.out.
}

var defaultRequestLog = newRequestLogSink(0)

func newRequestLogSink(maxBytes int64) *requestLogSink {
	s := &requestLogSink{maxBytes: maxBytes, lines: auth.NewLimiter(200, 500*time.Millisecond), others: auth.NewLimiter(200, 10*time.Second)}
	if term.IsTerminal(int(os.Stdout.Fd())) {
		s.screen = screen
	}
	return s
}

func requestLogDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("GEMFINGERS_REQUEST_LOG"))) {
	case "0", "false", "off", "no":
		return true
	default:
		return false
	}
}

// logSafe makes text from a sender safe for one line in a log and in a terminal:
// a limited length, and only characters that can be seen.
func logSafe(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if b.Len() >= maxLoggedField {
			b.WriteString("...")
			break
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			fmt.Fprintf(&b, "\\x%02x", s[i])
			i++
			continue
		}
		if unicode.IsPrint(r) {
			b.WriteRune(r)
		} else {
			b.WriteString(strings.Trim(strconv.QuoteRune(r), "'"))
		}
		i += size
	}
	return b.String()
}

func (s *requestLogSink) log(line string, login bool) {
	if requestLogDisabled() {
		return
	}
	if len(line) > maxLoggedLine {
		line = strings.ToValidUTF8(line[:maxLoggedLine-3], "") + "..."
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	lines := s.others
	if login {
		lines = s.lines
	}
	if !lines.Take() {
		s.skipped++
		return
	}
	if s.skipped > 0 {
		line = fmt.Sprintf("[HTTP] %d requests were not logged, because there were too many\n%s", s.skipped, line)
		s.skipped = 0
	}
	if s.screen != nil {
		s.screen.print(line)
	}
	path := filepath.Join(config.Dir(), requestLogName)
	if s.file == nil || s.file.Path != path {
		if s.file != nil {
			_ = s.file.Close()
		}
		s.file = &logfile.File{Path: path, Max: s.maxBytes}
	}
	_, _ = s.file.Write([]byte(line + "\n"))
}

// withRequestLog logs one line per HTTP request for remote mode, to the terminal
// and to ~/.gemfingers/requests.log. Secrets (tokens, passwords, codes) are never
// logged; only the auth scheme, status, and OAuth error codes are included.
func withRequestLog(next http.Handler) http.Handler {
	return withRequestLogSink(next, defaultRequestLog)
}

func withRequestLogSink(next http.Handler, sink *requestLogSink) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		cap := &statusCapture{ResponseWriter: w}
		authFlag := "none"
		if h := r.Header.Get("Authorization"); h != "" {
			switch {
			case strings.HasPrefix(h, "Bearer "):
				authFlag = "bearer"
			case strings.HasPrefix(h, "Basic "):
				authFlag = "basic"
			default:
				authFlag = "other"
			}
		}
		q := r.URL.Query()
		extra := ""
		if client := q.Get("client_id"); client != "" {
			extra += " client=" + logSafe(client)
		}
		if errParam := q.Get("error"); errParam != "" {
			extra += " err=" + logSafe(errParam)
		}
		// For OAuth endpoints, peek the form/JSON body for key fields (no secrets).
		if r.Method == http.MethodPost && (r.URL.Path == "/token" || r.URL.Path == "/revoke" || r.URL.Path == "/register" || r.URL.Path == "/oauth/approve") {
			if body, err := io.ReadAll(io.LimitReader(r.Body, 64*1024)); err == nil {
				r.Body = io.NopCloser(bytes.NewReader(body))
				vals, _ := url.ParseQuery(string(body))
				get := func(k string) string {
					if v := vals.Get(k); v != "" {
						return v
					}
					var m map[string]any
					if json.Unmarshal(body, &m) == nil {
						if s, ok := m[k].(string); ok {
							return s
						}
					}
					return ""
				}
				if gt := get("grant_type"); gt != "" {
					extra += " grant=" + logSafe(gt)
				}
				if cid := get("client_id"); cid != "" {
					extra += " cid=" + logSafe(cid)
				}
				if ru := get("redirect_uri"); ru != "" {
					extra += " redirect=" + logSafe(ru)
				}
			}
		}
		next.ServeHTTP(cap, r)
		status := cap.status
		if status == 0 {
			status = http.StatusOK
		}
		if status == http.StatusNoContent && r.Method == http.MethodGet && r.URL.Path == "/oauth/approve" {
			return // An open page asks every 2 seconds whether the owner has answered.
		}
		line := fmt.Sprintf("[HTTP] %s %s %s -> %d (%s) auth=%s%s",
			start.Format("15:04:05.000"), logSafe(r.Method), logSafe(r.URL.Path), status,
			time.Since(start).Round(time.Microsecond), authFlag, extra)
		if status >= 300 && status < 400 {
			if loc := cap.Header().Get("Location"); loc != "" {
				if u, err := url.Parse(loc); err == nil {
					keys := make([]string, 0)
					for k := range u.Query() {
						keys = append(keys, k)
					}
					line += " loc=" + logSafe(u.Scheme+"://"+u.Host+u.Path+"?["+strings.Join(keys, ",")+"]")
				} else {
					line += " loc=" + logSafe(loc)
				}
			}
		}
		if status >= 400 {
			body := cap.buf.String()
			if i := strings.Index(body, `"error"`); i >= 0 {
				end := i + 60
				if end > len(body) {
					end = len(body)
				}
				line += " resp=" + logSafe(body[i:end])
			}
		}
		// Only a good token gets past the 401 of /mcp. The preflight of a browser needs none.
		login := authFlag == "bearer" && (r.URL.Path == "/mcp" || r.URL.Path == "/mcp/") && r.Method != http.MethodOptions &&
			status != http.StatusUnauthorized && status != http.StatusForbidden
		sink.log(line, login)
	})
}
