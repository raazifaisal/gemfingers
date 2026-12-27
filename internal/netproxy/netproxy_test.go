package netproxy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
)

type fixture struct {
	*Proxy
	mu      sync.Mutex
	allowed []string
	refused []string
	dialed  []string
	names   map[string][]string
}

// newFixture runs a proxy with fake names. Every permitted dial ends at target.
func newFixture(t *testing.T, target string, allowed ...string) *fixture {
	t.Helper()
	f := &fixture{allowed: allowed, names: map[string][]string{}}
	p, err := Start(func(host string) bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return Match(f.allowed, host)
	}, func(host string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.refused = append(f.refused, host)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	p.lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
		var out []netip.Addr
		for _, raw := range f.names[host] {
			out = append(out, netip.MustParseAddr(raw))
		}
		if out == nil {
			return nil, fmt.Errorf("no such host")
		}
		return out, nil
	}
	p.dialer = func(ctx context.Context, network, address string) (net.Conn, error) {
		f.mu.Lock()
		f.dialed = append(f.dialed, address)
		f.mu.Unlock()
		return (&net.Dialer{}).DialContext(ctx, network, target)
	}
	f.Proxy = p
	return f
}

// connect sends a CONNECT request and returns the status line and the body.
func (f *fixture) connect(t *testing.T, address string) (string, string) {
	t.Helper()
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", f.Port()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", address, address)
	reader := bufio.NewReader(conn)
	line, _ := reader.ReadString('\n')
	if strings.Contains(line, " 200 ") {
		return line, ""
	}
	rest, _ := io.ReadAll(reader)
	return line, string(rest)
}

func TestProxyRefusesEverythingThatIsNotAnAllowedPublicHost(t *testing.T) {
	f := newFixture(t, "127.0.0.1:1", "good.example", "rebind.example", "mixed.example", "*.wild.example")
	f.names["rebind.example"] = []string{"127.0.0.1"}
	for _, address := range []string{
		"127.0.0.1:443", "[::1]:443", "[::ffff:127.0.0.1]:443", "169.254.169.254:80", "8.8.8.8:443",
		"2130706433:443", "0x7f.1:443", "localhost:443", "good.example:22", "good.example:9222", "good.example",
		"evil.example:443", "wild.example:443", "notwild.example:443", "good.example.evil.example:443",
		"good.example%00.evil:443", "rebind.example:443",
	} {
		line, body := f.connect(t, address)
		if !strings.HasPrefix(line, "HTTP/1.1 403 ") && !strings.HasPrefix(line, "HTTP/1.1 400 ") {
			t.Errorf("CONNECT %s = %q %q, want a refusal", address, line, body)
		}
	}
	if len(f.dialed) != 0 {
		t.Fatalf("a refused request was dialed: %v", f.dialed)
	}
	if !slices.Contains(f.refused, "evil.example") || slices.Contains(f.refused, "rebind.example") || slices.Contains(f.refused, "127.0.0.1") {
		t.Fatalf("only hosts that the owner can allow belong in the list, got %v", f.refused)
	}
}

func TestProxyRefusalTellsTheModelWhatToDo(t *testing.T) {
	f := newFixture(t, "127.0.0.1:1")
	line, body := f.connect(t, "evil.example:443")
	for _, text := range []string{line, body} {
		if !strings.Contains(text, "web console") || !strings.Contains(text, "gemfingers allow evil.example") {
			t.Fatalf("the refusal must say what to do next, got %q", text)
		}
	}
}

func TestProxyDialsTheAddressItChecked(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "host=%s auth=%q", r.Host, r.Header.Get("Proxy-Authorization"))
	}))
	defer upstream.Close()
	f := newFixture(t, upstream.Listener.Addr().String(), "good.example")
	f.names["good.example"] = []string{"10.0.0.5", "fd00::1", "93.184.216.34"}

	if line, _ := f.connect(t, "Good.Example.:443"); !strings.Contains(line, " 200 ") {
		t.Fatalf("an allowed host was refused: %q", line)
	}
	if !slices.Equal(f.dialed, []string{"93.184.216.34:443"}) {
		t.Fatalf("dialed %v, want only the public address that was checked", f.dialed)
	}

	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", f.Port()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprint(conn, "GET http://good.example/x HTTP/1.1\r\nHost: other-site.example\r\nProxy-Authorization: secret\r\nConnection: close\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != `host=good.example auth=""` {
		t.Fatalf("plain HTTP request arrived as %s", body)
	}
}

func TestProxyReadsThePolicyForEachRequest(t *testing.T) {
	upstream := httptest.NewServer(http.NotFoundHandler())
	defer upstream.Close()
	f := newFixture(t, upstream.Listener.Addr().String())
	f.names["late.example"] = []string{"93.184.216.34"}
	if line, _ := f.connect(t, "late.example:443"); !strings.Contains(line, " 403 ") {
		t.Fatalf("want a refusal first, got %q", line)
	}
	f.mu.Lock()
	f.allowed = []string{"late.example"}
	f.mu.Unlock()
	if line, _ := f.connect(t, "late.example:443"); !strings.Contains(line, " 200 ") {
		t.Fatalf("a newly allowed host must work at once, got %q", line)
	}
}

func TestPublicAddresses(t *testing.T) {
	for _, raw := range []string{
		"127.0.0.1", "127.9.9.9", "0.0.0.0", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254",
		"100.100.100.200", "100.64.0.1", "168.63.129.16", "192.0.0.192", "224.0.0.1", "255.255.255.255",
		"::", "::1", "fe80::1", "fd00:ec2::254", "ff02::1", "::ffff:127.0.0.1", "::ffff:10.0.0.1", "::127.0.0.1",
		"64:ff9b::7f00:1", "64:ff9b::a9fe:a9fe", "64:ff9b:1::1", "2002:7f00:1::", "2001:0:1::1",
	} {
		if public(netip.MustParseAddr(raw)) {
			t.Errorf("%s must not be reachable", raw)
		}
	}
	for _, raw := range []string{"93.184.216.34", "1.1.1.1", "2606:4700::1111", "::ffff:1.1.1.1", "64:ff9b::101:101"} {
		if !public(netip.MustParseAddr(raw)) {
			t.Errorf("%s must be reachable", raw)
		}
	}
}
