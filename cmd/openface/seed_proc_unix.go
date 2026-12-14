//go:build !windows

package main

import (
	"os"
	"os/exec"
	"syscall"
	"time"
)

func configureDetachedProc(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func isProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	// Only treat a process owned by the current user as alive (EPERM means a recycled PID owned
	// by another user and must never be mistaken for our user-level background seeder).
	return proc.Signal(syscall.Signal(0)) == nil
}

func terminateProcessWithStatus(pid int, wait time.Duration) (escalated bool, err error) {
	if pid <= 0 {
		return false, nil
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false, nil
	}
	if err := proc.Signal(syscall.SIGTERM); err != nil {
		return false, nil
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if !isProcessAlive(pid) {
			return false, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = proc.Signal(syscall.SIGKILL)
	return true, nil
}

func terminateProcess(pid int, wait time.Duration) error {
	_, err := terminateProcessWithStatus(pid, wait)
	return err
}

func terminateDaemonProcessWithStatus(_ string, pid int, wait time.Duration) (bool, error) {
	return terminateProcessWithStatus(pid, wait)
}

func terminateDaemonProcess(home string, pid int, wait time.Duration) error {
	_, err := terminateDaemonProcessWithStatus(home, pid, wait)
	return err
}
