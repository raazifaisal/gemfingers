package files

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"

	"gemfingers/internal/toolerr"
)

const (
	cloneACL = 0x4     // CLONE_ACL in sys/clonefile.h
	deleteOK = 1 << 12 // _DELETE_OK in sys/unistd.h
)

// cloneFile makes name in dir a clone of file: same tags, access list, flags,
// and creation date, and no second copy of the data. Only APFS can do this.
func cloneFile(file *os.File, dir *os.Root, name string) error {
	return withDirFD(dir, func(fd int) error {
		return unix.Fclonefileat(int(file.Fd()), fd, name, cloneACL)
	})
}

// mayReplace reports whether a rename may replace the file. An access rule can
// forbid that but still allow writing. A locked file allows neither.
func mayReplace(dir *os.Root, name string) (bool, error) {
	err := withDirFD(dir, func(fd int) error { return unix.Faccessat(fd, name, deleteOK, 0) })
	if errors.Is(err, unix.EPERM) {
		return false, toolerr.Newf("%s is locked (Finder: Get Info, Locked; or chflags uchg), so it was not changed. Ask the owner to unlock it", name)
	}
	return err == nil, nil
}

func withDirFD(dir *os.Root, use func(fd int) error) error {
	handle, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer handle.Close()
	return use(int(handle.Fd()))
}

// aclNote warns that a disk without clones loses the access list, which macOS
// does not expose as an extended attribute.
func aclNote(*os.File) string {
	return " This disk cannot clone files, so an access list (ACL) on the old file was not kept."
}
