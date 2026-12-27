package instance

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"gemfingers/internal/auth"
)

// ErrNoControl means that no running server accepts owner commands.
var ErrNoControl = errors.New("no running server accepts owner commands")

// maxAnswer is the longest text that a command may return.
const maxAnswer = 64 << 10

// ServeControl lets the owner's commands in another terminal, such as
// "gemfingers pair", reach this server. run gets the name of the command and
// its arguments and returns the text for the owner.
//
// It listens on its own port on this computer, which no tunnel forwards, and
// accepts only a random token from http.json. Only the owner's account can read
// that file, and the file tools and sandboxed commands are kept out of it. The
// token ends with the server, so sending it to a reused port gives nothing away.
func ServeControl(run func(command string, args url.Values) (string, error)) (stop func(), err error) {
	data, err := os.ReadFile(path())
	if err != nil {
		return nil, err
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, err
	}
	if pid, _ := record["pid"].(float64); int(pid) != os.Getpid() {
		return nil, errors.New("http.json belongs to another server")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	token := rand.Text()
	record["controlPort"] = ln.Addr().(*net.TCPAddr).Port
	record["controlToken"] = token
	if err := write(record); err != nil {
		_ = ln.Close()
		return nil, err
	}
	srv := &http.Server{ReadTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !auth.Match(r.Header.Get("Authorization"), "Bearer "+token) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		text, err := run(strings.TrimPrefix(r.URL.Path, "/"), r.URL.Query())
		if err != nil {
			text = strings.TrimSpace(text + "\n" + err.Error())
			w.WriteHeader(http.StatusBadRequest)
		}
		_, _ = io.WriteString(w, text)
	})}
	go func() { _ = srv.Serve(ln) }()
	return func() { _ = srv.Close() }, nil
}

// Control sends a command of the owner to the running server and returns its
// answer. ErrNoControl means that no server got it; any other error is the
// answer of the server.
func Control(command string, args url.Values) (string, error) {
	return ControlFor(5*time.Second, command, args)
}

// ControlFor is Control for a command that can take longer.
func ControlFor(limit time.Duration, command string, args url.Values) (string, error) {
	data, err := os.ReadFile(path())
	if err != nil {
		return "", ErrNoControl
	}
	var record struct {
		Port  int    `json:"controlPort"`
		Token string `json:"controlToken"`
	}
	if json.Unmarshal(data, &record) != nil || record.Port == 0 {
		return "", ErrNoControl
	}
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/%s?%s", record.Port, command, args.Encode()), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+record.Token)
	// Never through a proxy from the environment: the answer can have a secret.
	client := &http.Client{Timeout: limit, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		return "", ErrNoControl
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	switch {
	case err == nil && resp.StatusCode == http.StatusOK:
		return string(body), nil
	case err == nil && resp.StatusCode == http.StatusBadRequest:
		return "", errors.New(string(body))
	}
	return "", ErrNoControl
}
