package checkpoint

import (
	"io/fs"
	"syscall"
)

// identity returns the inode and the change time. The change time matters: a
// program can set the modification time back, but not this one.
func identity(info fs.FileInfo) (inode uint64, changed int64) {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return st.Ino, st.Ctimespec.Nano()
	}
	return 0, 0
}
