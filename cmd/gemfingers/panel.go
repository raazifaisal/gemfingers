package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"sync"
	"time"

	"gemfingers/internal/auth"
	"gemfingers/internal/config"
	"gemfingers/internal/i18n"
	"gemfingers/internal/instance"
	"gemfingers/internal/pathid"
	"gemfingers/internal/phone"
	"gemfingers/internal/runtime"
	"gemfingers/internal/server"
	"gemfingers/internal/settings"
	"gemfingers/internal/touch"
	"gemfingers/internal/trust"
	"gemfingers/internal/tui"
	"gemfingers/internal/tunnel"
	tooluse "gemfingers/internal/usage"
)

// runPanel is "gemfingers" without arguments: the app, or for a new user the form that
// makes the first settings. It serves no folder before the owner starts that.
func runPanel() int {
	audit := resolveAuditLog("", false)
	if _, err := config.Load(); errors.Is(err, config.ErrNotFound) {
		return runTUI(false, audit)
	} else if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return runApp(serveArgs(audit), tui.Opening{Here: projectHere()})
}

// runApp shows the app until the owner closes it. args are for the server that it
// starts.
func runApp(args []string, opening tui.Opening) int {
	o := &owner{args: args}
	err := tui.RunPanel(o, opening, os.Stdin, os.Stdout)
	o.close(os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// projectHere is the folder where the owner is, when it looks like a project: it is on
// the list, or it is a Git repository.
func projectHere() string {
	folder, err := os.Getwd()
	if err != nil || settings.CheckFolder(folder) != nil {
		return ""
	}
	folder = pathid.Canonical(folder)
	cfg, err := config.Load()
	if err != nil {
		return ""
	}
	if _, known := config.KnownProject(cfg.Projects, folder); !known {
		if _, err := os.Lstat(filepath.Join(folder, ".git")); err != nil {
			return ""
		}
	}
	return folder
}

const (
	answerTime = 5 * time.Second
	levelTime  = 40 * time.Second // A step down waits until commands have ended and a file change is complete.
)

// owner does what the panel asks for, with the same functions as the commands.
type owner struct {
	looked  int  // The port where Look has searched for the server of another folder. This is slow, and one time is enough.
	foreign bool // There was one.

	args   []string // For the server that the app starts.
	mu     sync.Mutex
	server *helper // Nil: the app has started none.
	closed bool
}

func (o *owner) Look() (r tui.Report) {
	r.Settings, r.Err = settings.Load()
	r.Own, r.Said, r.Ended = o.own()
	r.Phones, _, r.PhonesErr = phone.Phones()
	var err error
	if r.State, err = instance.AskState(answerTime); err == nil {
		r.Server, o.looked = tui.Running, 0
		return r
	}
	if r.Server = tui.Old; !errors.Is(err, instance.ErrOldServer) {
		r.Server = o.without(r.Settings.Config)
	}
	runs := r.Server == tui.Old || r.Server == tui.Silent
	r.State = fromFiles(r.Settings.Config, runs)
	if r.Server == tui.Foreign {
		r.State.Address = "" // It can lead to the other server.
	}
	r.NoFolder = r.Err == nil && !config.IsFolder(r.Settings.Config.Workspace)
	if !runs && r.State.Connect != "local" { // Loading can write the file, and a running server owns it.
		r.State.Apps = server.Apps(storedLogin())
	}
	return r
}

// without says how it is when no server answers.
func (o *owner) without(cfg config.Config) tui.Server {
	if instance.Find(nil) != nil {
		o.looked = 0
		return tui.Silent
	}
	if o.looked != cfg.ListenPort || o.foreign {
		live := instance.Find(&cfg)
		o.looked, o.foreign = cfg.ListenPort, live != nil && live.Foreign
	}
	if o.foreign {
		return tui.Foreign
	}
	return tui.Stopped
}

// fromFiles is what the panel can show without a server.
func fromFiles(cfg config.Config, runs bool) instance.State {
	s := instance.State{Connect: cfg.Connect, Workspace: cfg.Workspace, Log: resolveAuditLog("", false)}
	switch {
	case cfg.Connect == "local":
		s.Address = config.ResolveEndpoint(cfg).LocalBaseURL + "/mcp"
	case cfg.PublicBaseURL != "" && (runs || !tunnel.NeedsAutoTunnel(cfg)): // A quick tunnel gets a new address with each start.
		s.Address = cfg.PublicBaseURL + "/mcp"
	}
	if cfg.Workspace != "" {
		if set, waiting := trust.Pending(cfg.Workspace); waiting {
			s.Files = len(set.Files)
		}
	}
	return s
}

// ask sends a command to the running server.
func (o *owner) ask(limit time.Duration, command string, args url.Values) (string, error) {
	text, err := instance.ControlFor(limit, command, args)
	if errors.Is(err, instance.ErrNoControl) {
		err = errors.New(i18n.T("panel.no_answer", nil))
	}
	return text, err
}

func (o *owner) Level(name, limit string) (string, error) {
	return o.ask(levelTime, "level", url.Values{"set": {name}, "for": {limit}})
}

func (o *owner) Pair(auto bool) (keys instance.Keys, err error) {
	args := url.Values{"json": {"1"}}
	if auto {
		args.Set("auto", "1")
	}
	text, err := o.ask(answerTime, "pair", args)
	if err == nil && json.Unmarshal([]byte(text), &keys) != nil {
		err = errors.New(i18n.T("panel.old_server", nil))
	}
	return keys, err
}

func (o *owner) Answer(id, code string, approve bool) (string, error) {
	command := "pair-deny"
	if approve {
		command = "pair-approve"
	}
	return o.ask(answerTime, command, url.Values{"id": {id}, "code": {code}})
}

func (o *owner) Request(id string) (d instance.Detail, err error) {
	text, err := o.ask(answerTime, "request", url.Values{"id": {id}})
	if err == nil && json.Unmarshal([]byte(text), &d) != nil {
		err = errors.New(i18n.T("panel.old_server", nil))
	}
	return d, err
}

func (o *owner) Decide(id, hash string, approve bool) (string, error) {
	args, limit := url.Values{"id": {id}, "hash": {hash}}, answerTime
	if approve {
		args.Set("approve", "1")
		limit += touch.AskTime
	}
	return o.ask(limit, "decide", args)
}

func (o *owner) Disconnect(id string) (string, error) {
	text, err := instance.ControlFor(answerTime, "disconnect", url.Values{"id": {id}})
	if !errors.Is(err, instance.ErrNoControl) {
		return text, err
	}
	// A running server has the tokens in memory and would write them again.
	if live := instance.Find(nil); live != nil {
		return "", errors.New(i18n.T("panel.no_answer", nil))
	}
	return storedLogin().DisconnectOne(id)
}

func (o *owner) RevokeAll() (string, error) { return revokeAll() }

func (o *owner) AddPhone(name string) (invitation phone.Invitation, err error) {
	text, err := o.ask(answerTime, "phone-add", url.Values{"name": {name}, "json": {"1"}})
	if err == nil && json.Unmarshal([]byte(text), &invitation) != nil {
		err = errors.New(i18n.T("panel.old_server", nil))
	}
	return invitation, err
}

func (o *owner) RemovePhone(name string) (string, error) { return phone.Remove(name) }

func (o *owner) CanStart() error { return tunnel.TailscaleReady() }

func (o *owner) OpenProject(folder string) (string, error) { return openProject(folder) }

func (o *owner) Serve(folder string) (string, error) {
	return o.ask(openTime, "serve", url.Values{"folder": {folder}})
}

func (o *owner) Unserve(folder string) (string, error) {
	return o.ask(answerTime, "unserve", url.Values{"folder": {folder}})
}

func (o *owner) RemoveProject(folder string) (string, error) { return removeProject(folder) }

func (o *owner) ChooseFolder() (string, error) { return tui.ChooseFolder() }

func (o *owner) Stop() (string, error) {
	cfg, err := config.Load()
	if err != nil {
		return "", err
	}
	switch live := instance.Stop(&cfg); {
	case live == nil:
		return i18n.T("cli.not_running", nil), nil
	case live.Foreign: // It has come while the question was open.
		return "", errors.New(i18n.T("panel.foreign_server", map[string]any{"port": live.ListenPort}))
	}
	return i18n.T("panel.stop_done", nil), nil
}

// split sorts new values by their file, config.json or cloudflare.json. was is as for
// Backend.Save.
func split(values, was map[string]string) (updates map[string]any, cloudflare map[string]string, err error) {
	cloudflare = map[string]string{}
	var pairs []string
	for key, value := range values {
		switch key {
		case "workspace":
			pairs = append(pairs, key+"="+config.TypedFolder(value))
		case "cf-token", "cf-protocol", "cf-proxy", "bearer-token":
			cloudflare[key] = value
		default:
			pairs = append(pairs, key+"="+value)
		}
	}
	if updates, err = config.ParseSetPairs(pairs); err != nil {
		return nil, nil, err
	}
	for key, text := range was {
		before, err := config.ParseSetPairs([]string{key + "=" + text})
		if err != nil {
			return nil, nil, err
		}
		for field, list := range before {
			if now, changed := updates[field]; changed {
				updates[field] = config.ListEdit{Was: list, Now: now}
			}
		}
	}
	return updates, cloudflare, nil
}

func (o *owner) Check(values, was map[string]string) error {
	updates, cloudflare, err := split(values, was)
	if folder, ok := updates["workspace"].(string); ok && err == nil {
		err = settings.CheckFolder(folder)
	}
	if err == nil && len(updates) > 0 {
		err = settings.Check(updates)
	}
	if err == nil && len(cloudflare) > 0 {
		err = settings.CheckCloudflare(cloudflare)
	}
	return err
}

func (o *owner) Save(values, was map[string]string) (saved tui.Saved, err error) {
	if err := o.Check(values, was); err != nil { // All of them, before the first file changes.
		return saved, err
	}
	updates, cloudflare, _ := split(values, was)
	if len(cloudflare) > 0 {
		if _, _, saved.Made, err = settings.SaveCloudflare(cloudflare); err != nil {
			return saved, err
		}
	}
	if len(updates) > 0 {
		done, err := settings.Save(updates, func() error {
			if instance.Find(nil) != nil {
				return nil // The server takes its page away when it stops. Until then, "on" must still work.
			}
			return hidePhonePage()
		})
		if err != nil {
			return saved, err
		}
		if done.PageError != nil {
			saved.Warning = errors.New(i18n.T("panel.page_stays", map[string]any{"error": done.PageError}))
		}
	}
	saved.Settings, err = settings.Load()
	return saved, err
}

func (o *owner) Calls(log string) []runtime.ClientCall {
	return runtime.ReadCalls(log, time.Now().Add(-tooluse.Time))
}

func (o *owner) Password() (string, error) { return auth.LoadOwnerToken() }

func (o *owner) Copy(text string) bool { return auth.CopyToClipboard(text) }

// Open leaves the address to the program of the system that knows the browser.
func (o *owner) Open(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return false // That program also opens files and other programs.
	}
	argv := []string{"xdg-open", address}
	switch goruntime.GOOS {
	case "darwin":
		argv = []string{"open", address}
	case "windows":
		argv = []string{"rundll32", "url.dll,FileProtocolHandler", address}
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	if cmd.Start() != nil {
		return false
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err == nil
	case <-time.After(3 * time.Second):
		return true // On some systems it ends only with the browser.
	}
}
