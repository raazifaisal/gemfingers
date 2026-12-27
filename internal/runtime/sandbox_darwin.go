//go:build darwin

package runtime

import (
	"context"
	"encoding/binary"
	"io"
	"os"
	"os/exec"
	"slices"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"gemfingers/internal/census"
)

const sandboxExecPath = "/usr/bin/sandbox-exec"

// platformHasSandbox makes a missing sandbox an error and not a normal case.
const platformHasSandbox = true

// sandboxSharesLocalhost is true because commands see the same localhost as all
// other programs, so ports need rules.
const sandboxSharesLocalhost = true

var (
	seatbeltProbeMu sync.Mutex
	seatbeltProbed  bool
	seatbeltUsable  bool
	censusUsable    bool
)

func resetSeatbeltProbe() {
	seatbeltProbeMu.Lock()
	seatbeltProbed = false
	seatbeltUsable = false
	censusUsable = false
	seatbeltProbeMu.Unlock()
}

func sandboxAvailable() bool {
	if os.Getenv("GEMFINGERS_NO_SANDBOX") == "1" {
		return false
	}
	usable, _ := probeSeatbelt()
	return usable
}

// censusWorks reports whether the server can find every program with its profile.
// The census uses a private function of macOS, so an update can break it, and
// then all programs look as if they were not ours.
func censusWorks() bool {
	_, census := probeSeatbelt()
	return census
}

// probeSeatbelt tests the sandbox and the census once with a program that does
// nothing. It is the only one in the sandbox that starts outside enter: no
// runtime exists yet.
func probeSeatbelt() (usable, census bool) {
	seatbeltProbeMu.Lock()
	defer seatbeltProbeMu.Unlock()
	if !seatbeltProbed {
		seatbeltProbed = true
		seatbeltUsable, censusUsable = trySeatbelt(taskService(secret(9)))
	}
	return seatbeltUsable, censusUsable
}

func trySeatbelt(service string) (usable, found bool) {
	info, err := os.Stat(sandboxExecPath)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return false, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// The real base rules, so that a macOS update that rejects them shows here. The
	// shell prints a line and then waits for the end of its input.
	cmd := exec.CommandContext(ctx, sandboxExecPath, "-p", seatbeltBase+censusRule(service), "/bin/sh", "-c", "echo; read -r x; exit 0")
	cmd.Stderr = io.Discard
	in, err := cmd.StdinPipe()
	if err != nil {
		return false, false
	}
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return false, false
	}
	if _, err := io.ReadFull(out, make([]byte, 1)); err == nil {
		pid, name := cmd.Process.Pid, census.For(service)
		found = name.CarriedBy(pid) && !name.CarriedBy(os.Getpid()) && !census.For(service+".other").CarriedBy(pid)
	}
	_ = in.Close()
	return cmd.Wait() == nil, found
}

func sandboxName() string {
	return "seatbelt"
}

func wrapSandboxCommand(cmd *exec.Cmd, box sandbox) (*exec.Cmd, error) {
	args := append([]string{"-p", seatbeltProfile(box), cmd.Path}, cmd.Args[1:]...)
	return exec.Command(sandboxExecPath, args...), nil
}

// portsOfOthers lists the ports that programs on this computer listen on, apart
// from those of processes that ours reports as our own. It asks the kernel
// directly, because netstat prints an empty list without an error when a
// program that Apple did not sign starts it.
func portsOfOthers(ours func(pid int) bool) (ports, error) {
	tcp, err := unix.SysctlRaw("net.inet.tcp.pcblist_n")
	if err != nil {
		return ports{}, err
	}
	udp, err := unix.SysctlRaw("net.inet.udp.pcblist_n")
	if err != nil {
		return ports{}, err
	}
	return ports{tcp: socketPorts(tcp, true, ours), udp: socketPorts(udp, false, ours)}, nil
}

// socketPorts reads a socket list of the XNU kernel. Each socket is a group of
// records that start with their length and kind: first struct xinpcb_n with the
// local port, then struct xsocket_n with the options and the process.
func socketPorts(list []byte, onlyListening bool, ours func(pid int) bool) []int {
	const (
		recordSocket    = 0x01
		recordInternet  = 0x10
		optAcceptConn   = 0x02
		offPort         = 18
		offOptions      = 20
		offProcess      = 68
		smallestSocket  = 72
		smallestRecord  = 24
		recordAlignment = 8
	)
	var found []int
	port := 0
	for len(list) >= smallestRecord {
		size := int(binary.NativeEndian.Uint32(list))
		if size < smallestRecord || size > len(list) {
			break
		}
		switch kind := binary.NativeEndian.Uint32(list[4:]); {
		case kind == recordInternet:
			port = int(binary.BigEndian.Uint16(list[offPort:]))
		case kind == recordSocket && size >= smallestSocket:
			listening := binary.NativeEndian.Uint32(list[offOptions:])&optAcceptConn != 0
			pid := int(binary.NativeEndian.Uint32(list[offProcess:]))
			if port != 0 && (listening || !onlyListening) && !ours(pid) {
				found = append(found, port)
			}
		}
		list = list[min(len(list), (size+recordAlignment-1)&^(recordAlignment-1)):]
	}
	slices.Sort(found)
	return slices.Compact(found)
}
