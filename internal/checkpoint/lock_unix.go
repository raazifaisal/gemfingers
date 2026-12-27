//go:build unix

package checkpoint

import (
	"os"

	"golang.org/x/sys/unix"
)

// tryLock takes the store for this process. The system releases it when the
// process ends, so a crash leaves no stale lock.
func tryLock(f *os.File) bool { return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) == nil }

func unlock(f *os.File) { _ = unix.Flock(int(f.Fd()), unix.LOCK_UN) }
