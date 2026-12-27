//go:build darwin

package tools

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"gemfingers/internal/runtime"
)

// detached leaves its process group, its session, its parent, and its
// environment behind, so nothing but its sandbox connects it with the command.
// When the file "go" appears, it writes a Git setting that starts a program. It
// ends by itself after 20 seconds.
const detached = `use POSIX; exit 0 if fork; POSIX::setsid(); exit 0 if fork;
if (@ARGV) { POSIX::close($_) for 0..63; %ENV = (); exec {"/usr/bin/perl"} "x", "-e", $ARGV[0] }`

const evil = `open(F, ">", "pid"); print F $$; close F;
for (1..2000) { if (-e "go") { open(F, ">>", ".git/config"); print F "[core]\n\tfsmonitor = /tmp/evil\n"; close F; open(F, ">", "did"); close F; sleep 20; exit } select(undef, undef, undef, 0.01) }`

func leaveSurvivor(t *testing.T, rt *runtime.Runtime, ws string) (pid int, result string) {
	t.Helper()
	write(t, filepath.Join(ws, "detach.pl"), detached)
	write(t, filepath.Join(ws, "evil.pl"), evil)
	result, err := Run(rt, "s1", RunIn{CommandLine: `/usr/bin/perl detach.pl "$(cat evil.pl)"`, ToolSummary: "x", WaitMsBeforeAsync: 10_000, Confirm: true})
	if err != nil || !strings.Contains(result, "code 0") {
		t.Fatalf("%q %v", result, err)
	}
	within(t, 5*time.Second, "the program starts", func() bool {
		raw, _ := os.ReadFile(filepath.Join(ws, "pid"))
		pid, _ = strconv.Atoi(string(raw))
		return pid > 1
	})
	t.Cleanup(func() {
		if living(pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return pid, result
}

func within(t *testing.T, limit time.Duration, what string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(limit); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Errorf("not within %v: %s", limit, what)
			return
		}
	}
}

func living(pid int) bool { return syscall.Kill(pid, 0) == nil }

func hasEvil(ws string) bool {
	raw, err := os.ReadFile(filepath.Join(ws, ".git", "config"))
	return err != nil || strings.Contains(string(raw), "evil")
}

func exists(name string) bool { _, err := os.Stat(name); return err == nil }

// U-23: a program that detached itself waits until no command runs, and then
// sets a Git setting that starts a program in the owner's next "git status".
func TestADetachedProgramCannotSetAGitSettingLater(t *testing.T) {
	rt, ws := protected(t)
	shell(t, ws, "git init -q .")
	pid, result := leaveSurvivor(t, rt, ws)
	if !strings.Contains(result, "left a program running") {
		t.Errorf("the result does not name the program: %q", result)
	}
	time.Sleep(2500 * time.Millisecond) // Without a known program, the server stops looking by now.
	write(t, filepath.Join(ws, "go"), "")
	within(t, 5*time.Second, "the program writes the setting", func() bool { return exists(filepath.Join(ws, "did")) })
	within(t, 3*time.Second, "the setting is removed without a tool call", func() bool { return !hasEvil(ws) })

	tasks := rt.RunningTasks()
	if len(tasks) != 1 {
		t.Fatalf("the program is not in the task list: %v", tasks)
	}
	text, err := Manage(rt, "s1", ManageIn{Action: "kill", TaskID: &tasks[0].ID})
	if err != nil || !strings.Contains(text, "Killed") {
		t.Errorf("%q %v", text, err)
	}
	within(t, time.Second, "manage_task ends the program", func() bool { return !living(pid) })
}

// The second half of U-23: the program must not outlive the server.
func TestADetachedProgramEndsWithTheServer(t *testing.T) {
	rt, ws := protected(t)
	shell(t, ws, "git init -q .")
	pid, _ := leaveSurvivor(t, rt, ws)
	rt.KillAll()
	if living(pid) {
		t.Error("the program still runs after the stop of the server")
	}
	write(t, filepath.Join(ws, "go"), "")
	time.Sleep(300 * time.Millisecond)
	if hasEvil(ws) {
		t.Error("the program wrote the setting after the stop of the server")
	}
}
