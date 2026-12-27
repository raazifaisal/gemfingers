package runtime

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/netproxy"
)

// wideLab has a proxy with names of its own. Each connection that the proxy opens
// ends at a server that sends back what it gets, so nothing goes to the internet.
func wideLab(t *testing.T) (*commandLab, *time.Time) {
	lab := newCommandLab(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(conn, conn); _ = conn.Close() }()
		}
	}()
	names := map[string]string{
		"listed.example": "93.184.216.34", "any.example": "93.184.216.35", "mac.example.ts.net": "93.184.216.36",
		"router.example": "192.168.1.1", "tailnet.example": "100.100.100.100", "self.example": "127.0.0.1", "cloud.example": "169.254.169.254",
	}
	proxy, err := netproxy.StartWith(lab.rt.mayReach, lab.rt.NoteBlockedHost, func(_ context.Context, host string) ([]netip.Addr, error) {
		addr, err := netip.ParseAddr(names[host])
		return []netip.Addr{addr}, err
	}, func(ctx context.Context, network, address string) (net.Conn, error) {
		if !strings.HasPrefix(address, "93.184.216.") {
			t.Errorf("the proxy opened a connection to %s", address)
			return nil, errors.New("refused by the test")
		}
		return (&net.Dialer{}).DialContext(ctx, network, ln.Addr().String())
	})
	if err != nil {
		t.Fatal(err)
	}
	lab.rt.proxy = proxy
	lab.rt.SetPolicy(config.Policy{AllowHosts: []string{"listed.example"}})
	lab.rt.SetAddresses("http://127.0.0.1:22076/web", "Mac.example.ts.net")
	now := time.Now()
	lab.rt.levels.clock = func() time.Time { return now }
	return lab, &now
}

const tryHosts = `/usr/bin/python3 - <<'END'
import os, socket
port = int(os.environ["HTTPS_PROXY"].rsplit(":", 1)[1])
def go(address):
    s = socket.create_connection(("127.0.0.1", port), 5)
    s.sendall(("CONNECT %s HTTP/1.1\r\nHost: x\r\n\r\n" % address).encode())
    print(address, s.recv(500).split(b" ")[1].decode())
for address in ["listed.example:443", "any.example:443", "any.example:80", "any.example:8444", "any.example:22", "93.184.216.35:443", "127.0.0.1:443",
    "router.example:443", "tailnet.example:443", "self.example:443", "cloud.example:80", "mac.example.ts.net:443", "MAC.example.ts.net.:443"]:
    go(address)
END`

func TestWideOpensPublicHostsAndNothingElse(t *testing.T) {
	lab, now := wideLab(t)
	const inBuild = "listed.example:443 200\nany.example:443 403\nany.example:80 403\n"
	const closed = "any.example:8444 403\nany.example:22 403\n93.184.216.35:443 403\n127.0.0.1:443 403\n" +
		"router.example:443 403\ntailnet.example:443 403\nself.example:443 403\ncloud.example:80 403\nmac.example.ts.net:443 403\nMAC.example.ts.net.:443 403\n"
	if out := lab.works(tryHosts); !strings.Contains(out, inBuild+closed) {
		t.Fatalf("in build: %s", out)
	}
	lab.level(Wide, 0)
	if out := lab.works(tryHosts); !strings.Contains(out, "listed.example:443 200\nany.example:443 200\nany.example:80 200\n"+closed) {
		t.Errorf("in wide: %s", out)
	}
	lab.rt.mu.Lock()
	*now = now.Add(WideTime - time.Second)
	lab.rt.mu.Unlock()
	if lab.rt.Effective() != Wide {
		t.Error("wide ended too early")
	}
	lab.rt.mu.Lock()
	*now = now.Add(time.Second)
	lab.rt.mu.Unlock()
	if out := lab.works(tryHosts); !strings.Contains(out, inBuild+closed) {
		t.Errorf("after the end of wide: %s", out)
	}
	if hosts := lab.rt.Policy().AllowHosts; len(hosts) != 1 || lab.rt.Policy().AnyPublicHost {
		t.Errorf("wide left something in the policy: %+v", lab.rt.Policy())
	}
}

