package runtime

import (
	"os"
	"path/filepath"
	"regexp"

	"gemfingers/internal/config"
	"gemfingers/internal/netproxy"
	"gemfingers/internal/toolerr"
)

// policy is what a command of this level may reach of the owner's policy.
func (l Level) policy(p config.Policy) config.Policy {
	switch l {
	case Look:
		p.Network, p.AllowHosts, p.AllowPorts, p.AllowSSH = config.NetworkOff, nil, nil, false
	case Wide:
		p.AnyPublicHost = true
	}
	return p
}

// foldersFor returns the private folders for a command. Look has its own ones. In
// the folders of Build, a command can have made a hard link to a file of the
// project, and the sandbox knows only names: a write to it would change the file.
func (rt *Runtime) foldersFor(l Level) (*sandboxDirs, error) {
	dirs, err := rt.sandboxFolders()
	if err != nil || l != Look {
		return dirs, err
	}
	rt.sandboxMu.Lock()
	defer rt.sandboxMu.Unlock()
	if dirs.look != nil {
		return dirs.look, nil
	}
	root := filepath.Join(dirs.root, "look")
	look := &sandboxDirs{
		root: dirs.root, bin: dirs.bin, // The census knows our commands by the root.
		home: filepath.Join(root, "home"), tmp: filepath.Join(root, "tmp"), cache: filepath.Join(root, "cache"),
	}
	if err := look.make(look.home, look.tmp); err != nil {
		return nil, err
	}
	home, _ := os.UserHomeDir()
	projectGitConfig(home, look.home)
	dirs.look = look
	return look, nil
}

// mayRead refuses input for a command that may do more than the level or the role
// allows now. A step down stops such commands, but a stop can fail.
func (t *Task) mayRead() error {
	t.mu.Lock()
	f := t.family
	t.mu.Unlock()
	if f == nil { // It has just ended, and the write to it will say so.
		return nil
	}
	now := t.rt.rights()
	if now.role != nil && !now.role.has("run_command") { // Input for a shell is a command.
		return toolerr.Newf("%s takes no input: the role %q does not have the tool run_command.", t.ID, now.role.Name)
	}
	if f.rights.beyond(now) {
		return toolerr.Newf("%s takes no input: it was started when the level or the role allowed more than now (%s). Stop it with manage_task Action \"kill\".", t.ID, now.level)
	}
	return nil
}

// closedInLook is what programs print when the sandbox of Look refuses a change
// or an address.
var closedInLook = regexp.MustCompile(`(?i)\b(EPERM|EROFS|EACCES|ENOTFOUND|EAI_AGAIN)\b|operation not permitted|permission denied|read-only file system|could ?n[o']t resolve|name or service not known|nodename nor servname|temporary failure in name resolution|network is unreachable`)

// lookHint explains the refusals of the sandbox in Look. Hints about hosts and
// ports are for the other levels: there the owner can open one.
func lookHint(o outcome) string {
	if !closedInLook.Match(o.output) {
		return ""
	}
	return "The level is look: commands can read the project, but they cannot change it, and they have no internet. If the task needs a change, ask the owner to set the level to build."
}

// mayReach is what the proxy asks for each connection of a command.
func (rt *Runtime) mayReach(host string) bool {
	policy, level := rt.Policy(), rt.Effective()
	if policy.Network != "" && policy.Network != config.NetworkList || level == Look {
		return false
	}
	if netproxy.Match(policy.AllowHosts, host) {
		return true
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return level == Wide && host != rt.levels.publicHost
}

// cutHosts ends the connections of commands to hosts that are closed now, such as
// those from the time of Wide.
func (rt *Runtime) cutHosts() {
	rt.sandboxMu.Lock()
	proxy := rt.proxy
	rt.sandboxMu.Unlock()
	if proxy != nil {
		proxy.Cut()
	}
}
