//go:build !darwin

package watchlist

import "os"

// clearLocks is only for macOS. On Linux, only root can lock a file like this.
func clearLocks(*os.Root, string, bool) {}
