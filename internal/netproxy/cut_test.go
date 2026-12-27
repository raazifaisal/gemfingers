package netproxy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// echo is a server that sends back what it gets, and a line for an HTTP request
// that never ends.
func echo(t *testing.T) string {
	t.Helper()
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
			go func() {
				defer conn.Close()
				in := bufio.NewReader(conn)
				for {
					line, err := in.ReadString('\n')
					if err != nil {
						return
					}
					if strings.HasPrefix(line, "GET ") {
						line = "HTTP/1.1 200 OK\r\nContent-Length: 1000000\r\n\r\n" + strings.Repeat("x", 100_000)
					}
					if _, err := io.WriteString(conn, line); err != nil {
						return
					}
				}
			}()
		}
	}()
	return ln.Addr().String()
}

func (f *fixture) allow(hosts ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.allowed = hosts
}

// open starts a tunnel and leaves it open.
func (f *fixture) open(t *testing.T, address string) (net.Conn, *bufio.Reader, string) {
	t.Helper()
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", f.Port()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", address, address)
	in := bufio.NewReader(conn)
	line, _ := in.ReadString('\n')
	_, _ = in.ReadString('\n')
	return conn, in, line
}

func says(conn net.Conn, in *bufio.Reader, text string) bool {
	if _, err := io.WriteString(conn, text+"\n"); err != nil {
		return false
	}
	got, err := in.ReadString('\n')
	return err == nil && got == text+"\n"
}

func TestCutEndsConnectionsToHostsThatAreNotAllowedAnyMore(t *testing.T) {
	f := newFixture(t, echo(t), "listed.example", "any.example")
	f.names["listed.example"], f.names["any.example"] = []string{"93.184.216.34"}, []string{"93.184.216.35"}
	listed, listedIn, _ := f.open(t, "listed.example:443")
	other, otherIn, _ := f.open(t, "any.example:443")
	if !says(listed, listedIn, "a") || !says(other, otherIn, "b") {
		t.Fatal("the tunnels do not work, so this test proves nothing")
	}
	// A download without a tunnel.
	plain, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", f.Port()))
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	_ = plain.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprint(plain, "GET http://any.example/big HTTP/1.1\r\nHost: any.example\r\n\r\n")
	plainIn := bufio.NewReader(plain)
	if line, _ := plainIn.ReadString('\n'); !strings.Contains(line, "200") || f.openCount() != 3 {
		t.Fatalf("got %q", line)
	}

	f.Cut() // Everything is allowed, so nothing ends.
	if !says(other, otherIn, "c") {
		t.Fatal("Cut ended an allowed tunnel")
	}
	f.allow("listed.example")
	f.Cut()
	if _, err := io.ReadAll(otherIn); err != nil {
		t.Errorf("the tunnel stays open: %v", err)
	}
	if _, err := io.ReadAll(plainIn); err != nil && !strings.Contains(err.Error(), "reset") {
		t.Errorf("the download goes on: %v", err)
	}
	if !says(listed, listedIn, "d") {
		t.Error("the tunnel to a host on the list was cut too")
	}
	_ = listed.Close()
	deadline := time.Now().Add(3 * time.Second)
	for f.openCount() > 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := f.openCount(); n != 0 {
		t.Errorf("%d ended connections are still in the list", n)
	}
}

// The name lookup and the connection take time. The end of the permission can
// come between them.
func TestAConnectionThatIsReadyAfterTheCutIsRefused(t *testing.T) {
	f := newFixture(t, echo(t), "any.example")
	f.names["any.example"] = []string{"93.184.216.35"}
	dial, dialing, goOn := f.dialer, make(chan struct{}), make(chan struct{})
	f.dialer = func(ctx context.Context, network, address string) (net.Conn, error) {
		close(dialing)
		<-goOn
		return dial(ctx, network, address)
	}
	status := make(chan string)
	go func() {
		line, _ := f.connect(t, "any.example:443")
		status <- line
	}()
	<-dialing
	f.allow()
	f.Cut()
	close(goOn)
	if line := <-status; !strings.Contains(line, " 403 ") {
		t.Errorf("the connection was opened: %q", line)
	}
}

// With IPv6, the other devices at home have public addresses.
func TestTheNetworkOfThisComputerStaysClosed(t *testing.T) {
	f := newFixture(t, echo(t), "*.example")
	f.near = func() []netip.Prefix {
		return []netip.Prefix{netip.MustParsePrefix("2401:4900:1:2::5/64"), netip.MustParsePrefix("203.0.113.7/24")}
	}
	for host, addr := range map[string]string{"printer.example": "2401:4900:1:2::9", "self.example": "2401:4900:1:2::5", "neighbor.example": "203.0.113.9"} {
		f.names[host] = []string{addr}
		if line, _ := f.connect(t, host+":443"); !strings.Contains(line, "private address") {
			t.Errorf("%s: %q", host, line)
		}
	}
	f.names["far.example"] = []string{"2401:4900:1:3::9"}
	if line, _ := f.connect(t, "far.example:443"); !strings.Contains(line, " 200 ") {
		t.Errorf("a public address was refused: %q", line)
	}
}
