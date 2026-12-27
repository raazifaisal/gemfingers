//go:build darwin

package runtime

import (
	"bytes"
	"encoding/binary"
	"os"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	sysProcInfo       = 336 // proc_info, the call behind proc_pidinfo in libproc
	callPidInfo       = 2   // PROC_INFO_CALL_PIDINFO
	pidUniqIdentifier = 17  // PROC_PIDUNIQIDENTIFIERINFO
	statZombie        = 5   // SZOMB
	launchdID         = 1
)

const hasProcList = true

func listProcs() ([]proc, error) {
	rows, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
	if err != nil {
		return nil, err
	}
	out := make([]proc, 0, len(rows))
	for i := range rows {
		row := &rows[i]
		out = append(out, proc{
			pid:    int(row.Proc.P_pid),
			ppid:   int(row.Eproc.Ppid),
			pgid:   int(row.Eproc.Pgid),
			start:  row.Proc.P_starttime.Sec*1_000_000 + int64(row.Proc.P_starttime.Usec),
			zombie: row.Proc.P_stat == statZombie,
		})
	}
	return out, nil
}

// identify reads the unique numbers of a process and its marker. macOS keeps the
// number of the first parent after that parent is gone. An app that launchd
// started is never ours, even if a command asked for it ("open -a"): it is the
// owner's app, and stopping it with the server could lose work. macOS hides the
// environment of its own programs, so /bin/sleep has no marker.
func identify(pid int) identity {
	var info struct {
		uuid       [16]byte
		id, parent uint64
		_          [3]uint64
	}
	n, _, _ := syscall.Syscall6(sysProcInfo, callPidInfo, uintptr(pid), pidUniqIdentifier, 0,
		uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info))
	if n != unsafe.Sizeof(info) || info.parent == launchdID {
		return identity{}
	}
	out := identity{id: info.id, parent: info.parent}
	if raw, err := unix.SysctlRaw("kern.procargs2", pid); err == nil {
		out.mark = findMarker(raw)
	}
	return out
}

// programPath is the file that a process runs.
func programPath(pid int) string {
	path, _, _ := programArgs(pid)
	return path
}

// commandLine is the program and its arguments, for the task list.
func commandLine(pid int) string {
	_, argc, rest := programArgs(pid)
	fields := bytes.SplitN(bytes.TrimLeft(rest, "\x00"), []byte{0}, argc+1)
	return string(bytes.Join(fields[:min(argc, len(fields))], []byte(" ")))
}

// programArgs splits what macOS stores about the start of a process: the number
// of arguments, the path of the program, the arguments, and the environment.
func programArgs(pid int) (path string, argc int, rest []byte) {
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil || len(raw) < 4 {
		return "", 0, nil
	}
	program, rest, _ := bytes.Cut(raw[4:], []byte{0})
	return string(program), int(binary.NativeEndian.Uint32(raw)), rest
}

func findMarker(raw []byte) string {
	_, rest, ok := strings.Cut(string(raw), "\x00"+markerEnv+"=")
	if !ok {
		return ""
	}
	value, _, _ := strings.Cut(rest, "\x00")
	return value
}

func killPid(pid int) { _ = syscall.Kill(pid, syscall.SIGKILL) }
