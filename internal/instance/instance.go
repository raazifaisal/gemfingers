package instance

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/i18n"
)

// Live is a GemFingers HTTP process.
type Live struct {
	PID        int
	ListenHost string
	ListenPort int
	MCPURLs    []string
	// Foreign: it uses the port of this data folder, but it is the server of another
	// one. This program does not stop it. Host and URLs are not known.
	Foreign bool
}

// AlreadyRunning means a second serve should not bind.
type AlreadyRunning struct{ Live Live }

func (e *AlreadyRunning) Error() string { return Format(e.Live) }

func path() string { return filepath.Join(config.Dir(), "http.json") }

// Find returns the server of this data folder, which http.json names, when it is
// still alive. With cfg it also returns the server of another folder that uses the
// same port. Every version writes http.json before it listens, so a GemFingers
// server on that port without it belongs to somebody else.
func Find(cfg *config.Config) *Live {
	me := os.Getpid()
	if recorded := read(); recorded != nil && recorded.PID != me {
		if serving(recorded.PID) {
			return recorded
		}
		forget(recorded.PID)
	}
	if cfg == nil {
		return nil
	}
	pid := ListenerPID(cfg.ListenPort)
	if pid == 0 || pid == me || !IsOurs(pid) {
		return nil
	}
	return &Live{PID: pid, ListenPort: cfg.ListenPort, Foreign: true}
}

// Record writes http.json for this process.
func Record(cfg config.Config) error {
	endpoint := config.ResolveEndpoint(cfg)
	if err := os.MkdirAll(config.Dir(), 0o700); err != nil {
		return err
	}
	return write(map[string]any{
		"pid": os.Getpid(), "listenHost": endpoint.ListenHost,
		"listenPort": endpoint.ListenPort, "mcpUrls": endpoint.MCPURLs,
	})
}

func write(record map[string]any) error {
	body, _ := json.MarshalIndent(record, "", "  ")
	body = append(body, '\n')
	target := path()
	temp := target + ".tmp"
	if err := os.WriteFile(temp, body, 0o600); err != nil {
		return err
	}
	if err := os.Rename(temp, target); err != nil {
		_ = os.Remove(temp)
		return err
	}
	return nil
}

// Clear removes http.json when it belongs to this process.
func Clear() { forget(os.Getpid()) }

// forget removes http.json when it still names this process: a new server can have
// written its own.
func forget(pid int) {
	if recorded := read(); recorded != nil && recorded.PID == pid {
		_ = os.Remove(path())
	}
}

// stopTime is how long the server may need to stop: 3 s for open requests, up to
// 3 s to end all programs of the commands, 2 s for the hooks, and a last look at
// the Git settings. After SIGKILL nobody does these.
const stopTime = 12 * time.Second

// Stop sends SIGTERM, then SIGKILL, to the running server of this data folder. It
// returns the server of another folder too, but does nothing to it.
func Stop(cfg *config.Config) *Live {
	live := Find(cfg)
	if live == nil || live.Foreign {
		return live
	}
	_ = signalPID(live.PID, sigTerm)
	deadline := time.Now().Add(stopTime)
	for time.Now().Before(deadline) {
		if !Alive(live.PID) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if Alive(live.PID) {
		_ = signalPID(live.PID, sigKill)
	}
	forget(live.PID)
	return live
}

// Format is the "already running" message.
func Format(live Live) string {
	if live.Foreign {
		next := live.ListenPort + 1
		if next > 65535 {
			next = live.ListenPort - 1
		}
		return i18n.T("live.foreign", map[string]any{"pid": live.PID, "port": live.ListenPort, "next": next})
	}
	var urls strings.Builder
	for _, url := range live.MCPURLs {
		urls.WriteString("  ")
		urls.WriteString(url)
		urls.WriteByte('\n')
	}
	return i18n.T("live.running", map[string]any{
		"pid": live.PID, "host": live.ListenHost, "port": live.ListenPort, "urls": strings.TrimRight(urls.String(), "\n"),
	})
}

// IsOurs reports whether pid looks like this server and not a stdio worker or cloudflared.
func IsOurs(pid int) bool { return ours(Command(pid)) }

func ours(command string) bool {
	command = strings.ToLower(command)
	if command == "" || strings.Contains(command, "cloudflared") {
		return false
	}
	names := []string{"gemfingers", "gemfingers", "gemini-space", "gemini_space"}
	found := false
	for _, name := range names {
		if strings.Contains(command, name) {
			found = true
			break
		}
	}
	if !found {
		return false
	}
	for _, field := range strings.Fields(command) {
		if field == "stdio" || strings.HasSuffix(field, "/stdio") {
			return false
		}
	}
	return true
}

// Alive reports whether pid exists.
func Alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return signalPID(pid, 0) == nil
}

// Command is the process command line (or image name on Windows).
func Command(pid int) string {
	return processCommand(pid)
}

// ListenerPID is the process listening on port, or 0.
func ListenerPID(port int) int {
	return listenerPID(port)
}

// serving reports whether the process of http.json is still our server. When the
// system does not tell what the process is, for example because it has no place for
// one more program, http.json is right.
func serving(pid int) bool {
	if !Alive(pid) {
		return false
	}
	command := Command(pid)
	return command == "" || ours(command)
}

func read() *Live {
	data, err := os.ReadFile(path())
	if err != nil {
		return nil
	}
	var raw map[string]any
	if json.Unmarshal(data, &raw) != nil {
		return nil
	}
	pid, ok := raw["pid"].(float64)
	if !ok {
		return nil
	}
	port, _ := raw["listenPort"].(float64)
	host, _ := raw["listenHost"].(string)
	var urls []string
	if list, ok := raw["mcpUrls"].([]any); ok {
		for _, item := range list {
			if s, ok := item.(string); ok {
				urls = append(urls, s)
			}
		}
	}
	return &Live{PID: int(pid), ListenHost: host, ListenPort: int(port), MCPURLs: urls}
}
