//go:build !windows

package proc

import (
	"os/exec"
	"syscall"
)

// Prepare puts the child in its own process group.
func Prepare(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// Contain returns a function that kills the child's whole process group.
func Contain(cmd *exec.Cmd) func() {
	return func() {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	}
}
