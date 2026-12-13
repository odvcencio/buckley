//go:build windows

package main

import (
	"os/exec"
	"syscall"
)

func configureDetachedSwarmCmd(cmd *exec.Cmd) {
	if cmd != nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
	}
}
