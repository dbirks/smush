//go:build linux

package main

import "syscall"

// childProcAttr configures the API child process. Setpgid puts the child in its own
// process group so signals target the child, never the supervisor. Pdeathsig=SIGKILL
// makes the kernel kill the child if the supervisor dies abruptly (crash, SIGKILL from
// CI cancellation) instead of leaving it holding the API listener, the database
// single-writer lock and the fixture dir (RR17-001).
func childProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}
