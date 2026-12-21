//go:build !unix

package builtin

import "os"

func swarmInspectPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	_, err := os.FindProcess(pid)
	return err == nil
}
