//go:build !unix

package pi_goal_x

import "os/exec"

// killVerifyChild kills a verify shell (no process groups on this platform).
func killVerifyChild(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
