//go:build darwin

package census

import (
	"fmt"
	"os"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	filterGlobalName = 2           // SANDBOX_FILTER_GLOBAL_NAME
	noReport         = 0x40000000  // SANDBOX_CHECK_NO_REPORT: no line in the system log
	defaultHandle    = ^uintptr(1) // RTLD_DEFAULT
)

// The way of golang.org/x/sys/unix to call the system library without cgo. Only
// dlsym is linked: sandbox_check is a private function, and a macOS without it
// must not stop this program from starting.

//go:cgo_import_dynamic libc_dlsym dlsym "/usr/lib/libSystem.B.dylib"

var libc_dlsym_trampoline_addr uintptr

// The call with six arguments also puts them on the stack, where a function with
// a variable number of arguments looks for them on arm64.
//
//go:linkname syscall_syscall6 syscall.syscall6
func syscall_syscall6(fn, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2 uintptr, err syscall.Errno)

var (
	sandboxCheck = find("sandbox_check")
	operation, _ = unix.BytePtrFromString("mach-lookup")
)

func find(symbol string) uintptr {
	name, _ := unix.BytePtrFromString(symbol)
	fn, _, _ := syscall_syscall6(libc_dlsym_trampoline_addr, defaultHandle, uintptr(unsafe.Pointer(name)), 0, 0, 0, 0)
	return fn
}

// Available reports whether macOS has the function. Whether it still answers
// correctly shows only a test with a real profile.
func Available() bool { return sandboxCheck != 0 }

// Name is a service name that a profile allows, and one that no profile allows.
// A program without a sandbox may use both, and for a program that has ended
// macOS refuses both, so only the pair tells. Nobody carries the zero value.
type Name struct{ allowed, refused *byte }

// For prepares a service name.
func For(service string) Name {
	allowed, _ := unix.BytePtrFromString(service)
	refused, _ := unix.BytePtrFromString(service + ".no")
	return Name{allowed, refused}
}

// CarriedBy reports whether pid runs with a profile that allows the name. False
// is only true for this moment: sandbox-exec has no profile until it has read
// it, so a caller must not keep this answer.
func (n Name) CarriedBy(pid int) bool {
	return Available() && n.allowed != nil && pid > 1 && check(pid, n.allowed) == 0 && check(pid, n.refused) == 1
}

func check(pid int, service *byte) int32 {
	r, _, _ := syscall_syscall6(sandboxCheck, uintptr(pid), uintptr(unsafe.Pointer(operation)),
		filterGlobalName|noReport, uintptr(unsafe.Pointer(service)), 0, 0)
	return int32(r)
}

// Carriers lists the programs that carry the name. It looks only at programs of
// this user, because the sandbox starts no others.
func (n Name) Carriers() ([]int, error) {
	if !Available() || n.allowed == nil {
		return nil, ErrUnavailable
	}
	rows, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
	if err != nil {
		return nil, err
	}
	var found []int
	for i := range rows {
		if pid := int(rows[i].Proc.P_pid); n.CarriedBy(pid) {
			found = append(found, pid)
		}
	}
	return found, nil
}

// End stops all programs that carry the name. It returns an error when it is not
// sure after limit that none is left.
func (n Name) End(limit time.Duration) error {
	for calm, began := 0, time.Now(); calm < calmScans; {
		found, err := n.Carriers()
		if err != nil {
			return err
		}
		if len(found) == 0 {
			calm++
			continue
		}
		if calm = 0; time.Since(began) > limit {
			return fmt.Errorf("these programs could not be stopped: %v", found)
		}
		for _, pid := range found {
			n.chase(pid)
		}
	}
	return nil
}

// chase stops pid and then the ones that it started in the meantime. A program
// that forks and exits all the time is gone before a new list of all programs is
// read, but its child has one of the next numbers.
func (n Name) chase(pid int) {
	for last := time.Now(); time.Since(last) < chaseTime; {
		n.stop(pid)
		for i := 1; i <= ahead; i++ {
			if next := after(pid, i); n.stop(next) {
				pid, last = next, time.Now()
				break
			}
		}
	}
}

// stop asks again directly before the signal, because the system gives the
// number of an ended program to others.
func (n Name) stop(pid int) bool {
	return pid != os.Getpid() && n.CarriedBy(pid) && syscall.Kill(pid, syscall.SIGKILL) == nil
}
