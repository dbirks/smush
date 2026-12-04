//go:build !linux

package main

import "syscall"

// childProcAttr: Pdeathsig is Linux-only, so on macOS the child watches its parent
// itself (polling os.Getppid in runChild, child.go) to exit when the supervisor dies
// abruptly (RR17-001).
func childProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
