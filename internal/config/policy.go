package config

import (
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gemfingers/internal/pathid"
)

// Network modes for commands.
const (
	// NetworkList lets commands reach only AllowHosts, through the server's proxy.
	NetworkList = "list"
	// NetworkOff gives commands no internet at all.
	NetworkOff = "off"
	// NetworkOpen gives commands the internet without a filter.
	NetworkOpen = "open"
)

// Policy is what a sandboxed command may reach. The zero value is the strictest
// one: no hosts, no ports of other programs, no SSH, and the home folder hidden.
type Policy struct {
	Network    string   // NetworkList, NetworkOff, or NetworkOpen. Empty means NetworkList.
	AllowHosts []string // Host names for NetworkList, such as registry.npmjs.org or *.example.com.
	AllowPorts []int    // Ports of other local programs that commands may use.
	PassEnv    []string // Extra environment variables that commands receive.
	AllowSSH   bool     // Give commands ~/.ssh/config, known_hosts, and the SSH agent.
	ShowHome   bool     // Do not hide the home folder from commands.

	// AnyPublicHost opens every public host on ports 80 and 443, through the proxy.
	// Only the level wide sets it, for one command. It is in no file.
	AnyPublicHost bool
}

// Keep takes over what init and the setup screen do not ask for, so that they
// do not delete it. One thing starts closed again: in local mode, remoteConsole
// opened nothing, but in a remote mode it opens the console to the internet.
func (c *Config) Keep(old Config) {
	c.Policy = old.Policy.Clone()
	c.CheckCommand = old.CheckCommand
	c.PhonePage = old.PhonePage
	c.Level = old.Level
	c.Projects = withProject(withProject(old.Projects, old.Workspace), c.Workspace)
	c.RemoteConsole = old.RemoteConsole && (old.Connect != "local" || c.Connect == "local")
}

// Reach lists the settings that are not the default and that open or close
// something, or choose what runs, in the form that "config set" reads.
func (c Config) Reach() []string {
	p := c.Policy
	ports := make([]string, len(p.AllowPorts))
	for i, port := range p.AllowPorts {
		ports[i] = itoa(port)
	}
	var lines []string
	add := func(differs bool, key, value string) {
		if differs {
			lines = append(lines, key+"="+value)
		}
	}
	add(p.Network != "" && p.Network != NetworkList, "network", p.Network)
	add(len(p.AllowHosts) > 0, "allow-hosts", strings.Join(p.AllowHosts, ","))
	add(len(p.AllowPorts) > 0, "allow-ports", strings.Join(ports, ","))
	add(len(p.PassEnv) > 0, "pass-env", strings.Join(p.PassEnv, ","))
	add(p.AllowSSH, "allow-ssh", "true")
	add(p.ShowHome, "show-home", "true")
	add(c.CheckCommand != "", "check-command", c.CheckCommand)
	add(c.Level == "look", "level", c.Level)
	add(c.RemoteConsole, "remote-console", "true")
	add(c.PhonePage, "approval-page", "tailnet")
	return lines
}

// Clone returns a copy that shares no slices.
func (p Policy) Clone() Policy {
	p.AllowHosts = slices.Clone(p.AllowHosts)
	p.AllowPorts = slices.Clone(p.AllowPorts)
	p.PassEnv = slices.Clone(p.PassEnv)
	return p
}

var (
	hostPattern = regexp.MustCompile(`^(\*\.)?[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)
	envPattern  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// Normalize checks the policy and puts it in its stored form.
func (p Policy) Normalize() (Policy, error) {
	switch p.Network {
	case "":
		p.Network = NetworkList
	case NetworkList, NetworkOff, NetworkOpen:
	default:
		return Policy{}, configErr("network must be list, off, or open")
	}
	var hosts []string
	for _, raw := range p.AllowHosts {
		host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), "."))
		if net.ParseIP(host) != nil || !hostPattern.MatchString(host) {
			return Policy{}, wrong("host_name", raw)
		}
		hosts = append(hosts, host)
	}
	slices.Sort(hosts)
	p.AllowHosts = slices.Compact(hosts)
	for _, port := range p.AllowPorts {
		if port < 1 || port > 65535 {
			return Policy{}, wrong("listen_port", port)
		}
	}
	for _, name := range p.PassEnv {
		if !envPattern.MatchString(name) {
			return Policy{}, wrong("env_name", name)
		}
	}
	return p, nil
}

// CheckWorkspace refuses a folder that is too wide to hand to a remote model:
// no folder at all, the home folder or anything above it, a folder that holds
// app data or many projects at once, and system folders.
func CheckWorkspace(path string) error {
	return CheckWorkspaceFor(path, "gemfingers config set workspace=/path/to/project")
}

// CheckWorkspaceFor is CheckWorkspace for a command that takes the folder
// itself. The message names this command as the next step.
func CheckWorkspaceFor(path, command string) error {
	if strings.TrimSpace(path) == "" {
		return configErr("No workspace is set. Choose one project folder: %s", command)
	}
	ws := pathid.Canonical(path)
	refuse := func(why string) error {
		return configErr("The workspace cannot be %s: %s. Choose one project folder: %s", ws, why, command)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		home = pathid.Canonical(home)
		if pathid.MaybeSame(ws, home) || pathid.MaybeWithin(home, ws) {
			return refuse("it contains your whole home folder")
		}
		for _, name := range []string{"Desktop", "Documents", "Downloads", "Library"} {
			if pathid.MaybeSame(ws, filepath.Join(home, name)) {
				return refuse("it is a shared folder, not a project")
			}
		}
		if pathid.MaybeWithin(ws, filepath.Join(home, "Library", "Application Support")) {
			return refuse("it holds the data of other apps")
		}
	}
	if pathid.MaybeSame(ws, Dir()) || pathid.MaybeWithin(ws, Dir()) || pathid.MaybeWithin(Dir(), ws) {
		return refuse("it contains the settings and password of this server")
	}
	if filepath.Dir(ws) == ws {
		return refuse("it is a whole disk")
	}
	for _, root := range systemFolders {
		if pathid.MaybeSame(ws, root) || pathid.MaybeWithin(ws, root) {
			return refuse("it is a system folder")
		}
	}
	for _, root := range sharedFolders {
		if pathid.MaybeSame(ws, root) || (filepath.Dir(root) != root && pathid.MaybeWithin(root, ws)) {
			return refuse("it is a shared folder, not a project")
		}
	}
	return nil
}

var (
	systemFolders = []string{"/System", "/bin", "/sbin", "/usr/bin", "/usr/sbin", "/usr/lib", "/etc", "/private/etc", "/private/var/db", "/dev", "/proc", "/sys", "/boot", "/Library"}
	sharedFolders = []string{"/Users", "/home", "/Applications", "/Volumes", "/mnt", "/opt", "/usr", "/usr/local", "/var", "/private", "/private/var", "/private/tmp", "/tmp", "/opt/homebrew"}
)
