//go:build !unix

package pi_goal_x

func verifyShell(command string) (string, []string) { return "cmd", []string{"/c", command} }
