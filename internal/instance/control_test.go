package instance

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/config"
)

func TestControlNeedsTheTokenOfTheRunningServer(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	if _, err := Control("pair", nil); !errors.Is(err, ErrNoControl) {
		t.Fatalf("without a server: %v", err)
	}
	if err := Record(config.Config{Connect: "public", ListenPort: 7676}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	stop, err := ServeControl(func(command string, args url.Values) (string, error) {
		calls++
		if command != "pair" {
			return "", errors.New("unknown command " + command)
		}
		return "open for " + args.Get("redirect"), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("http.json: %v %v", info, err)
	}
	if text, err := Control("pair", url.Values{"redirect": {"https://a.example/r/x?y=1&z"}}); err != nil || text != "open for https://a.example/r/x?y=1&z" || calls != 1 {
		t.Fatalf("pair: %q %v, %d calls", text, err, calls)
	}
	// The owner sees the reason of the server, not "no server".
	if _, err := Control("other", nil); err == nil || errors.Is(err, ErrNoControl) || !strings.Contains(err.Error(), "unknown command other") {
		t.Fatalf("an error of the server: %v", err)
	}
	// A server of an older version answers "state" with such an error.
	if _, err := AskState(time.Second); err != ErrOldServer {
		t.Fatalf("an older server: %v", err)
	}
	calls = 0
	data, _ := os.ReadFile(path())
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	for _, header := range []string{"", "Bearer ", "Bearer wrong"} {
		req, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%v/pair", record["controlPort"]), nil)
		req.Header.Set("Authorization", header)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden || calls != 0 {
			t.Fatalf("header %q: status %d, %d calls", header, resp.StatusCode, calls)
		}
	}
	stop()
	if _, err := Control("pair", nil); !errors.Is(err, ErrNoControl) {
		t.Fatalf("after the server stopped: %v", err)
	}
}
