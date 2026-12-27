//go:build !unix

package checkpoint

import "os"

// Without flock, only the calls inside one process wait for each other.
func tryLock(*os.File) bool { return true }

func unlock(*os.File) {}
