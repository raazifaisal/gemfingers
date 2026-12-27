//go:build !unix

package watchlist

import "sync"

var lockMu sync.Mutex

// lock covers only this process: the standard library has no file locks here.
func lock(string) (unlock func(), err error) {
	lockMu.Lock()
	return lockMu.Unlock, nil
}
