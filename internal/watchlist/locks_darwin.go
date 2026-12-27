package watchlist

import (
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

// openSearch opens a folder that only allows to enter it.
const openSearch = 0x40000000 | syscall.O_DIRECTORY

// clearLocks removes the flags and the access list that close a file or folder,
// also for its owner. It works on the open file and not on its path, which could
// lead to another file by now.
func clearLocks(root *os.Root, name string, folder bool) {
	flags := os.O_RDONLY | syscall.O_NONBLOCK
	if folder {
		flags = openSearch
	}
	f, err := root.OpenFile(name, flags, 0)
	if err != nil {
		return
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil {
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			_ = unix.Fchflags(int(f.Fd()), int(st.Flags&^(unix.UF_IMMUTABLE|unix.UF_APPEND)))
		}
	}
	cmd := exec.Command("/bin/chmod", "-N", "/dev/fd/3")
	cmd.ExtraFiles = []*os.File{f}
	_ = cmd.Run()
}
