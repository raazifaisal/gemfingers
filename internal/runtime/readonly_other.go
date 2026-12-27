//go:build !darwin

package runtime

import (
	"context"
	"io"
	"os/exec"
	"time"

	"gemfingers/internal/toolerr"
)

// ReadOnly has no answer here: only the rules for the sandbox of macOS are tested.
func (rt *Runtime) ReadOnly(context.Context, *exec.Cmd, int) (out []byte, cut, late bool, err error) {
	return nil, false, false, toolerr.New("this tool needs the sandbox of macOS. Use Git with run_command")
}

func (rt *Runtime) confined(context.Context, *exec.Cmd, io.Writer, time.Duration, string) (problems []byte, late bool, err error) {
	return nil, false, toolerr.New("this needs the sandbox of macOS")
}
