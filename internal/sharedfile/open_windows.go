// Package sharedfile opens a file that stays open for long, such as a log or a lock.
package sharedfile

import (
	"os"
	"syscall"
)

// readAttributes is FILE_READ_ATTRIBUTES, which package syscall does not have. Stat needs it.
const readAttributes = 0x80

// Open is os.OpenFile. It also lets others delete or rename the file while it is open, as
// every other system does. It knows the flags that a log and a lock need.
func Open(name string, flag int, _ os.FileMode) (*os.File, error) {
	path, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: name, Err: err}
	}
	access := uint32(syscall.GENERIC_READ)
	switch {
	case flag&os.O_APPEND != 0:
		access = syscall.FILE_APPEND_DATA | readAttributes | syscall.SYNCHRONIZE
	case flag&os.O_RDWR != 0:
		access |= syscall.GENERIC_WRITE
	case flag&os.O_WRONLY != 0:
		access = syscall.GENERIC_WRITE
	}
	mode := uint32(syscall.OPEN_EXISTING)
	if flag&os.O_CREATE != 0 {
		mode = syscall.OPEN_ALWAYS
	}
	handle, err := syscall.CreateFile(path, access, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil, mode, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: name, Err: err}
	}
	return os.NewFile(uintptr(handle), name), nil
}
