//go:build linux

package runtime

import (
	"bytes"
	"os"
	"strconv"
	"strings"
	"syscall"
)

const hasProcList = true

func listProcs() ([]proc, error) {
	dir, err := os.Open("/proc")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	uid := os.Getuid()
	var out []proc
	for _, name := range names {
		pid, err := strconv.Atoi(name)
		if err != nil {
			continue
		}
		info, err := os.Stat("/proc/" + name)
		if err != nil {
			continue // it ended after we read the names
		}
		if owner, ok := info.Sys().(*syscall.Stat_t); !ok || int(owner.Uid) != uid {
			continue
		}
		raw, err := os.ReadFile("/proc/" + name + "/stat")
		if err != nil {
			continue
		}
		// The name is in parentheses and can contain anything. Fields after it
		// start with the state (3), parent (4), group (5); the start time is 22.
		fields := strings.Fields(string(raw[bytes.LastIndexByte(raw, ')')+1:]))
		if len(fields) < 20 {
			continue
		}
		p := proc{pid: pid, zombie: fields[0] == "Z" || fields[0] == "X"}
		p.ppid, _ = strconv.Atoi(fields[1])
		p.pgid, _ = strconv.Atoi(fields[2])
		p.start, _ = strconv.ParseInt(fields[19], 10, 64)
		out = append(out, p)
	}
	return out, nil
}

// identify reads the marker of a process. Linux has no number for the first parent.
func identify(pid int) identity {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	if err != nil {
		return identity{}
	}
	_, rest, ok := strings.Cut("\x00"+string(raw), "\x00"+markerEnv+"=")
	if !ok {
		return identity{}
	}
	value, _, _ := strings.Cut(rest, "\x00")
	return identity{mark: value}
}

// programPath is the file that a process runs.
func programPath(pid int) string {
	path, _ := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
	return path
}

// commandLine is the program and its arguments, for the task list.
func commandLine(pid int) string {
	raw, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	return strings.TrimSpace(strings.ReplaceAll(string(raw), "\x00", " "))
}

func killPid(pid int) { _ = syscall.Kill(pid, syscall.SIGKILL) }
