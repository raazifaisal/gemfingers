// Package netproxy is the only way out to the internet for sandboxed commands
// when the network policy is a list of hosts.
//
// The operating system sandbox lets a command reach this proxy and nothing
// else. The proxy decides by host name, resolves the name itself, refuses
// addresses that lead back to this computer or its private network, and dials
// the exact address it checked.
package netproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const dialTimeout = 15 * time.Second

// Proxy is an HTTP proxy on a random loopback port.
type Proxy struct {
	server  *http.Server
	port    int
	forward *httputil.ReverseProxy
	allow   func(host string) bool
	refused func(host string)
	lookup  Lookup
	dialer  Dial
	near    func() []netip.Prefix // The networks of this computer.

	mu   sync.Mutex
	open map[*link]bool
}

type (
	// Lookup finds the addresses of a host.
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	// Dial opens a connection to an address.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
)

// Start runs a proxy. allow is asked for every request, so a changed policy
// works at once. refused is told about each host that allow turned down.
func Start(allow func(host string) bool, refused func(host string)) (*Proxy, error) {
	lookup := func(ctx context.Context, host string) ([]netip.Addr, error) {
		return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	}
	return StartWith(allow, refused, lookup, (&net.Dialer{Timeout: dialTimeout}).DialContext)
}

// StartWith is Start with another way to the network. Tests use it.
func StartWith(allow func(host string) bool, refused func(host string), lookup Lookup, dial Dial) (*Proxy, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &Proxy{
		port:    listener.Addr().(*net.TCPAddr).Port,
		allow:   allow,
		refused: refused,
		lookup:  lookup,
		dialer:  dial,
		near:    ownNetworks,
		open:    map[*link]bool{},
	}
	quiet := log.New(io.Discard, "", 0)
	p.forward = &httputil.ReverseProxy{
		// The Host header follows the checked URL, so a command cannot ask an
		// allowed server for a different site.
		Rewrite: func(r *httputil.ProxyRequest) { r.Out.Host = r.Out.URL.Host },
		// Without kept connections every request is dialed, and so checked.
		Transport: &http.Transport{
			DialContext:       func(ctx context.Context, _, address string) (net.Conn, error) { return p.dial(ctx, address) },
			DisableKeepAlives: true,
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) { reject(w, err) },
		ErrorLog:     quiet,
	}
	p.server = &http.Server{Handler: p, ReadHeaderTimeout: 10 * time.Second, ErrorLog: quiet}
	go func() { _ = p.server.Serve(listener) }()
	return p, nil
}

// Port is the loopback port the proxy listens on.
func (p *Proxy) Port() int { return p.port }

// Close stops the proxy.
func (p *Proxy) Close() { _ = p.server.Close() }

// link is a connection to a host. Cut can end it.
type link struct {
	net.Conn
	host  string
	proxy *Proxy
}

func (l *link) Close() error {
	l.proxy.mu.Lock()
	delete(l.proxy.open, l)
	l.proxy.mu.Unlock()
	return l.Conn.Close()
}

// CloseWrite keeps closeWrite working for a link.
func (l *link) CloseWrite() error {
	closeWrite(l.Conn)
	return nil
}

func (p *Proxy) openCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.open)
}

// Cut ends the connections to every host that is not allowed any more, in the
// middle of a download too. Call it when the policy became smaller.
func (p *Proxy) Cut() {
	p.mu.Lock()
	links := slices.Collect(maps.Keys(p.open))
	p.mu.Unlock()
	for _, l := range links {
		if !p.allow(l.host) {
			_ = l.Close()
		}
	}
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.tunnel(w, r)
		return
	}
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "This is the GemFingers proxy for sandboxed commands. It has no pages.", http.StatusBadRequest)
		return
	}
	p.forward.ServeHTTP(w, r)
}

func (p *Proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	server, err := p.dial(r.Context(), r.Host)
	if err != nil {
		reject(w, err)
		return
	}
	defer server.Close()
	client, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer client.Close()
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(server, buffered)
		closeWrite(server)
		close(done)
	}()
	if _, err := io.Copy(client, server); err != nil {
		_ = client.Close() // Cut, or broken. A client that only waits would hold this tunnel open.
	}
	closeWrite(client)
	<-done
}

func closeWrite(conn net.Conn) {
	if half, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = half.CloseWrite()
	}
}

