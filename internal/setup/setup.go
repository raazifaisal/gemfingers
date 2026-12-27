package setup

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"gemfingers/internal/config"
	"gemfingers/internal/i18n"
	"gemfingers/internal/pathid"
	"gemfingers/internal/tunnel"
)

// Modes is the connection order used by the setup screen.
var Modes = []string{"local", "tailscale", "cloudflare", "public"}

// ModeLabels returns (mode, label) pairs in screen order.
func ModeLabels(language string) [][2]string {
	out := make([][2]string, len(Modes))
	for i, mode := range Modes {
		out[i] = [2]string{mode, i18n.TLang(language, "mode."+mode, nil)}
	}
	return out
}

// URLLabel is the HTTPS field caption for a remote mode.
func URLLabel(mode, language string) string {
	return i18n.TLang(language, "url."+mode, nil)
}

// URLPlaceholder is the HTTPS field hint for a remote mode.
func URLPlaceholder(mode, language string) string {
	return i18n.TLang(language, "placeholder."+mode, nil)
}

// ModeGuide is the paragraph under the form for the selected connection.
func ModeGuide(connect string, port int, language string) string {
	listen := fmt.Sprintf("127.0.0.1:%d", port)
	switch connect {
	case "local":
		return i18n.TLang(language, "guide.local", map[string]any{"port": port})
	case "tailscale":
		missing := ""
		if tunnel.FindTailscale() == "" {
			missing = i18n.TLang(language, "guide.missing_tailscale", nil)
		}
		return i18n.TLang(language, "guide.tailscale", map[string]any{"missing": missing, "port": port, "listen": listen})
	case "cloudflare":
		missing := ""
		if cf := tunnel.FindCloudflared(); cf.Path == "" {
			missing = i18n.TLang(language, "guide.missing_cloudflared", nil)
		}
		return i18n.TLang(language, "guide.cloudflare", map[string]any{"missing": missing, "listen": listen})
	default:
		return i18n.TLang(language, "guide.public", map[string]any{"port": port})
	}
}

// DefaultPortText is the listen-port field's initial value.
func DefaultPortText(cfg *config.Config) string {
	if cfg == nil || cfg.ListenPort == 0 {
		return strconv.Itoa(config.DefaultPort)
	}
	return strconv.Itoa(cfg.ListenPort)
}

// DefaultWorkspaceText is the workspace field's initial value.
func DefaultWorkspaceText(cfg *config.Config) string {
	if cfg != nil && strings.TrimSpace(cfg.Workspace) != "" {
		return cfg.Workspace
	}
	// The folder this was started from is a good guess when it is a project.
	if here, err := os.Getwd(); err == nil && config.CheckWorkspace(here) == nil {
		return here
	}
	return ""
}

// Result is what the setup UI returns.
type Result struct {
	Config  config.Config
	Start   bool
	Created bool
	Token   string
	Path    string
}

var httpsURL = regexp.MustCompile(`https://[A-Za-z0-9._:-]+`)

// FromForm validates the setup form fields and builds a Config.
func FromForm(connect, portText, publicURL, workspace, language string, hold int) (config.Config, error) {
	port, err := strconv.Atoi(strings.TrimSpace(portText))
	if err != nil {
		return config.Config{}, &config.Error{Msg: i18n.TLang(language, "err.port_int", nil)}
	}
	url := strings.TrimSpace(publicURL)
	if connect == "public" && url == "" {
		return config.Config{}, &config.Error{Msg: i18n.TLang(language, "missing_url.public", nil)}
	}
	var public any
	if connect != "local" && url != "" {
		public = url
	}
	if hold == 0 {
		hold = config.DefaultHold
	}
	if language == "" {
		language = i18n.Current()
	}
	if folder, err := config.ExpandWorkspace(workspace); err == nil && strings.TrimSpace(workspace) != "" {
		workspace = pathid.Canonical(folder) // Without links. See settings.OpenProject.
	}
	raw := map[string]any{
		"connect": connect, "listenPort": port, "publicBaseUrl": public,
		"holdMs": hold, "workspace": workspace, "language": language,
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return config.Config{}, err
	}
	cfg, err := config.Parse(encoded)
	if err != nil {
		return config.Config{}, err
	}
	if err := config.CheckWorkspace(cfg.Workspace); err != nil {
		return config.Config{}, err
	}
	return cfg, nil
}

// Preview is the live summary under the form.
func Preview(connect, portText, publicURL, workspace, language string) string {
	port, err := strconv.Atoi(strings.TrimSpace(portText))
	if err != nil {
		return i18n.TLang(language, "preview.port_int", nil)
	}
	host := "127.0.0.1"
	work := ""
	if strings.TrimSpace(workspace) != "" {
		if work, err = config.ExpandWorkspace(workspace); err != nil {
			return err.Error()
		}
	}
	if err := config.CheckWorkspace(work); err != nil {
		return err.Error()
	}
	lines := []string{
		i18n.TLang(language, "preview.listen", map[string]any{"host": host, "port": port}),
		i18n.TLang(language, "preview.local_client", map[string]any{"port": port}),
		i18n.TLang(language, "preview.workspace", map[string]any{"work": work}),
	}
	if info, err := os.Stat(work); err != nil || !info.IsDir() { // Such as /path/to/project, copied as it is.
		lines = append(lines, i18n.TLang(language, "preview.no_folder", nil))
	}
	if connect == "local" {
		lines = append(lines, i18n.TLang(language, "preview.gemini_no", nil))
		return strings.Join(lines, "\n")
	}
	shown := publicHost(publicURL)
	if shown != "" {
		lines = append(lines, i18n.TLang(language, "preview.gemini_url", map[string]any{"url": shown}))
		if connect == "cloudflare" && strings.Contains(shown, "trycloudflare.com") {
			lines = append(lines, i18n.TLang(language, "preview.cloudflare_temp", nil))
		}
	} else if connect == "cloudflare" {
		lines = append(lines, i18n.TLang(language, "preview.cloudflare_auto", nil))
	} else if connect == "tailscale" {
		lines = append(lines, i18n.TLang(language, "preview.tailscale_auto", nil))
	} else {
		lines = append(lines, i18n.TLang(language, "preview.need_https", nil))
	}
	return strings.Join(lines, "\n")
}

// ClientLines is the summary printed after saving.
func ClientLines(cfg config.Config) []string {
	return strings.Split(Preview(cfg.Connect, strconv.Itoa(cfg.ListenPort), cfg.PublicBaseURL, cfg.Workspace, cfg.Language), "\n")
}

func publicHost(value string) string {
	text := strings.TrimRight(strings.TrimSpace(value), "/")
	if strings.HasSuffix(text, "/mcp") {
		text = text[:len(text)-4]
	}
	if !strings.HasPrefix(strings.ToLower(text), "https://") {
		return ""
	}
	return text
}
