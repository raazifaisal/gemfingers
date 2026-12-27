package main

import (
	"os/exec"
	"syscall"
)

// apart keeps Ctrl+C in the terminal away from the server: the app ends it.
func apart(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}
