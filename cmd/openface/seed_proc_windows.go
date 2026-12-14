//go:build windows

package main

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

func configureDetachedProc(cmd *exec.Cmd) {
	const (
		detachedProcess       = 0x00000008
		createNewProcessGroup = 0x00000200
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: detachedProcess | createNewProcessGroup}
}

func isProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	const processQueryLimitedInfo = 0x1000
	h, err := syscall.OpenProcess(processQueryLimitedInfo, false, uint32(pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	const stillActive = 259
	return code == stillActive
}

func terminateProcess(pid int, wait time.Duration) error {
	if pid <= 0 {
		return nil
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return nil
	}
	_ = proc.Kill()
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if !isProcessAlive(pid) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}

// terminateDaemonProcessWithStatus signals a clean graceful shutdown via the daemon stop sentinel
// file so the running Windows daemon loop flushes seeder_stats.json cleanly before exiting,
// falling back to proc.Kill() if it does not exit within wait.
func terminateDaemonProcessWithStatus(home string, pid int, wait time.Duration) (bool, error) {
	if pid <= 0 {
		return false, nil
	}
	if home != "" {
		stopPath := seedStopSentinelPath(home)
		_ = os.MkdirAll(home, 0o700)
		_ = os.WriteFile(stopPath, []byte(strconv.Itoa(pid)+"\n"), 0o600)
		defer func() { _ = os.Remove(stopPath) }()
		deadline := time.Now().Add(wait)
		for time.Now().Before(deadline) {
			if !isProcessAlive(pid) {
				return false, nil
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	return true, terminateProcess(pid, time.Second)
}

// terminateDaemonProcess signals a clean graceful shutdown via the daemon stop sentinel
// file so the running Windows daemon loop flushes seeder_stats.json cleanly before exiting,
// falling back to proc.Kill() if it does not exit within wait.
func terminateDaemonProcess(home string, pid int, wait time.Duration) error {
	_, err := terminateDaemonProcessWithStatus(home, pid, wait)
	return err
}
