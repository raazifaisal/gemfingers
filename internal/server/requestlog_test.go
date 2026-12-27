package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type flushRecorder struct {
	*httptest.ResponseRecorder
	flushed int
}

func (f *flushRecorder) Flush() { f.flushed++ }

func TestRequestLogRedactsSecretsAndEscapesNewlines(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMFINGERS_HOME", home)
	t.Setenv("GEMINI_SPACE_HOME", "")
	t.Setenv("GEMFINGERS_REQUEST_LOG", "")

	sink := newRequestLogSink(0)
	handler := withRequestLogSink(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			http.Redirect(w, r, "https://client.example/cb?code=secret-code&state=xyz", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
	}), sink)

	req := httptest.NewRequest(http.MethodPost, "/token?client_id=abc%0a[HTTP]+injected&error=bad%0dline", strings.NewReader("grant_type=authorization_code&client_id=cid%0aevil&redirect_uri=https%3A%2F%2Fapp%2Fcb%0A&code=super-secret&password=hunter2"))
	req.Header.Set("Authorization", "Bearer super-secret-token")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	raw, err := os.ReadFile(filepath.Join(home, "requests.log"))
	if err != nil {
		t.Fatal(err)
	}
	line := string(raw)
	if strings.Contains(line, "super-secret") || strings.Contains(line, "hunter2") || strings.Contains(line, "secret-code") {
		t.Fatalf("secret leaked into log: %q", line)
	}
	if !strings.Contains(line, "auth=bearer") {
		t.Fatalf("expected auth scheme only: %q", line)
	}
	if strings.Count(strings.TrimSuffix(line, "\n"), "\n") != 0 {
		t.Fatalf("log injection created extra lines: %q", line)
	}
	if !strings.Contains(line, `\n`) {
		t.Fatalf("expected escaped newline in %q", line)
	}
}

func TestRequestLogUnparseableLocationEscapesControls(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMFINGERS_HOME", home)
	t.Setenv("GEMFINGERS_REQUEST_LOG", "")
	sink := newRequestLogSink(0)
	handler := withRequestLogSink(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://[::1\nInjected")
		w.WriteHeader(http.StatusFound)
	}), sink)
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/authorize", nil))
	raw, err := os.ReadFile(filepath.Join(home, "requests.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "\nInjected") {
		t.Fatalf("unparseable Location injected a newline: %q", raw)
	}
}

func TestRequestLogFlushPassthrough(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	t.Setenv("GEMFINGERS_REQUEST_LOG", "0")
	sink := newRequestLogSink(0)
	handler := withRequestLogSink(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("statusCapture must implement http.Flusher")
		}
		_, _ = w.Write([]byte("chunk"))
		flusher.Flush()
	}), sink)
	rec := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/mcp", nil))
	if rec.flushed != 1 {
		t.Fatalf("Flush calls = %d", rec.flushed)
	}
	if rec.Body.String() != "chunk" {
		t.Fatalf("body %q", rec.Body.String())
	}
}

func TestRequestLogRotatesAndHonorsToggle(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMFINGERS_HOME", home)
	t.Setenv("GEMFINGERS_REQUEST_LOG", "")
	sink := newRequestLogSink(80)
	handler := withRequestLogSink(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), sink)
	for i := 0; i < 8; i++ {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))
	}
	if _, err := os.Stat(filepath.Join(home, "requests.log.1")); err != nil {
		t.Fatalf("expected rotated backup: %v", err)
	}

	t.Setenv("GEMFINGERS_REQUEST_LOG", "0")
	disabledHome := t.TempDir()
	t.Setenv("GEMFINGERS_HOME", disabledHome)
	disabled := newRequestLogSink(0)
	withRequestLogSink(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), disabled).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if _, err := os.Stat(filepath.Join(disabledHome, "requests.log")); !os.IsNotExist(err) {
		t.Fatalf("toggle should skip file logging, stat err=%v", err)
	}
}

// logOf sends requests through a new log and returns what the file and the terminal got.
func logOf(t *testing.T, onScreen bool, status int, count int, request func() *http.Request) (file, shown string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("GEMFINGERS_HOME", home)
	sink := newRequestLogSink(0)
	var out strings.Builder
	if sink.screen = nil; onScreen {
		sink.screen = &terminal{out: &out}
	}
	handler := withRequestLogSink(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }), sink)
	for range count {
		handler.ServeHTTP(httptest.NewRecorder(), request())
	}
	if sink.screen != nil {
		sink.screen.drain(10 * time.Second)
	}
	raw, _ := os.ReadFile(filepath.Join(home, requestLogName))
	return string(raw), out.String()
}

