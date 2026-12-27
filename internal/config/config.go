// Package config manages ~/.gemfingers/config.json.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"strings"

	"gemfingers/internal/i18n"
)

const (
	DefaultPort = 7676
	DefaultHold = 45_000
)

// ErrNotFound means config.json does not exist yet.
var ErrNotFound = errors.New("There is no config.json yet. Make one: gemfingers init --connect local --workspace /path/to/project")

// Error is a configuration problem the CLI should print and exit on.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func configErr(format string, args ...any) error {
	return &Error{Msg: fmt.Sprintf(format, args...)}
}

// wrong is what the owner reads about a value that he typed: the text err.KEY.
func wrong(key string, value any) error {
	return configErr("%s", i18n.T("err."+key, map[string]any{"value": fmt.Sprintf("%q", fmt.Sprint(value))}))
}

// Config is the on-disk server configuration.
type Config struct {
	Connect       string
	ListenHost    string
	ListenPort    int
	PublicBaseURL string
	HoldMs        int
	Workspace     string
	// Projects are the folders that the owner has chosen. Load puts Workspace among
	// them, so a file from before this list works.
	Projects []string
	Language string
	// RemoteConsole opens /web at the public address as well.
	RemoteConsole bool
	// PhonePage shows the approval page to the owner's devices in the tailnet.
	PhonePage bool
	// CheckCommand is what the tool check runs. Empty: it finds the tests itself.
	CheckCommand string
	// Level is the level at the start: look or build. Wide is never stored.
	Level  string
	Policy Policy
}

// Dir is the config directory. GEMFINGERS_HOME and the old GEMINI_SPACE_HOME
// name override ~/.gemfingers. A leftover ~/.gemini-space directory is renamed
// when the new directory does not exist yet, matching the Python app.
func Dir() string {
	if override := strings.TrimSpace(os.Getenv("GEMFINGERS_HOME")); override != "" {
		return override
	}
	if override := strings.TrimSpace(os.Getenv("GEMINI_SPACE_HOME")); override != "" {
		return override
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ".gemfingers"
	}
	hands := filepath.Join(home, ".gemfingers")
	space := filepath.Join(home, ".gemini-space")
	if _, statErr := os.Stat(hands); os.IsNotExist(statErr) {
		if info, spaceErr := os.Stat(space); spaceErr == nil && info.IsDir() {
			if renameErr := os.Rename(space, hands); renameErr != nil {
				return space
			}
		}
	}
	return hands
}

// Path is config.json inside Dir.
func Path() string { return filepath.Join(Dir(), "config.json") }

// Defaults is the config used when no file exists. It has no workspace: the
// owner must choose one project folder.
func Defaults() (Config, error) {
	policy, err := Policy{}.Normalize()
	if err != nil {
		return Config{}, err
	}
	return Config{
		Connect:    "local",
		ListenPort: DefaultPort,
		HoldMs:     DefaultHold,
		Language:   "en",
		Level:      "build",
		Policy:     policy,
	}, nil
}

// Load reads config.json. A missing file returns ErrNotFound.
func Load() (Config, error) {
	path := Path()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Config{}, ErrNotFound
		}
		return Config{}, configErr("cannot read %s: %v", path, err)
	}
	cfg, err := Parse(data)
	if err != nil {
		return Config{}, configErr("The settings file %s cannot be used: %s. Correct it, or move it away and run: gemfingers init --connect local --workspace /path/to/project (or --connect tailscale, cloudflare, or public)", path, strings.TrimRight(err.Error(), ".。"))
	}
	return cfg, nil
}

