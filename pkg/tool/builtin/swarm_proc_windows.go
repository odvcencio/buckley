//go:build windows

package builtin

import "os"

func swarmProcessAlive(pid int) bool {
	return pid > 0 && pid == os.Getpid()
}
