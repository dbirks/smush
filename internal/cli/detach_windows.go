//go:build windows

package cli

import (
	"os/exec"
	"syscall"
)

// detachProcess starts the child in a new process group so it outlives the CLI.
func detachProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}
