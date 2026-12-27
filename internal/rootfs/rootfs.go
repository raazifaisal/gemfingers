// Package rootfs reads folders that untrusted commands can change at any time.
// os.Root keeps every path inside the folder. This package adds that no read
// waits: opening a named pipe would otherwise stop the server for good.
package rootfs

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// FS is a root for fs.WalkDir, fs.ReadDir, and fs.Glob.
type FS struct{ Root *os.Root }

// Open returns at once, also for a named pipe.
func (f FS) Open(name string) (fs.File, error) { return Open(f.Root, name) }

// Open is FS.Open with the full file type. The name uses slashes.
func Open(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(filepath.FromSlash(name), os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

// ReadFile reads a regular file of at most limit bytes. Anything else gives
// fs.ErrInvalid.
func ReadFile(root *os.Root, name string, limit int64) ([]byte, error) {
	f, err := Open(root, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, fs.ErrInvalid
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(raw)) > limit {
		err = fs.ErrInvalid
	}
	return raw, err
}
