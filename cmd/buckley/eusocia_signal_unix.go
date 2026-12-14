//go:build unix

package main

import (
	"errors"
	"os"
	"syscall"
)

// signalEusociaProcess sends SIGTERM to pid when it identifies a live
// process other than the current one. A missing process (ESRCH) is
// reported as (false, nil) so callers can treat it as already stopped.
func signalEusociaProcess(pid int) (bool, error) {
	if pid <= 0 || pid == os.Getpid() {
		return false, nil
	}
	err := syscall.Kill(pid, syscall.SIGTERM)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	return false, err
}
