package server

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// After Ctrl+S a terminal takes no text. The requests go on, and the file has all of them.
func TestATerminalThatTakesNoTextStopsNoRequest(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMFINGERS_HOME", home)
	t.Setenv("GEMFINGERS_REQUEST_LOG", "")
	read, write := io.Pipe() // A write waits until somebody reads.
	sink := newRequestLogSink(0)
	sink.screen = &terminal{out: write}
	handler := withRequestLogSink(http.NotFoundHandler(), sink)
	done := make(chan bool)
	go func() {
		for i := range 20 {
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, fmt.Sprint("/n", i), nil))
		}
		for range maxLines + 30 {
			sink.screen.print("more")
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the requests wait for the terminal")
	}
	if raw, err := os.ReadFile(filepath.Join(home, "requests.log")); err != nil || strings.Count(string(raw), "\n") != 20 {
		t.Errorf("the file has %q %v", raw, err)
	}

	// The end of the server does not wait for it.
	start := time.Now()
	if sink.screen.drain(50 * time.Millisecond); time.Since(start) > 5*time.Second {
		t.Error("the end waits for the terminal")
	}

	// When it takes text again, the lines come in their order, and it says how many are missing.
	seen := make(chan string)
	go func() {
		raw, _ := io.ReadAll(read)
		seen <- string(raw)
	}()
	sink.screen.drain(10 * time.Second)
	sink.screen.print("last")
	sink.screen.drain(10 * time.Second) // As at the end of the server.
	_ = write.Close()
	text := <-seen
	if first, last := strings.Index(text, "/n0 "), strings.Index(text, "/n19 "); first < 0 || last < first || !strings.Contains(text, " lines are not here") || !strings.HasSuffix(text, "last\n") {
		t.Errorf("the terminal shows %.300s ... %q", text, text[max(0, len(text)-200):])
	}
}
