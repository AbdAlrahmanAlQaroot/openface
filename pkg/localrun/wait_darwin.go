//go:build darwin

package localrun

import "golang.org/x/sys/unix"

// waitUntilExitNoReap blocks until pid exits WITHOUT reaping it via kqueue EVFILT_PROC,
// returning true when pid is confirmed exited (still unreaped) so the caller can mark
// p.exited = true under RunningProcess.mu before cmd.Wait() reaps the zombie.
func waitUntilExitNoReap(pid int) bool {
	if pid <= 0 {
		return false
	}
	kq, err := unix.Kqueue()
	if err != nil {
		return false
	}
	defer unix.Close(kq)

	return waitUntilExitNoReapWithKevent(kq, pid, unix.Kevent)
}

func waitUntilExitNoReapWithKevent(
	kq int,
	pid int,
	keventFn func(kq int, changes, events []unix.Kevent_t, timeout *unix.Timespec) (int, error),
) bool {
	ev := unix.Kevent_t{
		Ident:  uint64(pid),
		Filter: unix.EVFILT_PROC,
		Flags:  unix.EV_ADD | unix.EV_ONESHOT,
		Fflags: unix.NOTE_EXIT,
	}
	// Register first with nil eventlist so registration errors are returned directly
	// via err rather than delivered as an EV_ERROR entry in out[0].
	for {
		_, err := keventFn(kq, []unix.Kevent_t{ev}, nil, nil)
		if err == unix.EINTR {
			continue
		}
		if err == unix.ESRCH {
			// Process already exited and is waiting as a zombie to be reaped.
			return true
		}
		if err != nil {
			return false
		}
		break
	}

	var out [1]unix.Kevent_t
	for {
		n, err := keventFn(kq, nil, out[:], nil)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return false
		}
		if n <= 0 {
			continue
		}
		if out[0].Flags&unix.EV_ERROR != 0 {
			return out[0].Data == int64(unix.ESRCH)
		}
		if out[0].Fflags&unix.NOTE_EXIT != 0 {
			return true
		}
	}
}
