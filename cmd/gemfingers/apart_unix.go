//go:build !windows

package main

import (
	"os/exec"
	"syscall"
)

// apart keeps the signals of the terminal away from the server: the app ends it.
func apart(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
