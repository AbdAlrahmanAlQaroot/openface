//go:build linux

package localrun

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// waitUntilExitNoReap blocks until pid exits WITHOUT reaping it, returning true when
// pid is confirmed exited (still unreaped) so the caller can mark p.exited = true under
// RunningProcess.mu before cmd.Wait() releases the PID back to the OS.
func waitUntilExitNoReap(pid int) bool {
	return waitUntilExitNoReapWithWaitid(pid, unix.Waitid)
}

func waitUntilExitNoReapWithWaitid(
	pid int,
	waitidFn func(idType int, id int, info *unix.Siginfo, options int, rusage *unix.Rusage) error,
) bool {
	if pid <= 0 {
		return false
	}
	var si unix.Siginfo
	for {
		err := waitidFn(unix.P_PID, pid, &si, unix.WEXITED|unix.WNOWAIT, nil)
		if err == syscall.EINTR {
			continue
		}
		return err == nil
	}
}
