package main

import (
	"cmp"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/i18n"
	"gemfingers/internal/instance"
	"gemfingers/internal/settings"
	"gemfingers/internal/trust"
)

const (
	startTime = 90 * time.Second // Tailscale and Cloudflare can take long.
	leaveTime = 12 * time.Second // As long as "gemfingers stop" waits.
)

// helper is the server of the app: the same program in a process of its own, without a
// terminal. It ends when its standard input closes. So it never runs on after the app,
// also when the app crashes.
type helper struct {
	leash io.Closer
	said  *tail
	gone  chan struct{}
	err   error // After gone.
	ready bool  // Start is done with it. Under the lock of the owner.
}

func startHelper(args []string) (*helper, error) {
	program, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(program, append(append([]string{}, args...), "--attached")...)
	apart(cmd)
	h := &helper{said: &tail{}, gone: make(chan struct{})}
	cmd.Stderr = h.said             // Only what is wrong. The rest is on the pages of the app.
	cmd.WaitDelay = 2 * time.Second // A program that the server left behind can still have it open.
	leash, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	h.leash = leash
	go func() {
		h.err = cmd.Wait()
		close(h.gone)
	}()
	return h, nil
}

func (h *helper) ended() bool {
	select {
	case <-h.gone:
		return true
	default:
		return false
	}
}

// tail keeps the end of a text in memory.
type tail struct {
	mu   sync.Mutex
	text []byte
}

const mostSaid = 4 << 10

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.text = append(t.text, p...)
	if extra := len(t.text) - mostSaid; extra > 0 {
		t.text = append([]byte{}, t.text[extra:]...)
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(strings.ToValidUTF8(string(t.text), "")) // It can begin inside a letter.
}

// Start starts the server for a folder, or for the saved project when it is empty. It
// waits until the server answers.
func (o *owner) Start(folder string) (string, error) {
	if folder != "" {
		if _, err := settings.OpenProject(folder); err != nil {
			return "", err
		}
	}
	cfg, err := config.Load()
	if err != nil {
		return "", err
	}
	i18n.ApplyConfig(cfg.Language)
	if instance.Find(nil) != nil { // The server itself sees whether another one has its port.
		return "", errors.New(i18n.T("panel.runs_already", nil))
	}
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return "", nil
	}
	if o.server != nil && !o.server.ended() { // It still waits, maybe for Tailscale.
		o.mu.Unlock()
		return "", errors.New(i18n.T("panel.no_answer", nil))
	}
	h, err := startHelper(o.args)
	if err == nil {
		o.server = h
	}
	o.mu.Unlock()
	if err != nil {
		return "", err
	}
	for end := time.Now().Add(startTime); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if h.ended() {
			o.mu.Lock()
			o.server = nil
			o.mu.Unlock()
			if text := h.said.String(); text != "" {
				return "", errors.New(text)
			}
			return "", errors.New(i18n.T("panel.not_started", nil))
		}
		if s, err := instance.AskState(answerTime); err == nil {
			o.started(h)
			return i18n.T("panel.started", map[string]any{"path": s.Workspace}), nil
		}
	}
	o.started(h)
	return "", errors.New(i18n.T("panel.no_answer", nil))
}

func (o *owner) started(h *helper) {
	o.mu.Lock()
	defer o.mu.Unlock()
	h.ready = true
}

// own reports whether the server is the one of this app, and what it has said. ended
// is why it ended when nobody wanted that, one time.
func (o *owner) own() (mine bool, said, ended string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	h := o.server
	switch {
	case h == nil:
		return false, "", ""
	case !h.ended():
		return true, h.said.String(), ""
	case !h.ready: // Start tells it.
		return false, "", ""
	}
	o.server = nil
	if h.err == nil {
		return false, "", ""
	}
	return false, "", cmp.Or(h.said.String(), h.err.Error())
}

// close ends the server of this app and waits for it.
func (o *owner) close(tell io.Writer) {
	o.mu.Lock()
	o.closed = true
	h := o.server
	o.mu.Unlock()
	if h == nil || h.ended() {
		return
	}
	_, _ = io.WriteString(tell, i18n.T("panel.stopping", nil)+"\n")
	_ = h.leash.Close()
	defer func() { // Its warnings stay in the terminal.
		if said := h.said.String(); said != "" {
			_, _ = io.WriteString(tell, trust.Visible([]byte(said))+"\n")
		}
	}()
	select {
	case <-h.gone:
		_, _ = io.WriteString(tell, i18n.T("panel.stop_done", nil)+"\n")
	case <-time.After(leaveTime): // It ends by itself as soon as it can.
	}
}
