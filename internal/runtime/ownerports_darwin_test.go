//go:build darwin

package runtime

import (
	"slices"
	"strings"
	"testing"

	"gemfingers/internal/config"
)

func TestPortsOfTheApprovalPageStayClosed(t *testing.T) {
	both := []int{PhonePort, PhoneAddressPort}
	for _, open := range [][]int{nil, both} { // Also when the owner opened them with allow-ports.
		closed := closedPorts(nil, open)
		if !slices.Contains(closed, PhonePort) || !slices.Contains(closed, PhoneAddressPort) || !slices.IsSorted(closed) {
			t.Fatalf("closedPorts(nil, %v) = %v", open, closed)
		}
	}
	if closed := closedPorts([]int{PhonePort}, nil); len(slices.Compact(closed)) != len(closedPorts(nil, nil)) {
		t.Fatalf("a port is there twice: %v", closed)
	}

	// While nobody listens there, a command must not be able to take the port and
	// show a false page. Only bind is tried here; the connect rules are read below.
	const bindProbe = `
import errno, socket, sys
for port in map(int, sys.argv[1:]):
    for family, address in ((socket.AF_INET, "127.0.0.1"), (socket.AF_INET, ""), (socket.AF_INET6, "::1"), (socket.AF_INET6, "::")):
        with socket.socket(family, socket.SOCK_STREAM) as s:
            s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEPORT, 1)
            try: s.bind((address, port)); print("BOUND", port, address)
            except OSError as e: print("bind", port, address, errno.errorcode[e.errno])
`
	lab := newCommandLab(t)
	for network, target := range map[string]string{config.NetworkList: "localhost", config.NetworkOff: "localhost", config.NetworkOpen: "*"} {
		lab.rt.SetPolicy(config.Policy{Network: network, AllowPorts: both})
		if out := lab.python(bindProbe, "7710", "8444"); strings.Count(out, "EPERM") != 8 {
			t.Fatalf("network %s: a command took a port of the approval page:\n%s", network, out)
		}
		box := testBox(lab.ws, lab.home)
		box.policy = lab.rt.Policy()
		var err error
		if box.closed, err = lab.rt.portRules(box.policy, map[string]string{}); err != nil {
			t.Fatal(err)
		}
		_, deny, found := strings.Cut(seatbeltProfile(box), "(deny network-outbound")
		for _, port := range []string{"7710", "8444"} {
			if want := `(remote tcp "` + target + `:` + port + `")`; !found || !strings.Contains(deny, want) {
				t.Fatalf("network %s: no rule %s after the last allow:\n%s", network, want, deny)
			}
		}
	}
}

func TestHintsNeverAdviseToOpenTheApprovalPage(t *testing.T) {
	lab := newCommandLab(t)
	for _, port := range []string{"7710", "8444"} {
		// The text can come from a project that wants the owner to open the port.
		out := lab.run("echo 'connect to 127.0.0.1:" + port + " refused'; exit 1")
		if strings.Contains(out, "allow-ports") || !strings.Contains(out, hintMark+"Port "+port+" is closed for commands on purpose.") {
			t.Fatalf("port %s:\n%s", port, out)
		}
	}
}
