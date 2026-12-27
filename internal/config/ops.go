package config

import (
	"encoding/json"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"

	"gemfingers/internal/i18n"
	"gemfingers/internal/pathid"
)

// Endpoint is how this process is reached.
type Endpoint struct {
	Connect        string
	ListenHost     string
	ListenPort     int
	LocalBaseURL   string
	PublicBaseURL  string
	MCPURLs        []string
	AllowedHosts   []string
	AllowedOrigins []string
}

// ToJSON serializes the config document to JSON.
func (c Config) ToJSON() map[string]any {
	var host any
	if c.ListenHost != "" {
		host = c.ListenHost
	}
	var public any
	if c.PublicBaseURL != "" {
		public = c.PublicBaseURL
	}
	page := "off"
	if c.PhonePage {
		page = "tailnet"
	}
	return map[string]any{
		"connect":       c.Connect,
		"listenHost":    host,
		"listenPort":    c.ListenPort,
		"publicBaseUrl": public,
		"holdMs":        c.HoldMs,
		"workspace":     c.Workspace,
		"projects":      withProject(c.Projects, c.Workspace),
		"language":      c.Language,
		"network":       c.Policy.Network,
		"allowHosts":    c.Policy.AllowHosts,
		"allowPorts":    c.Policy.AllowPorts,
		"passEnv":       c.Policy.PassEnv,
		"allowSsh":      c.Policy.AllowSSH,
		"showHome":      c.Policy.ShowHome,
		"remoteConsole": c.RemoteConsole,
		"approvalPage":  page,
		"checkCommand":  c.CheckCommand,
		"level":         c.Level,
	}
}

// Write stores config.json as mode 0600.
func Write(cfg Config) (string, error) {
	path := Path()
	if err := os.MkdirAll(Dir(), 0o700); err != nil {
		return "", err
	}
	raw, err := json.MarshalIndent(cfg.ToJSON(), "", "  ")
	if err != nil {
		return "", err
	}
	raw = append(raw, '\n')
	if err := writeSecret(path, raw); err != nil {
		return "", err
	}
	return path, nil
}

