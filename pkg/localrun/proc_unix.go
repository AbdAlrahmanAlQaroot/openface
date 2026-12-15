//go:build unix

package localrun

import (
	"errors"
	"os/exec"
	"syscall"
)

type processController struct{}

func configureProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func attachProcessController(_ *exec.Cmd) *processController {
	return nil
}

func (c *processController) close() {}

func terminateProcessTree(cmd *exec.Cmd, _ *processController, inOwnProcessGroup bool, force bool) {
	if cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 0 {
		return
	}
	sig := syscall.SIGTERM
	if force {
		sig = syscall.SIGKILL
	}
	if inOwnProcessGroup {
		// Negative PID signals the entire process group created via Setpgid.
		if err := syscall.Kill(-cmd.Process.Pid, sig); err == nil {
			return
		}
	}
	_ = cmd.Process.Signal(sig)
}

func isProcessGone(pid int) bool {
	if pid <= 0 {
		return true
	}
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}
