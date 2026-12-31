//go:build unix

package pi_goal_x

import (
	"os/exec"
	"syscall"
)

// killVerifyChild kills a verify shell and everything it started.
func killVerifyChild(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) != nil {
		_ = cmd.Process.Kill()
	}
}