// Parse validates a config.json document.
func Parse(data []byte) (Config, error) {
	var probe any
	if err := json.Unmarshal(data, &probe); err != nil {
		return Config{}, configErr("config is not valid JSON")
	}
	if _, ok := probe.(map[string]any); !ok {
		return Config{}, configErr("config must be a JSON object")
	}
	var raw struct {
		Connect       *string  `json:"connect"`
		ListenHost    *string  `json:"listenHost"`
		ListenPort    *int     `json:"listenPort"`
		PublicBaseURL *string  `json:"publicBaseUrl"`
		HoldMs        *int     `json:"holdMs"`
		Workspace     *string  `json:"workspace"`
		Projects      []string `json:"projects"`
		Language      *string  `json:"language"`
		Network       *string  `json:"network"`
		AllowHosts    []string `json:"allowHosts"`
		AllowPorts    []int    `json:"allowPorts"`
		PassEnv       []string `json:"passEnv"`
		AllowSSH      bool     `json:"allowSsh"`
		ShowHome      bool     `json:"showHome"`
		RemoteConsole bool     `json:"remoteConsole"`
		ApprovalPage  string   `json:"approvalPage"`
		CheckCommand  string   `json:"checkCommand"`
		Level         string   `json:"level"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return Config{}, configErr("config has a field with the wrong type")
	}

	connect := "local"
	if raw.Connect != nil {
		connect = strings.TrimSpace(*raw.Connect)
	}
	switch connect {
	case "local", "tailscale", "cloudflare", "public":
	default:
		return Config{}, configErr("connect must be local, tailscale, cloudflare, or public")
	}

	port := DefaultPort
	if raw.ListenPort != nil {
		port = *raw.ListenPort
	}
	if port < 1 || port > 65535 {
		return Config{}, wrong("listen_port", port)
	}

	listenHost := ""
	if raw.ListenHost != nil {
		listenHost = strings.TrimSpace(*raw.ListenHost)
		if listenHost == "" {
			return Config{}, configErr("listenHost must not be empty")
		}
	}

	public := ""
	if raw.PublicBaseURL != nil && strings.TrimSpace(*raw.PublicBaseURL) != "" {
		normalized, err := normalizePublic(*raw.PublicBaseURL)
		if err != nil {
			return Config{}, err
		}
		public = normalized
	}
	if connect == "public" && public == "" {
		return Config{}, wrong("public_needs_https", "")
	}
	if connect != "local" && public != "" && !strings.HasPrefix(public, "https://") {
		return Config{}, wrong("remote_https", public)
	}

	hold := DefaultHold
	if raw.HoldMs != nil {
		hold = *raw.HoldMs
	}
	if hold < 500 || hold > 55_000 {
		return Config{}, wrong("hold_ms", hold)
	}

	workspace := ""
	if raw.Workspace != nil && strings.TrimSpace(*raw.Workspace) != "" {
		expanded, err := ExpandWorkspace(*raw.Workspace)
		if err != nil {
			return Config{}, err
		}
		workspace = expanded
	}
	var projects []string
	for _, one := range raw.Projects { // A bad entry must not stop the server. It goes with the next change.
		if folder, err := ExpandWorkspace(one); err == nil && strings.TrimSpace(one) != "" {
			projects = withProject(projects, folder)
		}
	}
	projects = withProject(projects, workspace)
	policy := Policy{
		AllowHosts: raw.AllowHosts, AllowPorts: raw.AllowPorts, PassEnv: raw.PassEnv,
		AllowSSH: raw.AllowSSH, ShowHome: raw.ShowHome,
	}
	if raw.Network != nil {
		policy.Network = strings.ToLower(strings.TrimSpace(*raw.Network))
	}
	policy, err := policy.Normalize()
	if err != nil {
		return Config{}, err
	}

	language := "en"
	if raw.Language != nil && strings.TrimSpace(*raw.Language) != "" {
		language = strings.ToLower(strings.TrimSpace(*raw.Language))
	}
	if language != "en" && language != "zh" {
		return Config{}, configErr("language must be en or zh")
	}

	page := strings.ToLower(strings.TrimSpace(raw.ApprovalPage))
	if page != "" && page != "off" && page != "tailnet" {
		return Config{}, configErr("approvalPage must be off or tailnet")
	}

	level := strings.ToLower(strings.TrimSpace(raw.Level))
	switch level {
	case "":
		level = "build"
	case "look", "build":
	case "wide":
		return Config{}, configErr("wide cannot be the level at the start, because it always ends after 30 minutes. While the server runs: gemfingers level wide")
	default:
		return Config{}, configErr("level must be look or build")
	}

	return Config{
		Connect:       connect,
		ListenHost:    listenHost,
		ListenPort:    port,
		PublicBaseURL: public,
		HoldMs:        hold,
		Workspace:     workspace,
		Projects:      projects,
		Language:      language,
		RemoteConsole: raw.RemoteConsole,
		PhonePage:     page == "tailnet",
		CheckCommand:  strings.TrimSpace(raw.CheckCommand),
		Level:         level,
		Policy:        policy,
	}, nil
}

// ExpandWorkspace resolves ~, environment variables ($VAR, ${VAR}, and %VAR%),
// surrounding quotes from Windows "Copy as path", and rejects relative paths.
// Unset environment variables are left intact, matching Python os.path.expandvars
// so Windows paths containing '$' (such as administrative shares or $ folders) stay intact.
func ExpandWorkspace(value string) (string, error) {
	text := strings.TrimSpace(value)
	if len(text) >= 2 && text[0] == '"' && text[len(text)-1] == '"' {
		text = strings.TrimSpace(text[1 : len(text)-1])
	}
	if text == "" {
		text = "~"
	}
	text = expandWorkspaceEnv(text)
	expanded, err := expandUser(text)
	if err != nil {
		return "", configErr("cannot expand workspace %q", value)
	}
	if !filepath.IsAbs(expanded) {
		return "", wrong("workspace_path", value)
	}
	return filepath.Clean(expanded), nil
}

// TypedFolder is the folder that a person means who types its path or drags it into
// a terminal, which writes "\ " for a space, or puts quotes around the path. The path
// in config.json must not go through this: a name can have a real backslash.
func TypedFolder(text string) string {
	text = strings.TrimSpace(text)
	if path, err := ExpandWorkspace(text); err == nil && IsFolder(path) {
		return text
	}
	if n := len(text); n >= 2 && (text[0] == '\'' || text[0] == '"') && text[n-1] == text[0] {
		return text[1 : n-1]
	}
	if filepath.Separator == '\\' {
		return text
	}
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		if text[i] == '\\' && i+1 < len(text) {
			i++
		}
		b.WriteByte(text[i])
	}
	return b.String()
}

// IsFolder reports whether this folder is there now.
func IsFolder(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func expandWorkspaceEnv(text string) string {
	// Expand Windows %VAR% tokens first when the named variable exists.
	var b strings.Builder
	for i := 0; i < len(text); {
		if text[i] == '%' {
			if end := strings.IndexByte(text[i+1:], '%'); end > 0 {
				name := text[i+1 : i+1+end]
				if isEnvVarName(name) {
					if val, ok := os.LookupEnv(name); ok && val != "" {
						b.WriteString(val)
						i += end + 2
						continue
					}
				}
			}
		}
		b.WriteByte(text[i])
		i++
	}
	// Expand $VAR / ${VAR} only when defined so '$' in folder/share names is preserved.
	s := b.String()
	var out strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '$' || i+1 >= len(s) {
			out.WriteByte(s[i])
			i++
			continue
		}
		if s[i+1] == '{' {
			if end := strings.IndexByte(s[i+2:], '}'); end > 0 {
				name := s[i+2 : i+2+end]
				if val, ok := os.LookupEnv(name); ok {
					out.WriteString(val)
				} else {
					out.WriteString(s[i : i+end+3])
				}
				i += end + 3
				continue
			}
			out.WriteByte(s[i])
			i++
			continue
		}
		if isEnvStart(s[i+1]) {
			j := i + 2
			for j < len(s) && isEnvCont(s[j]) {
				j++
			}
			name := s[i+1 : j]
			if val, ok := os.LookupEnv(name); ok {
				out.WriteString(val)
			} else {
				out.WriteString(s[i:j])
			}
			i = j
			continue
		}
		out.WriteByte(s[i])
		i++
	}
	return out.String()
}

func isEnvStart(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
}

func isEnvCont(c byte) bool {
	return isEnvStart(c) || (c >= '0' && c <= '9')
}

func isEnvVarName(s string) bool {
	if s == "" || !isEnvStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isEnvCont(s[i]) {
			return false
		}
	}
	return true
}

func expandUser(path string) (string, error) {
	if path == "~" {
		return os.UserHomeDir()
	}
	if strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, path[2:]), nil
	}
	if strings.HasPrefix(path, "~") {
		rest := path[1:]
		name := rest
		sub := ""
		if i := strings.IndexAny(rest, `/\`); i >= 0 {
			name = rest[:i]
			sub = rest[i+1:]
		}
		account, err := user.Lookup(name)
		if err != nil {
			return "", err
		}
		if sub == "" {
			return account.HomeDir, nil
		}
		return filepath.Join(account.HomeDir, sub), nil
	}
	return path, nil
}

func normalizePublic(value string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Hostname() == "" {
		return "", wrong("remote_https", value)
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", wrong("public_userinfo", "")
	}
	cleanPath := strings.TrimRight(parsed.Path, "/")
	if cleanPath != "" && cleanPath != "/mcp" {
		return "", wrong("public_path", "")
	}
	host := parsed.Hostname()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	port := ""
	if p := parsed.Port(); p != "" {
		port = ":" + p
	}
	return parsed.Scheme + "://" + host + port, nil
}
