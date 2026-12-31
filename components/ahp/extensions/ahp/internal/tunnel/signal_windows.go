//go:build windows

package tunnel

import (
	"os"
	"os/exec"
	"syscall"
)

func setProcessGroup(*exec.Cmd) {}

func killProcessGroup(p *os.Process) error {
	if p == nil {
		return nil
	}
	return p.Kill()
}

// Windows reports no signals for an exited child.
func signalName(s syscall.Signal) string { return s.String() }
