//go:build !windows

package external

import (
	"os/exec"
	"syscall"
	"time"
)

// configureExternalCommandCancellation places the child in its own process
// group so cancellation kills descendants instead of waiting on leaked pipes.
func configureExternalCommandCancellation(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error {
		if command.Process == nil {
			return nil
		}
		err := syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		if err == syscall.ESRCH {
			return nil
		}
		return err
	}
	command.WaitDelay = 2 * time.Second
}
