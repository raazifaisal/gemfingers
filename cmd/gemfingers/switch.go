package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"syscall"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/i18n"
	"gemfingers/internal/runtime"
	"gemfingers/internal/settings"
	"gemfingers/internal/tunnel"
)

// carried is what a server hands to itself when it starts again for another project.
// It can only take rights away.
type carried struct {
	To       string    `json:"to"`    // The new project, as it was approved. Something else can be there now.
	From     string    `json:"from"`  // The project before. It comes back when the new one cannot be used.
	Level    string    `json:"level"` // At the end of the old one.
	Until    time.Time `json:"until,omitzero"`
	Served   []string  `json:"served,omitempty"`   // The folders that the owner serves.
	NoBearer bool      `json:"noBearer,omitempty"` // The owner has revoked the static token.
}

const carriedEnv = "GEMFINGERS_SWITCHED"

// takeCarried returns nil for a usual start. No other program gets to see it.
func takeCarried() *carried {
	text := os.Getenv(carriedEnv)
	_ = os.Unsetenv(carriedEnv)
	was := &carried{}
	if text == "" || json.Unmarshal([]byte(text), was) != nil {
		return nil
	}
	return was
}

// into gives the settings the lower level of both, and brings the old project back
// when the new one is gone or is not the approved folder any more. An error means that
// the old one cannot be used either.
func (c *carried) into(cfg config.Config) (config.Config, error) {
	if c == nil {
		return cfg, nil
	}
	if c.Level != runtime.Build.String() {
		cfg.Level = runtime.Look.String()
	}
	i18n.ApplyConfig(cfg.Language)
	cfg.Workspace = c.To
	err := settings.CheckChosen(c.To)
	if err == nil {
		return cfg, nil
	}
	if old := settings.CheckChosen(c.From); old != nil {
		return cfg, errors.Join(err, old)
	}
	fmt.Fprintln(os.Stderr, i18n.T("project.back", map[string]any{"error": err, "path": c.From}))
	if err := settings.ReopenProject(c.From); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	cfg.Workspace = c.From
	return cfg, nil
}

// served are the folders that are still the ones that the owner has chosen.
func (c *carried) served() (folders []string) {
	if c == nil {
		return nil
	}
	for _, one := range c.Served {
		if settings.CheckChosen(one) == nil {
			folders = append(folders, one)
		}
	}
	return folders
}

// until is the end of the level, when it had one.
func (c *carried) until(level string) time.Time {
	if c == nil || c.Level != level {
		return time.Time{}
	}
	return c.Until
}

// start replaces this program with a new one in the same process. It returns only
// when that did not work.
func (c *carried) start(args []string) int {
	fmt.Println(i18n.T("project.again", nil))
	text, err := json.Marshal(c)
	if err == nil {
		var program string
		if program, err = os.Executable(); err == nil {
			err = syscall.Exec(program, append([]string{os.Args[0]}, args...), append(os.Environ(), carriedEnv+"="+string(text)))
		}
	}
	fmt.Fprintln(os.Stderr, i18n.T("project.not_again", map[string]any{"error": err}))
	return 1
}

// serveArgs are the arguments for a server that the panel or the setup form started.
func serveArgs(audit string) []string {
	if audit == "" {
		return []string{"serve", "--no-audit-log"}
	}
	return []string{"serve", "--audit-log", audit}
}

// canStartAgain says why a server cannot switch to another project by itself.
func canStartAgain(cfg config.Config, namedTunnel, fixed bool) error {
	program, err := os.Executable()
	if err == nil {
		_, err = exec.LookPath(program)
	}
	switch {
	case fixed:
		return errors.New(i18n.T("project.fixed", nil))
	case goruntime.GOOS == "windows":
		return errors.New(i18n.T("project.windows", nil))
	case tunnel.NeedsAutoTunnel(cfg) && !namedTunnel:
		return errors.New(i18n.T("project.quick_tunnel", nil))
	case err != nil:
		return errors.New(i18n.T("project.no_program", map[string]any{"error": err}))
	case tunnel.NeedsFunnel(cfg):
		return tunnel.TailscaleReady()
	}
	return nil
}

// namedFolder is the folder that the owner names in a terminal: a path, also from the
// folder where he is, or a name from the list.
func namedFolder(text string, projects []string) (string, error) {
	folder := config.TypedFolder(text)
	if !filepath.IsAbs(folder) && !strings.HasPrefix(folder, "~") {
		full, err := filepath.Abs(folder)
		if err != nil {
			return "", err
		}
		if known, ok := config.ProjectNamed(projects, text); ok && !config.IsFolder(full) {
			return known, nil
		}
		return full, nil
	}
	return config.ExpandWorkspace(folder)
}