// A role below wide closes the hosts again, and a role opens none by itself.
func TestTheHostsOfWideNeedTheOwnerAndTheRole(t *testing.T) {
	lab, _ := wideLab(t)
	for _, owner := range []Level{Wide, Build, Look} {
		lab.level(owner, 0)
		for _, role := range []Level{Wide, Build, Look} {
			lab.rt.SetRoleLimits(&RoleLimits{Name: "x", Level: role})
			if got, want := lab.rt.mayReach("any.example"), owner == Wide && role == Wide; got != want {
				t.Errorf("a role with %s under %s reaches any host: %v", role, owner, got)
			}
			if got, want := lab.rt.mayReach("listed.example"), owner != Look && role != Look; got != want {
				t.Errorf("a role with %s under %s reaches a host of the list: %v", role, owner, got)
			}
		}
	}
}

// A tunnel that was opened in Wide must not live longer than Wide. The command
// itself goes on, because build allows it.
func TestTheEndOfWideCutsOpenTunnels(t *testing.T) {
	lab, now := wideLab(t)
	lab.level(Wide, 0)
	id := lab.stays(`/usr/bin/python3 -u - <<'END'
import os, socket, time
port = int(os.environ["HTTPS_PROXY"].rsplit(":", 1)[1])
def tunnel(host):
    s = socket.create_connection(("127.0.0.1", port), 5)
    s.sendall(("CONNECT %s:443 HTTP/1.1\r\nHost: x\r\n\r\n" % host).encode())
    s.recv(500)
    return s
def alive(s):
    try:
        s.sendall(b"x")
        return s.recv(10) == b"x"
    except OSError:
        return False
wide, listed = tunnel("any.example"), tunnel("listed.example")
print("start", alive(wide), alive(listed))
while alive(wide): time.sleep(0.02)
print("end", alive(wide), alive(listed))
time.sleep(60)
END`, CommandOptions{Daemon: true})
	output := func() string {
		text, err := TaskOutput(lab.rt, lab.rt.Session("lab"), id, OutputPage{})
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	eventually(t, "the tunnels are open", func() bool { return strings.Contains(output(), "start True True") })
	time.Sleep(100 * time.Millisecond)
	if strings.Contains(output(), "end") {
		t.Fatal("the tunnel ended before wide did")
	}
	lab.rt.mu.Lock()
	*now = now.Add(WideTime)
	lab.rt.mu.Unlock()
	// Nobody asks for the level here. The look at the processes notices the time.
	eventually(t, "the tunnel is cut", func() bool { return strings.Contains(output(), "end False True") })
	if len(lab.rt.RunningTasks()) != 1 {
		t.Error("the end of wide stopped a command that build allows")
	}
}

func TestWideNeedsTheListOfHosts(t *testing.T) {
	lab := newCommandLab(t)
	for _, network := range []string{config.NetworkOff, config.NetworkOpen} {
		lab.rt.SetPolicy(config.Policy{Network: network})
		if err := lab.rt.SetLevel(Wide, 0); err == nil || lab.rt.Effective() != Build {
			t.Errorf("network=%s: %v", network, err)
		}
	}
	lab.rt.SetPolicy(config.Policy{})
	_, box, err := lab.rt.sandboxCommand(shellCommand("true"), lab.ws, "m", rights{level: Wide})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(seatbeltProfile(*box), "com.apple.trustd.agent") {
		t.Error("programs in wide cannot check certificates")
	}
	if strings.Contains(seatbeltProfile(*box), `(remote tcp "*:*")`) {
		t.Error("a command in wide reaches the network without the proxy")
	}
}

// WideLab is wideLab for tests with the tools, which are in a package above this
// one. pass moves the clock of the levels.
func WideLab(t *testing.T) (rt *Runtime, pass func(time.Duration)) {
	lab, now := wideLab(t)
	return lab.rt, func(d time.Duration) {
		lab.rt.mu.Lock()
		defer lab.rt.mu.Unlock()
		*now = now.Add(d)
	}
}

// TryHosts prints the answer of the proxy for each of the hosts of WideLab.
const TryHosts = tryHosts
