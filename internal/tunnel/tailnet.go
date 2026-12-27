package tunnel

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/i18n"
)

// Tailnet shows a port of this computer to the owner's own Tailscale devices, with
// "tailscale serve". Funnel, which is public, stays on its other port.
type Tailnet struct {
	Program string        // The path of tailscale. Tests use a program of their own.
	Port    int           // The HTTPS port in the tailnet.
	Local   int           // The port on 127.0.0.1.
	Limit   time.Duration // For each call. Zero means 20 seconds.

	served bool
}

// closeTime is short, because the server must end its commands in the same time.
// If it is not enough, the address leads to a port on which nobody can listen but
// the server, so nothing is open.
const closeTime = 3 * time.Second

// Open returns the name of this computer in the tailnet when its page is there.
func (t *Tailnet) Open(ctx context.Context) (host string, err error) {
	if t.Program == "" {
		return "", &config.Error{Msg: i18n.T("err.no_tailscale", map[string]any{"install": i18n.T("install.tailscale", nil)})}
	}
	limit := cmp.Or(t.Limit, 20*time.Second)
	out, err := t.run(ctx, limit, "status", "--json")
	if err != nil {
		return "", err
	}
	var status struct{ Self struct{ DNSName string } }
	if json.Unmarshal(out, &status) == nil {
		host = strings.ToLower(strings.TrimSuffix(status.Self.DNSName, "."))
	}
	if !strings.Contains(host, ".") {
		return "", &config.Error{Msg: i18n.T("phone.off_name", nil)}
	}
	if out, err = t.run(ctx, limit, "serve", "status", "--json"); err != nil {
		return "", err
	}
	if _, err := t.free(out); err != nil {
		return "", err
	}
	t.served = true // Also when the call fails: nobody knows what it did.
	if _, err := t.run(ctx, limit, "serve", "--bg", "--yes", fmt.Sprintf("--https=%d", t.Port), t.target()); err != nil {
		return "", err
	}
	return host, nil
}

func (t *Tailnet) target() string { return fmt.Sprintf("http://127.0.0.1:%d", t.Local) }

// free refuses when the port is public, or when it shows something else: another
// page at the same address could use the passkey for this one. ours says that it
// shows our page, from a server that crashed.
func (t *Tailnet) free(out []byte) (ours bool, err error) {
	type serveConfig struct {
		TCP map[string]struct{ TCPForward string }
		Web map[string]struct {
			Handlers map[string]struct{ Proxy string }
		}
		AllowFunnel map[string]bool
	}
	var status struct {
		serveConfig
		Foreground map[string]serveConfig // Of a "tailscale serve" that runs in a terminal.
	}
	if err := json.Unmarshal(out, &status); err != nil {
		return false, &config.Error{Msg: i18n.T("phone.off_error", map[string]any{"error": "tailscale serve status: " + err.Error()})}
	}
	all := []serveConfig{status.serveConfig}
	for _, one := range status.Foreground {
		all = append(all, one)
	}
	port := fmt.Sprint(t.Port)
	for _, one := range all {
		for address, public := range one.AllowFunnel {
			if public && strings.HasSuffix(address, ":"+port) {
				return false, &config.Error{Msg: i18n.T("phone.off_public", nil)}
			}
		}
	}
	for _, one := range all {
		used := one.TCP[port].TCPForward != ""
		for address, site := range one.Web {
			if !strings.HasSuffix(address, ":"+port) {
				continue
			}
			for path, handler := range site.Handlers {
				if path == "/" && handler.Proxy == t.target() {
					ours = true
				} else {
					used = true
				}
			}
		}
		if used {
			return false, &config.Error{Msg: i18n.T("phone.off_used", nil)}
		}
	}
	return ours, nil
}

// Close takes the page away, if Open got as far as showing it.
func (t *Tailnet) Close() error {
	if !t.served {
		return nil
	}
	return t.off(min(closeTime, cmp.Or(t.Limit, closeTime)))
}

// Remove takes away a page that a server left behind when it crashed. What else
// the owner shows at this port stays, and the error says so.
func (t *Tailnet) Remove() error {
	if t.Program == "" {
		return nil
	}
	limit := cmp.Or(t.Limit, 20*time.Second)
	out, err := t.run(context.Background(), limit, "serve", "status", "--json")
	if err != nil {
		return err
	}
	ours, err := t.free(out)
	if err != nil || !ours {
		return err
	}
	return t.off(limit)
}

func (t *Tailnet) off(limit time.Duration) error {
	_, err := t.run(context.Background(), limit, "serve", fmt.Sprintf("--https=%d", t.Port), "off")
	return err
}

func (t *Tailnet) run(ctx context.Context, limit time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, t.Program, args...)
	cmd.WaitDelay = time.Second // A child of it could keep the output open.
	var out, all bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &all
	err := cmd.Run()
	if err == nil {
		return out.Bytes(), nil
	}
	// When Serve is not allowed yet, tailscale prints an address for the owner
	// and waits. The text is all that helps then.
	detail := strings.Join(strings.Fields(all.String()+" "+out.String()), " ")
	if ctx.Err() == context.DeadlineExceeded {
		err = fmt.Errorf("no answer in %s", limit)
	}
	text := []rune(fmt.Sprintf("tailscale %s: %v. %s", args[0], err, detail))
	return nil, &config.Error{Msg: i18n.T("phone.off_error", map[string]any{"error": strings.TrimSpace(string(text[:min(len(text), 500)]))})}
}

// TailscaleReady says what to do when Tailscale is off, before anything else starts.
func TailscaleReady() error {
	return tailscaleReady(FindTailscale(), 10*time.Second)
}

func tailscaleReady(program string, limit time.Duration) error {
	if program == "" {
		return &config.Error{Msg: i18n.T("err.no_tailscale", map[string]any{"install": i18n.T("install.tailscale", nil)})}
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, "status", "--json")
	cmd.WaitDelay = time.Second
	out, _ := cmd.Output()
	var status struct{ BackendState string }
	if json.Unmarshal(out, &status) != nil { // The app does not run.
		return &config.Error{Msg: i18n.T("err.tailscale_off", nil)}
	}
	switch status.BackendState {
	case "Stopped", "NoState":
		return &config.Error{Msg: i18n.T("err.tailscale_off", nil)}
	case "NeedsLogin":
		return &config.Error{Msg: i18n.T("err.tailscale_logged_out", nil)}
	}
	return nil
}
