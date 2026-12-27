// Package gitcmd starts the git program without any setting of the project,
// the user, or the system, because Git settings can start other programs.
package gitcmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"gemfingers/internal/pathid"
)

// Program is the git program with a clean environment.
type Program struct {
	bin string
	dir string
	env []string
}

// Find looks for git. It refuses one that the workspace holds. Each command
// runs in dir, which also stands for the repository and the home folder.
func Find(workspace, dir string) (*Program, error) {
	bin, err := exec.LookPath("git")
	if err != nil {
		return nil, errors.New("The git program was not found. Install it (on a Mac: xcode-select --install).")
	}
	if real := pathid.Canonical(bin); pathid.MaybeWithin(real, workspace) {
		return nil, fmt.Errorf("The git program is inside the workspace (%s), so it is not safe to run.", real)
	}
	p := &Program{bin: bin, dir: dir, env: []string{
		"PATH=" + strings.Join([]string{filepath.Dir(bin), "/usr/bin", "/bin"}, string(os.PathListSeparator)),
		"HOME=" + dir, "XDG_CONFIG_HOME=" + dir, "GIT_DIR=" + dir, "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_SYSTEM=" + os.DevNull, "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_ATTR_NOSYSTEM=1", "GIT_LITERAL_PATHSPECS=1", "GIT_TERMINAL_PROMPT=0", "GIT_DEFAULT_HASH=sha1",
	}}
	for _, name := range []string{"SYSTEMROOT", "TEMP", "TMP"} { // Windows programs need these.
		if value := os.Getenv(name); value != "" {
			p.env = append(p.env, name+"="+value)
		}
	}
	return p, nil
}

// Command prepares one call.
func (p *Program) Command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, p.bin, args...)
	cmd.Dir = p.dir
	cmd.Env = p.env[:len(p.env):len(p.env)]
	cmd.WaitDelay = 5 * time.Second
	return cmd
}
