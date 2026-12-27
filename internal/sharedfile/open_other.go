//go:build !windows

// Package sharedfile opens a file that stays open for long, such as a log or a lock.
package sharedfile

import "os"

// Open is os.OpenFile. On Windows it also lets others delete or rename the file while it
// is open, as every other system does.
func Open(name string, flag int, perm os.FileMode) (*os.File, error) {
	return os.OpenFile(name, flag, perm)
}
