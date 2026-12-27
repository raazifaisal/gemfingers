// Package settings reads and changes what the owner can set. "gemfingers config
// set" and the panel both save with it.
package settings

import (
	"errors"
	"strconv"
	"strings"

	"gemfingers/internal/config"
	"gemfingers/internal/runtime"
	"gemfingers/internal/tunnel"
)

// Set is the content of config.json and cloudflare.json at one moment. It can hold
// secrets, so it never leaves the program.
type Set struct {
	Config     config.Config
	Cloudflare tunnel.CloudflareSettings
}

// Load reads both files.
func Load() (Set, error) {
	cfg, err := config.Load()
	if err != nil {
		return Set{}, err
	}
	cf, err := loadCloudflare()
	return Set{Config: cfg, Cloudflare: cf}, err
}

func loadCloudflare() (tunnel.CloudflareSettings, error) {
	cf, err := tunnel.LoadCloudflareSettings()
	if errors.Is(err, tunnel.ErrSettingsNotFound) {
		err = nil
	}
	return cf, err
}

// Hidden reports whether nobody may see the value of a setting, but only that it is
// there.
func Hidden(key string) bool { return key == "cf-token" || key == "bearer-token" }

// Value is a setting in the form that "config set" reads. key is one of
// config.SetKeys.
func (s Set) Value(key string) string {
	c, p := s.Config, s.Config.Policy
	switch key {
	case "connect":
		return c.Connect
	case "port":
		return strconv.Itoa(c.ListenPort)
	case "workspace":
		return c.Workspace
	case "public-url":
		return c.PublicBaseURL
	case "listen-host":
		return c.ListenHost
	case "hold-ms":
		return strconv.Itoa(c.HoldMs)
	case "language":
		return c.Language
	case "network":
		return p.Network
	case "allow-hosts":
		return strings.Join(p.AllowHosts, ",")
	case "allow-ports":
		ports := make([]string, len(p.AllowPorts))
		for i, port := range p.AllowPorts {
			ports[i] = strconv.Itoa(port)
		}
		return strings.Join(ports, ",")
	case "pass-env":
		return strings.Join(p.PassEnv, ",")
	case "allow-ssh":
		return strconv.FormatBool(p.AllowSSH)
	case "show-home":
		return strconv.FormatBool(p.ShowHome)
	case "remote-console":
		return strconv.FormatBool(c.RemoteConsole)
	case "approval-page":
		if c.PhonePage {
			return "tailnet"
		}
		return "off"
	case "level":
		return c.Level
	case "check-command":
		return c.CheckCommand
	case "cf-token":
		return s.Cloudflare.Token
	case "cf-protocol":
		if s.Cloudflare.Protocol == "" {
			return "auto"
		}
		return s.Cloudflare.Protocol
	case "cf-proxy":
		return s.Cloudflare.Proxy
	case "bearer-token":
		return s.Cloudflare.BearerToken
	}
	return ""
}

// Changed names the settings that are different now, without those that a running
// server reads again by itself. So a server that started with s does not use them
// yet.
func (s Set) Changed(now Set) []string {
	var keys []string
	for _, key := range config.SetKeys {
		if !config.Live(key[0]) && s.Value(key[0]) != now.Value(key[0]) {
			keys = append(keys, key[0])
		}
	}
	return keys
}

// Saved is what a change did.
type Saved struct {
	Config config.Config
	Path   string
	// Restart means that a running server uses the change only after a new start.
	Restart bool
	// PageError says why Tailscale may still show the approval page.
	PageError error
}

// Save changes config.json. updates comes from config.ParseSetPairs. It loads the
// file when nobody else can change it: the server may have added a host a moment
// ago. hidePage takes the approval page out of Tailscale. The server does that when
// it stops, but not when it crashed.
func Save(updates map[string]any, hidePage func() error) (Saved, error) {
	unlock, err := runtime.LockConfig()
	if err != nil {
		return Saved{}, err
	}
	defer unlock()
	next, err := merge(updates)
	if err != nil {
		return Saved{}, err
	}
	path, err := config.Write(next)
	if err != nil {
		return Saved{}, err
	}
	saved := Saved{Config: next, Path: path, Restart: config.NeedsRestart(updates)}
	if _, named := updates["approvalPage"]; named && !next.PhonePage {
		saved.PageError = hidePage()
	}
	return saved, nil
}

// Check says what is wrong with a change, and changes nothing.
func Check(updates map[string]any) error {
	_, err := merge(updates)
	return err
}

// merge is the file as it is now, with the change.
func merge(updates map[string]any) (config.Config, error) {
	cfg, err := config.Load()
	if errors.Is(err, config.ErrNotFound) { // The first setting of a new user makes the file.
		cfg, err = config.Defaults()
	}
	if err != nil {
		return config.Config{}, err
	}
	next, err := config.ApplyUpdates(cfg, updates)
	if err != nil {
		return config.Config{}, err
	}
	return next, config.CheckWorkspace(next.Workspace)
}

// SaveCloudflare changes cloudflare.json. The keys are cf-token, cf-protocol,
// cf-proxy, and bearer-token. now is the new content of the file. made is the new
// Bearer token when its value was "auto": nobody has seen it yet.
func SaveCloudflare(updates map[string]string) (now tunnel.CloudflareSettings, path, made string, err error) {
	unlock, err := runtime.LockConfig()
	if err != nil {
		return now, "", "", err
	}
	defer unlock()
	next, made, err := mergeCloudflare(updates)
	if err != nil {
		return now, "", "", err
	}
	if path, err = tunnel.SaveCloudflareSettings(next); err != nil {
		return now, "", "", err
	}
	now, _ = loadCloudflare()
	return now, path, made, nil
}

// CheckCloudflare is Check for cloudflare.json.
func CheckCloudflare(updates map[string]string) error {
	next, _, err := mergeCloudflare(updates)
	if err == nil && strings.TrimSpace(next.Token) != "" {
		_, err = tunnel.ParseCloudflareToken(next.Token)
	}
	if err == nil {
		_, err = tunnel.NormalizeProtocol(next.Protocol)
	}
	if err == nil {
		_, err = tunnel.NormalizeProxyURL(next.Proxy)
	}
	return err
}

func mergeCloudflare(updates map[string]string) (next tunnel.CloudflareSettings, made string, err error) {
	if next, err = loadCloudflare(); err != nil {
		return next, "", err
	}
	for key, value := range updates {
		switch key {
		case "cf-token":
			next.Token = value
		case "cf-protocol":
			next.Protocol = value
		case "cf-proxy":
			next.Proxy = value
		case "bearer-token":
			next.BearerToken = strings.TrimSpace(value)
			if strings.EqualFold(next.BearerToken, "auto") {
				if made, err = tunnel.GenerateBearerToken(); err != nil {
					return next, "", err
				}
				next.BearerToken = made
			}
		}
	}
	return next, made, nil
}
