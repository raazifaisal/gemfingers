package pathid

import (
	"encoding/binary"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

const (
	attrBitMapCount = 5
	attrCmnFullPath = 0x08000000
	dataVolume      = "/System/Volumes/Data"
)

type attrList struct {
	bitmapCount, reserved          uint16
	common, volume, dir, file, ext uint32
}

// trueSpelling asks the kernel for the real name of an existing directory. The
// answer has the letter case on disk and no /System/Volumes/Data prefix.
func trueSpelling(dir string) string {
	name, err := syscall.BytePtrFromString(dir)
	if err != nil {
		return filepath.Clean(dir)
	}
	want := attrList{bitmapCount: attrBitMapCount, common: attrCmnFullPath}
	buf := make([]byte, 12+4*1024)
	_, _, errno := syscall.Syscall6(syscall.SYS_GETATTRLIST, uintptr(unsafe.Pointer(name)),
		uintptr(unsafe.Pointer(&want)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0, 0)
	if errno != 0 {
		return filepath.Clean(dir)
	}
	offset := int(int32(binary.LittleEndian.Uint32(buf[4:8])))
	length := int(binary.LittleEndian.Uint32(buf[8:12]))
	start := 4 + offset
	if length < 2 || start < 12 || start+length > len(buf) {
		return filepath.Clean(dir)
	}
	return filepath.Clean(string(buf[start : start+length-1]))
}

func stripDataVolume(path string) string {
	if len(path) > len(dataVolume) && strings.EqualFold(path[:len(dataVolume)], dataVolume) && path[len(dataVolume)] == '/' {
		return path[len(dataVolume):]
	}
	return path
}
