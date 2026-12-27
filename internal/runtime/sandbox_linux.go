//go:build linux

package runtime

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"
)

var (
	bwrapProbeOnce sync.Once
	cachedBwrapBin string
)

func sandboxAvailable() bool {
	if os.Getenv("GEMFINGERS_NO_SANDBOX") == "1" {
		return false
	}
	return usableBwrapPath() != ""
}

func usableBwrapPath() string {
	bwrapProbeOnce.Do(func() {
		bin, err := exec.LookPath("bwrap")
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin,
			"--ro-bind", "/", "/",
			"--dev", "/dev",
			"--proc", "/proc",
			"--tmpfs", "/tmp",
			"--die-with-parent",
			"--", "/bin/sh", "-c", "true",
		)
		cmd.Stdout = io.Discard
		cmd.Stderr = io.Discard
		if cmd.Run() == nil {
			cachedBwrapBin = bin
		}
	})
	return cachedBwrapBin
}

// censusWorks is false: only the sandbox of macOS tells which programs it holds.
func censusWorks() bool { return false }

func sandboxName() string {
	return "bwrap"
}

// platformHasSandbox makes a missing sandbox an error and not a normal case.
const platformHasSandbox = true

// sandboxSharesLocalhost is false because a command gets its own localhost,
// unless the policy opens the whole network.
const sandboxSharesLocalhost = false

func portsOfOthers(func(int) bool) (ports, error) { return ports{}, nil }

func wrapSandboxCommand(cmd *exec.Cmd, box sandbox) (*exec.Cmd, error) {
	bin := usableBwrapPath()
	if bin == "" {
		return nil, errors.New("bubblewrap does not work on this computer")
	}
	return exec.Command(bin, buildBwrapArgs(box, bwrapMasks(box), cmd.Path, cmd.Args[1:])...), nil
}