func writeSecret(path string, data []byte) error {
	temp := path + ".tmp"
	if err := os.WriteFile(temp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(temp, path); err != nil {
		_ = os.Remove(temp)
		return err
	}
	return nil
}

// ResolveEndpoint builds listen addresses and the MCP URL list.
func ResolveEndpoint(cfg Config) Endpoint {
	// Every mode listens on this computer only. A tunnel or a reverse proxy on
	// the same computer still reaches it. Set listenHost to open it to a network.
	host := cfg.ListenHost
	if host == "" {
		host = "127.0.0.1"
	}
	local := "http://127.0.0.1:" + itoa(cfg.ListenPort)
	urls := []string{local + "/mcp"}
	if cfg.PublicBaseURL != "" {
		urls = append(urls, strings.TrimRight(cfg.PublicBaseURL, "/")+"/mcp")
	}
	hosts := map[string]struct{}{
		"localhost": {}, "127.0.0.1": {}, "::1": {},
		"localhost:*": {}, "127.0.0.1:*": {}, "[::1]:*": {},
	}
	if host != "0.0.0.0" && host != "::" {
		hosts[host] = struct{}{}
		hosts[host+":*"] = struct{}{}
	}
	origins := map[string]struct{}{
		"http://127.0.0.1:*": {}, "http://localhost:*": {}, "http://[::1]:*": {},
		"https://gemini.google.com": {},
	}
	if cfg.PublicBaseURL != "" {
		parsed, err := url.Parse(cfg.PublicBaseURL)
		if err == nil && parsed.Hostname() != "" {
			hosts[parsed.Hostname()] = struct{}{}
			hosts[parsed.Hostname()+":*"] = struct{}{}
			origins[cfg.PublicBaseURL] = struct{}{}
			origins[parsed.Scheme+"://"+parsed.Hostname()+":*"] = struct{}{}
		}
	}
	return Endpoint{
		Connect:        cfg.Connect,
		ListenHost:     host,
		ListenPort:     cfg.ListenPort,
		LocalBaseURL:   local,
		PublicBaseURL:  cfg.PublicBaseURL,
		MCPURLs:        urls,
		AllowedHosts:   keys(hosts),
		AllowedOrigins: keys(origins),
	}
}

// ListEdit is a list setting that somebody changed in a text field: Was is what the
// field showed at first, and Now is what it has at the end, both from ParseSetPairs.
// ApplyUpdates adds and removes only the difference, so an entry that another program
// saved in the meantime stays.
type ListEdit struct{ Was, Now any }

func (e ListEdit) apply(list any) any {
	switch list := list.(type) {
	case []string:
		return edited(list, e)
	case []int:
		return edited(list, e)
	}
	return e.Now
}

func edited[T comparable](list []T, e ListEdit) []T {
	was, _ := e.Was.([]T)
	now, _ := e.Now.([]T)
	out := slices.DeleteFunc(slices.Clone(list), func(one T) bool { return slices.Contains(was, one) && !slices.Contains(now, one) })
	for _, one := range now {
		if !slices.Contains(was, one) && !slices.Contains(out, one) {
			out = append(out, one)
		}
	}
	return out
}

// ApplyUpdates merges a partial document the way `config set` does.
func ApplyUpdates(cfg Config, updates map[string]any) (Config, error) {
	raw := cfg.ToJSON()
	connectChanged := false
	if next, ok := updates["connect"]; ok && stringify(next) != cfg.Connect {
		connectChanged = true
	}
	for key, value := range updates {
		if edit, ok := value.(ListEdit); ok {
			value = edit.apply(raw[key])
		}
		raw[key] = value
	}
	if connectChanged {
		if _, ok := updates["publicBaseUrl"]; !ok {
			raw["publicBaseUrl"] = nil
		}
	}
	if stringify(raw["connect"]) == "local" {
		raw["publicBaseUrl"] = nil
	}
	if stringify(raw["publicBaseUrl"]) == "" {
		raw["publicBaseUrl"] = nil
	}
	if stringify(raw["listenHost"]) == "" {
		raw["listenHost"] = nil
	} else if _, changed := updates["listenHost"]; changed { // An older file can have the name of a computer.
		host, err := ListenAddress(stringify(raw["listenHost"]))
		if err != nil {
			return Config{}, err
		}
		raw["listenHost"] = host
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return Config{}, err
	}
	return Parse(encoded)
}

// ListenAddress accepts an IP address or localhost. Nobody can say of another name
// whether only this computer reaches the server there.
func ListenAddress(text string) (string, error) {
	host := strings.ToLower(strings.TrimSpace(text))
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if _, err := netip.ParseAddr(host); err != nil && host != "localhost" {
		return "", wrong("listen_host", text)
	}
	return host, nil
}

// SetKeys are the keys of "config set", for the help and the error message.
// docs/reference.md has the same list. The last four are in cloudflare.json.
var SetKeys = [][2]string{
	{"connect", "local, tailscale, cloudflare, or public"},
	{"port", "HTTP listen port (default 7676)"},
	{"workspace", "the project folder"},
	{"public-url", "HTTPS origin without /mcp"},
	{"listen-host", "HTTP listen address: an IP address or localhost (default 127.0.0.1)"},
	{"hold-ms", "wait before a command becomes a background task (500-55000)"},
	{"language", "en or zh"},
	{"network", "internet for commands: list (only allow-hosts), off, or open"},
	{"allow-hosts", "hosts that commands may reach, such as registry.npmjs.org,*.example.com"},
	{"allow-ports", "ports of other programs on this computer that commands may use, such as 5432"},
	{"pass-env", "extra environment variables for commands, separated by commas"},
	{"allow-ssh", "true gives commands the SSH agent, ~/.ssh/config, and known_hosts"},
	{"show-home", "true lets commands read the home folder"},
	{"remote-console", "true opens the console at the public address too"},
	{"approval-page", "tailnet shows waiting requests on your phone, through Tailscale; off (default)"},
	{"level", "level at the start: look (read and search only) or build (default); gemfingers level changes it now"},
	{"check-command", "command that the check tool runs, such as \"make test\" (default: it finds the tests)"},
	{"cf-token", "token of a Cloudflare Named Tunnel (empty: quick tunnel)"},
	{"cf-protocol", "auto, http2, or quic"},
	{"cf-proxy", "outbound proxy for cloudflared"},
	{"bearer-token", "static Bearer token, or auto; it skips the login"},
}

func knownKeys() string {
	names := make([]string, len(SetKeys))
	for i, key := range SetKeys {
		names[i] = key[0]
	}
	return strings.Join(names, ", ")
}

// NeedsRestart reports whether a running server reads these updates only after
// a new start. It reads the allowed hosts again before each command, and the
// command for the tests before each check.
func NeedsRestart(updates map[string]any) bool {
	for field := range updates {
		if field != "allowHosts" && field != "checkCommand" {
			return true
		}
	}
	return false
}

// Live reports whether a running server uses a new value of this key without a new
// start. The keys of cloudflare.json are not in setKeys, and none of them is live.
func Live(key string) bool {
	field, known := setKeys[key]
	return known && !NeedsRestart(map[string]any{field: nil})
}

var setKeys = map[string]string{
	"connect": "connect", "port": "listenPort", "listenport": "listenPort", "listen-port": "listenPort",
	"host": "listenHost", "listenhost": "listenHost", "listen-host": "listenHost",
	"url": "publicBaseUrl", "publicurl": "publicBaseUrl", "public-url": "publicBaseUrl",
	"workspace": "workspace", "hold": "holdMs", "holdms": "holdMs", "hold-ms": "holdMs",
	"language": "language", "lang": "language", "locale": "language",
	"network": "network", "allow-hosts": "allowHosts", "allowhosts": "allowHosts",
	"allow-ports": "allowPorts", "allowports": "allowPorts", "pass-env": "passEnv", "passenv": "passEnv",
	"allow-ssh": "allowSsh", "allowssh": "allowSsh", "show-home": "showHome", "showhome": "showHome",
	"remote-console": "remoteConsole", "remoteconsole": "remoteConsole",
	"approval-page": "approvalPage", "approvalpage": "approvalPage",
	"check-command": "checkCommand", "checkcommand": "checkCommand", "level": "level",
}

// ParseSetPairs reads key=value items, including a single space-separated pair.
func ParseSetPairs(pairs []string) (map[string]any, error) {
	if len(pairs) == 2 && !strings.Contains(pairs[0], "=") && !strings.Contains(pairs[1], "=") {
		if _, ok := setKeys[strings.ToLower(strings.TrimSpace(pairs[0]))]; ok {
			pairs = []string{pairs[0] + "=" + pairs[1]}
		}
	}
	updates := map[string]any{}
	for _, item := range pairs {
		if !strings.Contains(item, "=") {
			return nil, configErr("%s", i18n.T("err.set_pair", map[string]any{"value": item}))
		}
		key, value, _ := strings.Cut(item, "=")
		field, ok := setKeys[strings.ToLower(strings.TrimSpace(key))]
		if !ok {
			return nil, configErr("%s", i18n.T("err.unknown_key", map[string]any{
				"key": key, "known": knownKeys(),
			}))
		}
		coerced, err := coerce(field, value)
		if err != nil {
			return nil, err
		}
		updates[field] = coerced
	}
	return updates, nil
}

func coerce(field, value string) (any, error) {
	text := strings.TrimSpace(value)
	if field == "listenPort" || field == "holdMs" {
		n, err := atoi(text)
		if err != nil {
			if field == "holdMs" {
				return nil, wrong("hold_ms", text)
			}
			return nil, wrong("listen_port", text)
		}
		return n, nil
	}
	switch field {
	case "allowHosts", "passEnv":
		return splitList(text), nil
	case "allowPorts":
		ports := []int{}
		for _, item := range splitList(text) {
			n, err := atoi(item)
			if err != nil {
				return nil, wrong("listen_port", item)
			}
			ports = append(ports, n)
		}
		return ports, nil
	case "allowSsh", "showHome", "remoteConsole":
		switch strings.ToLower(text) {
		case "true", "yes", "on", "1":
			return true, nil
		case "false", "no", "off", "0", "":
			return false, nil
		}
		return nil, configErr("%s must be true or false", field)
	}
	if field == "workspace" && text != "" { // The folder itself, without links. See settings.OpenProject.
		if folder, err := ExpandWorkspace(text); err == nil { // Parse says what is wrong.
			return pathid.Canonical(folder), nil
		}
	}
	if (field == "publicBaseUrl" || field == "listenHost") && text == "" {
		return nil, nil
	}
	return text, nil
}

// splitList reads a comma-separated setting. An empty value clears the list.
func splitList(text string) []string {
	out := []string{}
	for _, item := range strings.Split(text, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func keys(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for key := range set {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

func stringify(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [16]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func atoi(text string) (int, error) {
	n := 0
	if text == "" {
		return 0, configErr("empty")
	}
	for _, r := range text {
		if r < '0' || r > '9' {
			return 0, configErr("nan")
		}
		if n = n*10 + int(r-'0'); n > 1_000_000 { // No setting is so large, and more digits do not fit in an int.
			return 0, configErr("too large")
		}
	}
	return n, nil
}
