package runtime

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"

	"gemfingers/internal/config"
	"gemfingers/internal/guard"
	"gemfingers/internal/netproxy"
)

// sandbox is everything that one command may reach.
type sandbox struct {
	mark      string // Of the command, for the census.
	workspace string
	home      string // The real home folder.
	dirs      *sandboxDirs
	policy    config.Policy
	look      bool              // The level look: the workspace is read only.
	only      []string          // From the role: the only places in the workspace that can change. Empty: all.
	keep      []string          // From the role: places that cannot change.
	role      *RoleLimits       // Where only and keep come from.
	readable  []string          // Toolchains outside the system folders.
	readOnly  []string          // From --sandbox-ro.
	denied    []string          // The audit log.
	closed    ports             // Local ports that commands may not use.
	env       map[string]string // Variables that point into the sandbox.
}

type ports struct{ tcp, udp []int }

// browserDebugPorts let whoever connects control a browser. They stay closed
// even while nobody listens, because the browser can start later.
var browserDebugPorts = []int{9222, 9223, 9224, 9225, 9226, 9227, 9228, 9229}

// sandboxCommand puts cmd into the sandbox of this system. It also returns what
// the command may reach. The caller must be between enter and leave, mark is the
// mark of its family, and may is what the level and the role allow it.
func (rt *Runtime) sandboxCommand(cmd *exec.Cmd, workspace, mark string, may rights) (*exec.Cmd, *sandbox, error) {
	policy := rt.Policy()
	if policy.Network == "" {
		policy.Network = config.NetworkList
	}
	policy.ShowHome = !rt.HomeHidden()
	policy = may.level.policy(policy)
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, nil, err
	}
	dirs, err := rt.foldersFor(may.level)
	if err != nil {
		return nil, nil, err
	}
	env := dirs.env()
	path := mergeEnvPath(os.Getenv("PATH"))
	tools, readable := toolchainDirs(home, path)
	maps.Copy(env, tools)
	if dirs.bin != "" && path != "" {
		env["PATH"] = dirs.bin + string(os.PathListSeparator) + path
	}
	box := &sandbox{
		mark: mark, workspace: Canonical(workspace), look: may.level == Look, home: Canonical(home), dirs: dirs, policy: policy,
		readable: readable, readOnly: rt.SandboxReadOnly(), denied: rt.auditDeniedPaths(), env: env,
	}
	if err := box.limit(may); err != nil {
		return nil, nil, err
	}
	if sandboxSharesLocalhost {
		if box.closed, err = rt.portRules(policy, env); err != nil {
			return nil, nil, err
		}
	}
	wrapped, err := wrapSandboxCommand(cmd, *box)
	return wrapped, box, err
}

// portRules returns the local ports that a command may not use. With a list of
// allowed hosts, it also points the command at the proxy.
func (rt *Runtime) portRules(policy config.Policy, env map[string]string) (ports, error) {
	proxy, err := rt.networkProxy()
	if err != nil {
		return ports{}, err
	}
	closed, err := portsOfOthers(rt.ownsProcess)
	if err != nil {
		return ports{}, fmt.Errorf("cannot list the open ports of this computer: %w", err)
	}
	// The proxy is outside the sandbox too. If it is not in the list, the list is wrong.
	if !slices.Contains(closed.tcp, proxy.Port()) {
		return ports{}, errors.New("the system gave an incomplete list of open ports")
	}
	open := slices.Clone(policy.AllowPorts)
	if policy.Network == config.NetworkList {
		open = append(open, proxy.Port())
		maps.Copy(env, proxyEnv(proxy.Port()))
	}
	return ports{tcp: closedPorts(closed.tcp, open), udp: closedPorts(closed.udp, open)}, nil
}

// closedPorts adds the browser debug ports and removes the open ones. The ports
// of the approval page come last, so that nothing opens them.
func closedPorts(busy, open []int) []int {
	all := slices.Concat(busy, browserDebugPorts)
	all = slices.DeleteFunc(all, func(port int) bool { return slices.Contains(open, port) })
	all = append(all, ownerPorts...)
	slices.Sort(all)
	return slices.Compact(all)
}

func proxyEnv(port int) map[string]string {
	env := map[string]string{"NODE_USE_ENV_PROXY": "1"}
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"} {
		env[name] = fmt.Sprintf("http://127.0.0.1:%d", port)
		env[strings.ToLower(name)] = env[name]
	}
	env["NO_PROXY"] = "localhost,127.0.0.1,::1"
	env["no_proxy"] = env["NO_PROXY"]
	return env
}

// credentialPaths are the files and folders that no command may read.
func (box sandbox) credentialPaths() []string {
	paths := guard.SensitiveRoots()
	if box.policy.ShowHome {
		paths = append(paths, personalPaths(box.home)...)
	}
	return paths
}

// SandboxHome is the private $HOME of sandboxed commands. It is empty when the
// sandbox is off.
func (rt *Runtime) SandboxHome() string {
	if !rt.SandboxActive() {
		return ""
	}
	dirs, err := rt.sandboxFolders()
	if err != nil {
		return ""
	}
	return dirs.home
}

func (rt *Runtime) sandboxFolders() (*sandboxDirs, error) {
	rt.sandboxMu.Lock()
	defer rt.sandboxMu.Unlock()
	if rt.dirs != nil {
		return rt.dirs, nil
	}
	home, _ := os.UserHomeDir()
	dirs, err := prepareSandboxDirs(config.Dir(), rt.Workspace, home)
	if err != nil {
		return nil, fmt.Errorf("cannot make the private folders for commands in %s: %w", config.Dir(), err)
	}
	rt.dirs = dirs
	return dirs, nil
}

func (rt *Runtime) networkProxy() (*netproxy.Proxy, error) {
	rt.sandboxMu.Lock()
	defer rt.sandboxMu.Unlock()
	if rt.proxy != nil {
		return rt.proxy, nil
	}
	proxy, err := netproxy.Start(rt.mayReach, rt.NoteBlockedHost)
	if err != nil {
		return nil, fmt.Errorf("cannot start the network proxy for commands: %w", err)
	}
	rt.proxy = proxy
	return proxy, nil
}

// closeSandbox stops the proxy and removes the private folders of this run.
func (rt *Runtime) closeSandbox() {
	rt.sandboxMu.Lock()
	defer rt.sandboxMu.Unlock()
	if rt.proxy != nil {
		rt.proxy.Close()
		rt.proxy = nil
	}
	rt.dirs.remove()
	rt.dirs = nil
}

// ownCommand remembers the session of a started command, so that later commands
// may use the ports that it opens. It forgets ended commands, because the
// system gives their process numbers to other programs.
func (rt *Runtime) ownCommand(pid int) {
	rt.sandboxMu.Lock()
	defer rt.sandboxMu.Unlock()
	maps.DeleteFunc(rt.commandPIDs, func(old int, _ struct{}) bool { return commandEnded(old) })
	if rt.commandPIDs == nil {
		rt.commandPIDs = map[int]struct{}{}
	}
	rt.commandPIDs[pid] = struct{}{}
}

// ownsProcess reports whether pid was started by one of our commands. Each
// command leads its own process session, and its children stay in it.
func (rt *Runtime) ownsProcess(pid int) bool {
	rt.sandboxMu.Lock()
	defer rt.sandboxMu.Unlock()
	_, ok := rt.commandPIDs[processSession(pid)]
	return ok
}
