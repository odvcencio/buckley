//go:build !unix

package main

func swarmPIDAlive(pid int) bool {
	return true
}
