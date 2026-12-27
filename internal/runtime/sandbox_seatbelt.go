package runtime

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gemfingers/internal/config"
)

//go:embed sandbox_base.sbpl
var seatbeltBase string

// hiddenRoots hold private data of the owner, of other users, and of other
// programs. Names in them stay visible, contents do not, so that a tool that
// looks for a file in a parent folder gets "not found" instead of an error.
var hiddenRoots = []string{"/private/tmp", "/private/var/folders", "/private/var/tmp", "/opt/homebrew/var", "/usr/local/var"}

// seatbeltProfile writes the macOS sandbox rules for one command. When several
// rules match, the last one wins.
func seatbeltProfile(box sandbox) string {
	p := &profile{}
	p.WriteString(seatbeltBase)
	box.fileRules(p)
	box.networkRules(p)
	p.WriteString(censusRule(runService(box.dirs.root), taskService(box.mark)))
	return p.String()
}

// censusRule allows services that do not exist, so that the server can ask macOS
// which programs have this profile.
func censusRule(services ...string) string {
	p := &profile{}
	for _, service := range services {
		p.rule("allow mach-lookup", fmt.Sprintf(`(global-name "%s")`, sbplString(service)))
	}
	return p.String()
}

type profile struct{ strings.Builder }

func (p *profile) rule(action string, filters ...string) {
	if len(filters) > 0 {
		fmt.Fprintf(p, "(%s\n  %s)\n", action, strings.Join(filters, "\n  "))
	}
}