// Three characters of a stranger became six bytes in the log, in five places.
func TestOneRequestIsOneShortLine(t *testing.T) {
	t.Setenv("GEMFINGERS_REQUEST_LOG", "")
	long := strings.Repeat("%01", 300)
	form := "grant_type=" + long + "&client_id=" + long + "&redirect_uri=" + long
	file, shown := logOf(t, true, http.StatusUnauthorized, 1, func() *http.Request {
		return httptest.NewRequest(http.MethodPost, "/token?client_id="+long+"&error="+long, strings.NewReader(form))
	})
	if len(file) > maxLoggedLine+1 || file != shown || !strings.Contains(file, "POST /token -> 401 ") {
		t.Errorf("%d bytes in the file, %d in the terminal: %.200q", len(file), len(shown), file)
	}
	file, _ = logOf(t, false, http.StatusNotFound, 1, func() *http.Request {
		return httptest.NewRequest(http.MethodGet, "/"+long+"?client_id="+long, nil)
	})
	if len(file) > maxLoggedLine+1 || !strings.Contains(file, " -> 404 ") || !strings.Contains(file, "auth=none") {
		t.Errorf("a long path hides the rest, %d bytes: %.600q", len(file), file)
	}
}

func TestRequestLinesGoOnlyToATerminal(t *testing.T) {
	get := func() *http.Request { return httptest.NewRequest(http.MethodGet, "/healthz", nil) }
	t.Setenv("GEMFINGERS_REQUEST_LOG", "off")
	if file, shown := logOf(t, true, http.StatusOK, 3, get); file != "" || shown != "" {
		t.Errorf("switched off, but written: %q %q", file, shown)
	}
	t.Setenv("GEMFINGERS_REQUEST_LOG", "")
	if file, shown := logOf(t, true, http.StatusOK, 3, get); file == "" || shown != file {
		t.Errorf("the terminal shows %q, the file has %q", shown, file)
	}
	out, err := os.Create(filepath.Join(t.TempDir(), "nohup.out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	old := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = old }()
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	sink := newRequestLogSink(0)
	withRequestLogSink(http.NotFoundHandler(), sink).ServeHTTP(httptest.NewRecorder(), get())
	if info, err := out.Stat(); err != nil || info.Size() != 0 {
		t.Errorf("%d bytes went to a file that nothing shortens, %v", info.Size(), err)
	}
}

// A stranger can go on for days. The requests of Gemini are still logged then.
func TestStrangersGetFewLines(t *testing.T) {
	t.Setenv("GEMFINGERS_REQUEST_LOG", "")
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	sink := newRequestLogSink(0)
	sink.screen = nil
	status := http.StatusUnauthorized
	handler := withRequestLogSink(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }), sink)
	send := func(count int) (lines int) {
		for range count {
			r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
			r.Header.Set("Authorization", "Bearer x")
			handler.ServeHTTP(httptest.NewRecorder(), r)
		}
		raw, _ := os.ReadFile(filepath.Join(os.Getenv("GEMFINGERS_HOME"), requestLogName))
		return strings.Count(string(raw), "auth=bearer")
	}
	first := send(1000)
	time.Sleep(1200 * time.Millisecond)
	if more := send(1000) - first; first > 201 || more > 0 {
		t.Errorf("%d lines at once, and %d a second later", first, more)
	}
	status = http.StatusOK
	if now := send(20) - first; now != 20 {
		t.Errorf("%d of 20 requests with a login are in the log", now)
	}
}

func TestLogSafeEscapesControls(t *testing.T) {
	got := logSafe("a\nb\rc\td\x00e")
	if got != `a\nb\rc\td\x00e` {
		t.Fatalf("got %q", got)
	}
	// A terminal obeys C1 controls, and direction marks change what the owner reads.
	if got := logSafe("/ok é 双 \u009b2J \u202e \u2028 \xff"); got != `/ok é 双 \u009b2J \u202e \u2028 \xff` {
		t.Fatalf("got %q", got)
	}
}
