//go:build !unix && !windows

package localrun

import "os/exec"

type processController struct{}

func configureProcessGroup(_ *exec.Cmd) {}

func attachProcessController(_ *exec.Cmd) *processController { return nil }

func (c *processController) close() {}

func terminateProcessTree(cmd *exec.Cmd, _ *processController, _ bool, _ bool) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}

func isProcessGone(_ int) bool { return true }