func filters(kind string, paths ...string) []string {
	var out []string
	for _, path := range paths {
		if path == "" {
			continue
		}
		if path = Canonical(path); path != "/" {
			out = append(out, fmt.Sprintf(`(%s "%s")`, kind, sbplString(path)))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (box sandbox) fileRules(p *profile) {
	hidden := slices.Clone(hiddenRoots)
	if !box.policy.ShowHome {
		hidden = append(hidden, box.home, "/Users", "/Volumes")
	}
	p.rule("deny file-read*", filters("subpath", hidden...)...)
	p.rule("allow file-read-metadata", filters("subpath", hidden...)...)
	p.rule("allow file-read*", filters("subpath", box.readable...)...)
	p.rule("deny file-read* file-read-metadata", filters("subpath", box.credentialPaths()...)...)
	p.rule("allow file-read* file-read-metadata", filters("subpath", box.dirs.bin)...) // Inside our closed data folder.
	p.rule("allow file-read* file-read-metadata", filters("subpath", box.readOnly...)...)
	if box.policy.AllowSSH {
		files := safeSSHFiles(box.home)
		p.rule("allow file-read* file-read-metadata", filters("literal", files...)...)
		p.rule("allow file-read-metadata", filters("path-ancestors", files...)...)
	}

	all := []string{box.workspace, box.dirs.home, box.dirs.tmp, box.dirs.cache}
	writable := all
	if box.look || len(box.only) > 0 {
		writable = slices.Concat(all[1:], box.only)
		p.rule("allow file-read* file-read-metadata", filters("subpath", box.workspace)...)
		p.rule("allow file-read-metadata", filters("path-ancestors", box.workspace)...)
		p.rule("deny file-write*", filters("subpath", box.workspace)...)
	}
	p.rule("allow file-read* file-read-metadata file-write*", filters("subpath", writable...)...)
	p.rule("allow file-read-metadata", filters("path-ancestors", writable...)...)
	p.rule("deny file-write*", filters("subpath", box.readOnlyInside(all)...)...)
	p.rule("deny file-write*", filters("subpath", box.keep...)...)
	// With another folder in its place, a kept name would get new content.
	p.rule("deny file-write-create file-write-unlink", filters("literal", box.above(box.keep)...)...)

	p.rule("deny file-write-unlink", filters("literal", writable...)...)
	// Git runs hooks later, outside the sandbox. A command cannot write them, and
	// cannot point git at another folder with hooks: not by replacing .git, not
	// with a .git file, and not with commondir. Seatbelt ignores letter case here.
	p.rule("deny file-write-unlink file-write-data", filters("literal", filepath.Join(box.workspace, ".git"))...)
	p.rule("deny file-write*", fmt.Sprintf(`(require-all (subpath "%s") (regex #"/\.git/(modules/.+/)?(hooks|commondir)(/|$)"))`, sbplString(box.workspace)))

	// Last, so that no other rule opens the audit log.
	p.rule("deny file-read* file-read-metadata file-write*", filters("literal", box.denied...)...)
}

// readOnlyInside returns the --sandbox-ro paths, without those that would make
// a whole writable folder read-only.
func (box sandbox) readOnlyInside(writable []string) []string {
	return slices.DeleteFunc(slices.Clone(box.readOnly), func(path string) bool {
		path = Canonical(path)
		return slices.ContainsFunc(writable, func(dir string) bool { return dir == path || Within(dir, path) })
	})
}

// networkRules use the tcp and udp filters throughout. With the ip filter,
// macOS 27 ignores "deny localhost:PORT" after "allow localhost:*".
func (box sandbox) networkRules(p *profile) {
	p.rule("allow network-bind", `(local tcp "*:*")`, `(local udp "*:*")`)
	// Other devices on the network cannot connect to a server that a command starts.
	p.rule("allow network-inbound", `(local tcp "localhost:*")`, `(local udp "localhost:*")`)
	target := "localhost"
	if box.policy.Network == config.NetworkOpen {
		target = "*"
	}
	p.rule("allow network-outbound", fmt.Sprintf(`(remote tcp "%s:*")`, target), fmt.Sprintf(`(remote udp "%s:*")`, target))
	var bind, connect []string
	for proto, list := range map[string][]int{"tcp": box.closed.tcp, "udp": box.closed.udp} {
		for _, port := range list {
			bind = append(bind, fmt.Sprintf(`(local %s "*:%d")`, proto, port))
			host := target
			if port == 80 || port == 443 {
				host = "localhost" // Keep the web open when a local program uses these ports.
			}
			connect = append(connect, fmt.Sprintf(`(remote %s "%s:%d")`, proto, host, port))
		}
	}
	slices.Sort(bind)
	slices.Sort(connect)
	p.rule("deny network-bind", bind...)
	p.rule("deny network-outbound", connect...)

	sockets := filters("subpath", box.workspace, box.dirs.home, box.dirs.tmp)
	if box.look || len(box.only) > 0 { // A server behind a socket in the project could change it.
		sockets = filters("subpath", append([]string{box.dirs.home, box.dirs.tmp}, box.only...)...)
	}
	p.rule("allow network-bind network-inbound", wrapFilters("local unix-socket", sockets)...)
	p.rule("allow network-outbound", wrapFilters("remote unix-socket", sockets)...)
	if box.policy.AllowSSH {
		if agent := os.Getenv("SSH_AUTH_SOCK"); agent != "" {
			p.rule("allow network-outbound", wrapFilters("remote unix-socket", filters("path-literal", agent))...)
		}
	}
	if box.policy.Network == config.NetworkOpen {
		// Name lookup. It can carry data out, so the other modes leave it to the proxy.
		p.rule("allow network-outbound", `(remote unix-socket (path-literal "/private/var/run/mDNSResponder"))`)
	}
	if box.policy.Network == config.NetworkOpen || box.policy.Network == config.NetworkList && (len(box.policy.AllowHosts) > 0 || box.policy.AnyPublicHost) {
		// Go programs and pip cannot check certificates without the first service.
		// Apple's own curl, git, and python3 need the second. The cost: the services
		// may fetch an address that a certificate names, and that request does not
		// pass the proxy. So they stay closed until the owner allows a first host.
		p.rule("allow mach-lookup", `(global-name "com.apple.trustd.agent")`, `(global-name "com.apple.TrustEvaluationAgent")`)
	}
}

func wrapFilters(kind string, inner []string) []string {
	out := make([]string, len(inner))
	for i, filter := range inner {
		out[i] = fmt.Sprintf("(%s %s)", kind, filter)
	}
	return out
}

func sbplString(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case 0, '\r', '\n':
			continue
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
