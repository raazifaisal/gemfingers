// Package census finds the programs that carry a name in their sandbox profile.
//
// A command can start a program that leaves its process group, its parent, and
// its environment behind. It cannot leave its sandbox: macOS gives the profile to
// every child, and nothing takes it off again. So the server puts random names
// into each profile and asks macOS which programs may use them.
package census

import (
	"errors"
	"time"
)

// ErrUnavailable means that this system cannot answer. It never means "none".
var ErrUnavailable = errors.New("this system does not tell which programs run in a sandbox")

const (
	calmScans = 6  // One empty scan is no proof: a program that forks and exits all the time can slip through.
	ahead     = 16 // How many process numbers after a found one can hold its child.
	chaseTime = 2 * time.Millisecond
	maxPID    = 99999 // PID_MAX in XNU. After it, the numbers start again at 100.
	firstPID  = 100
)

// after returns the i-th process number after pid.
func after(pid, i int) int {
	if pid += i; pid > maxPID {
		return pid - maxPID - 1 + firstPID
	}
	return pid
}
