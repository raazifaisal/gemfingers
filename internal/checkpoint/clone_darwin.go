package checkpoint

import (
	"io/fs"
	"os"
	"syscall"

	"golang.org/x/sys/unix"

	"gemfingers/internal/rootfs"
)

const cloneNoFollow = 1

// clone makes a copy-on-write copy of a folder. APFS shares the data blocks, so
// it writes almost nothing. It fails when the two places are on different disks.
func clone(fromDir int, from string, toDir int, to string) error {
	return unix.Clonefileat(fromDir, from, toDir, to, cloneNoFollow)
}

// thaw removes the "immutable" and "append only" flags, which a clone keeps. It
// works on the open file, because a command can put a link in its place.
func thaw(root *os.Root, name string, info fs.FileInfo) {
	const flags = unix.UF_IMMUTABLE | unix.UF_APPEND
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Flags&flags == 0 || info.Mode()&fs.ModeSymlink != 0 {
		return
	}
	if f, err := rootfs.Open(root, name); err == nil {
		_ = unix.Fchflags(int(f.Fd()), int(st.Flags&^flags))
		_ = f.Close()
	}
}
