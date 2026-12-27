//go:build !darwin && !linux

package runtime

import "os/exec"

const (
	platformHasSandbox     = false
	sandboxSharesLocalhost = false
)

func sandboxAvailable() bool { return false }

// censusWorks is false: only the sandbox of macOS tells which programs it holds.
func censusWorks() bool { return false }

func sandboxName() string { return "none" }

func wrapSandboxCommand(cmd *exec.Cmd, _ sandbox) (*exec.Cmd, error) { return cmd, nil }

func portsOfOthers(func(int) bool) (ports, error) { return ports{}, nil }
