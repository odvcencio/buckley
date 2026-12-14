//go:build !unix

package main

// signalEusociaProcess is a no-op on platforms without POSIX signals;
// WAL state remains the source of truth for stop/cancel there.
func signalEusociaProcess(pid int) (bool, error) {
	return false, nil
}
