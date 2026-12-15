//go:build !windows

package builtin

import (
	"errors"
	"syscall"
)

func swarmProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
