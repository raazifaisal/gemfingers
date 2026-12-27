//go:build unix

package files

import (
	"io/fs"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// openFlags keep an open call from waiting on a named pipe.
const openFlags = syscall.O_NONBLOCK

func linkCount(info fs.FileInfo) uint64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink)
	}
	return 1
}

// keepGroup gives file the group of the old file, where the user may do that.
func keepGroup(file *os.File, old fs.FileInfo) {
	if st, ok := old.Sys().(*syscall.Stat_t); ok {
		_ = file.Chown(-1, int(st.Gid))
	}
}

// copyTags copies the extended attributes. On Linux they include the access
// list. It returns a note when some could not be copied.
func copyTags(from, to *os.File) string {
	const lost = " Some tags or access rules of the old file could not be kept."
	src, dst := int(from.Fd()), int(to.Fd())
	names := make([]byte, 64*1024)
	n, err := unix.Flistxattr(src, names)
	if err != nil {
		if err == unix.ENOTSUP {
			return ""
		}
		return lost
	}
	note := aclNote(from)
	for _, name := range splitNames(names[:n]) {
		value := make([]byte, 64*1024)
		size, err := unix.Fgetxattr(src, name, value)
		if err != nil || unix.Fsetxattr(dst, name, value[:size], 0) != nil {
			note = lost
		}
	}
	return note
}

func splitNames(raw []byte) []string {
	var names []string
	for start, i := 0, 0; i < len(raw); i++ {
		if raw[i] == 0 {
			names = append(names, string(raw[start:i]))
			start = i + 1
		}
	}
	return names
}
