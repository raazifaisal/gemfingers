package runtime

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"gemfingers/internal/toolerr"
)

// Check is for a command that runs tests. It takes the same way as any other
// command: approval, checkpoint, sandbox, watch, and background task. Three things
// are different. The report of the test runner comes through file 3, so that text
// which the tests print cannot mix with it. There is a time limit. And programs
// that the tests leave running are stopped.
type Check struct {
	Label  string // For the task list and the checkpoint, such as "go test (api)".
	Report io.Writer
	Limit  time.Duration
	// Begin is called when the checkpoint is saved and just before the tests
	// start. An error stops the start. Abort says that they did not start.
	Begin func(taskID string) error
	Abort func()
	// Result makes the text for Gemini, after the hook that looks at the changes.
	Result func(End) string
}

// End is how a check ended.
type End struct {
	TaskID   string
	Code     int
	TimedOut bool
	Canceled bool
	Output   []byte // Everything that is kept, not only the two ends.
	Left     string // Programs that the tests left running. They were stopped.
}

// checkShell does not read a startup file. zsh reads .zshenv from the private
// home folder, and an earlier command can replace a program there.
func checkShell(command string) *exec.Cmd { return exec.Command("/bin/sh", "-c", command) }

// freshGo keeps "go test" from repeating an old result, also when a Makefile or a
// script calls it. go does not notice a changed file that only a program reads
// which the test starts.
func freshGo(env []string) string {
	flags := "GOFLAGS="
	for _, kv := range env {
		if strings.HasPrefix(kv, "GOFLAGS=") {
			flags = kv + " "
		}
	}
	return flags + "-count=1"
}

// start starts cmd and returns the end of file 3 that we read.
func (c *Check) start(cmd *exec.Cmd, taskID string) (*os.File, error) {
	if c == nil {
		return nil, startError(cmd.Start())
	}
	report, childEnd, err := os.Pipe()
	if err != nil {
		return nil, startError(err)
	}
	defer childEnd.Close()
	cmd.ExtraFiles = []*os.File{childEnd}
	if err = c.Begin(taskID); err == nil {
		if err = cmd.Start(); err != nil {
			c.Abort()
		}
	}
	if err != nil {
		_ = report.Close()
		return nil, startError(err)
	}
	return report, nil
}

func startError(err error) error {
	var known *toolerr.Error
	if err == nil || errors.As(err, &known) {
		return err
	}
	return toolerr.Newf("run_command failed: %s", err.Error())
}

// waitCheck is wait for a check. The programs that the tests left are stopped
// before the hook looks at the changes, so that nothing changes a file after it.
func (t *Task) waitCheck(output *os.File) {
	copied, reported := make(chan struct{}), make(chan struct{})
	go func() {
		_, _ = io.Copy(t, output)
		close(copied)
	}()
	go func() {
		_, _ = io.Copy(t.check.Report, t.report)
		close(reported)
	}()
	limit := time.AfterFunc(t.check.Limit, t.stopLate)
	code := exitCode(t.cmd.Wait())
	limit.Stop()

	names, note := "", ""
	left, _, err := t.rt.procs.leftBehind(t.family)
	if len(left) > 0 {
		names = t.rt.describe(left)
	}
	if alive, gone := t.rt.procs.kill(t.family); len(alive) > 0 || !gone {
		note = t.rt.adopt(t, alive)
	} else {
		t.rt.procs.remove(t.family)
	}
	if err != nil {
		note = joinNotes(note, "Could not check whether the tests left programs running: "+err.Error())
	}
	closeSoon(output, copied)
	closeSoon(t.report, reported)

	t.mu.Lock()
	t.silent = true
	end := End{TaskID: t.ID, Code: code, TimedOut: t.late, Canceled: t.Status == "CANCELED" && !t.late, Left: names}
	if t.late {
		t.Status, t.ExitCode = "DONE", code
	}
	t.mu.Unlock()
	end.Output = t.full.all()
	note = joinNotes(t.hints(outcome{ended: true, failed: code != 0 && !end.Canceled}), t.rt.AfterCommand(t.session, t.Command), note)
	own := t.check.Result(end)
	t.mu.Lock()
	t.own = own
	t.mu.Unlock()
	t.finish(code, note)
}

// closeSoon ends a copy. All programs have ended, so what they wrote is in the
// pipe. Only a program that could not be stopped keeps it open.
func closeSoon(pipe *os.File, copied <-chan struct{}) {
	select {
	case <-copied:
	case <-time.After(time.Second):
	}
	_ = pipe.Close()
	<-copied
}

// stopLate stops a check at its time limit, unless somebody has stopped it before.
func (t *Task) stopLate() {
	t.mu.Lock()
	if t.Status != "RUNNING" {
		t.mu.Unlock()
		return
	}
	t.Status, t.late = "CANCELED", true
	family := t.family
	t.mu.Unlock()
	t.rt.procs.kill(family)
	close(t.canceled)
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}