// refusal is a decision of this proxy, not a network failure.
type refusal string

func (r refusal) Error() string { return string(r) }

// reject answers with the reason in the status line too, because most clients
// show only that line when a tunnel is refused.
func reject(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	var why refusal
	if errors.As(err, &why) {
		status = http.StatusForbidden
	}
	text := strings.Join(strings.Fields(err.Error()), " ")
	client, _, hijackErr := http.NewResponseController(w).Hijack()
	if hijackErr != nil {
		http.Error(w, text, status)
		return
	}
	defer client.Close()
	_, _ = fmt.Fprintf(client, "HTTP/1.1 %d %s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s\n",
		status, text, len(text)+1, text)
}

var hostPattern = regexp.MustCompile(`^[a-z0-9_-]+(\.[a-z0-9_-]+)*$`)

// dial connects to host:port if the policy allows it.
func (p *Proxy) dial(ctx context.Context, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, refusal("Refused by GemFingers: the address needs a host name and a port.")
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if _, err := netip.ParseAddr(host); err == nil {
		return nil, refusal("Refused by GemFingers: use a host name, not an IP address.")
	}
	if !hostPattern.MatchString(host) {
		return nil, refusal("Refused by GemFingers: the host name is not valid.")
	}
	if port != "443" && port != "80" {
		return nil, refusal("Refused by GemFingers: commands can use only ports 443 and 80.")
	}
	if err := p.permit(host); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	addresses, err := p.lookup(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("GemFingers cannot find the address of %s", host)
	}
	near := p.near()
	lastErr := error(refusal(fmt.Sprintf("Refused by GemFingers: %s leads to a private address.", host)))
	for _, addr := range addresses {
		addr = addr.Unmap()
		if !public(addr) || slices.ContainsFunc(near, func(home netip.Prefix) bool { return home.Contains(addr) }) {
			continue
		}
		conn, err := p.dialer(ctx, "tcp", net.JoinHostPort(addr.String(), port))
		if err == nil {
			l := &link{Conn: conn, host: host, proxy: p}
			p.mu.Lock()
			p.open[l] = true
			p.mu.Unlock()
			if err := p.permit(host); err != nil { // Cut can have come before the link was in the list.
				_ = l.Close()
				return nil, err
			}
			return l, nil
		}
		lastErr = fmt.Errorf("GemFingers cannot connect to %s", host)
	}
	return nil, lastErr
}

func (p *Proxy) permit(host string) error {
	if p.allow(host) {
		return nil
	}
	p.refused(host)
	return refusal(fmt.Sprintf("Refused by GemFingers: %s is not an allowed host. The owner can allow it in the web console or with: gemfingers allow %s", host, host))
}

// Match reports whether host is in the list. "*.example.com" stands for every
// name below example.com, but not for example.com itself.
func Match(allowed []string, host string) bool {
	for _, entry := range allowed {
		if entry == host {
			return true
		}
		if suffix, ok := strings.CutPrefix(entry, "*"); ok && strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

var (
	global6 = netip.MustParsePrefix("2000::/3")
	nat64   = netip.MustParsePrefix("64:ff9b::/96")
	// special ranges look public but lead to a private network, to the cloud
	// provider of this machine, or through an old tunnel to any IPv4 address.
	special = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("168.63.129.16/32"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("2001::/32"),
		netip.MustParsePrefix("2002::/16"),
	}
)

func public(addr netip.Addr) bool {
	addr = addr.Unmap()
	if nat64.Contains(addr) {
		raw := addr.As16()
		return public(netip.AddrFrom4([4]byte(raw[12:])))
	}
	if addr.Is6() && !global6.Contains(addr) {
		return false
	}
	for _, prefix := range special {
		if prefix.Contains(addr) {
			return false
		}
	}
	return addr.IsGlobalUnicast() && !addr.IsPrivate()
}

// ownNetworks are the addresses of this computer with the networks that they are
// in. With IPv6 they are often public: a program on this computer that listens on
// all addresses answers there, and so do the other devices at home.
func ownNetworks() []netip.Prefix {
	var near []netip.Prefix
	list, _ := net.InterfaceAddrs()
	for _, item := range list {
		if prefix, err := netip.ParsePrefix(item.String()); err == nil {
			near = append(near, prefix)
		}
	}
	return near
}
