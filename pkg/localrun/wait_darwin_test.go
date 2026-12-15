//go:build darwin

package localrun

import (
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestWaitUntilExitNoReapDarwinRealChildNotReaped(t *testing.T) {
	if waitUntilExitNoReap(0) || waitUntilExitNoReap(-1) {
		t.Fatal("expected non-positive pid to return false")
	}

	// 1. Live short-lived child: waitUntilExitNoReap returns true and leaves zombie unreaped for cmd.Wait().
	cmd := exec.Command("/bin/sh", "-c", "sleep 0.05")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	if !waitUntilExitNoReap(cmd.Process.Pid) {
		_ = cmd.Wait()
		t.Fatal("expected waitUntilExitNoReap to return true for exited child")
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("cmd.Wait failed after waitUntilExitNoReap (child should still be unreaped): %v", err)
	}

	// 2. Already-exited zombie child: registration returns ESRCH (or immediate NOTE_EXIT) -> true, cmd.Wait() still succeeds.
	cmd2 := exec.Command("/bin/sh", "-c", "exit 0")
	if err := cmd2.Start(); err != nil {
		t.Fatalf("start child2: %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	if !waitUntilExitNoReap(cmd2.Process.Pid) {
		_ = cmd2.Wait()
		t.Fatal("expected waitUntilExitNoReap to return true for already-exited zombie child")
	}
	if err := cmd2.Wait(); err != nil {
		t.Fatalf("cmd2.Wait failed after waitUntilExitNoReap: %v", err)
	}
}

func TestWaitUntilExitNoReapDarwinKeventEVErrorAndFlags(t *testing.T) {
	t.Run("registers with nil eventlist, retries EINTR, waits for NOTE_EXIT", func(t *testing.T) {
		call := 0
		ok := waitUntilExitNoReapWithKevent(42, 1234, func(kq int, changes, events []unix.Kevent_t, timeout *unix.Timespec) (int, error) {
			call++
			switch call {
			case 1:
				if len(changes) != 1 || events != nil {
					t.Fatalf("call 1 must register with nil eventlist, got changes=%d events=%v", len(changes), events)
				}
				return 0, unix.EINTR
			case 2:
				if len(changes) != 1 || events != nil {
					t.Fatalf("call 2 must retry registration with nil eventlist, got changes=%d events=%v", len(changes), events)
				}
				return 0, nil
			case 3:
				if changes != nil || len(events) != 1 {
					t.Fatalf("call 3 must wait with nil changelist, got changes=%v events=%d", changes, len(events))
				}
				return 0, unix.EINTR
			case 4:
				// Non-NOTE_EXIT event must NOT trigger early true return.
				events[0] = unix.Kevent_t{Ident: 1234, Filter: unix.EVFILT_PROC, Fflags: unix.NOTE_FORK}
				return 1, nil
			case 5:
				events[0] = unix.Kevent_t{Ident: 1234, Filter: unix.EVFILT_PROC, Fflags: unix.NOTE_EXIT}
				return 1, nil
			default:
				t.Fatalf("unexpected extra kevent call %d", call)
				return 0, unix.EINVAL
			}
		})
		if !ok || call != 5 {
			t.Fatalf("expected ok=true after 5 calls, got ok=%v calls=%d", ok, call)
		}
	})

	t.Run("registration ESRCH returns true, non-ESRCH returns false", func(t *testing.T) {
		if !waitUntilExitNoReapWithKevent(42, 1234, func(kq int, changes, events []unix.Kevent_t, timeout *unix.Timespec) (int, error) {
			return 0, unix.ESRCH
		}) {
			t.Fatal("expected registration ESRCH to return true")
		}
		if waitUntilExitNoReapWithKevent(42, 1234, func(kq int, changes, events []unix.Kevent_t, timeout *unix.Timespec) (int, error) {
			return 0, unix.EACCES
		}) {
			t.Fatal("expected registration EACCES to return false")
		}
	})

	t.Run("wait EV_ERROR returns true only for ESRCH, false for other errnos", func(t *testing.T) {
		runCase := func(dataErrno unix.Errno) bool {
			call := 0
			return waitUntilExitNoReapWithKevent(42, 1234, func(kq int, changes, events []unix.Kevent_t, timeout *unix.Timespec) (int, error) {
				call++
				if call == 1 {
					return 0, nil
				}
				events[0] = unix.Kevent_t{
					Ident:  1234,
					Filter: unix.EVFILT_PROC,
					Flags:  unix.EV_ERROR,
					Data:   int64(dataErrno),
				}
				return 1, nil
			})
		}
		if runCase(unix.EACCES) {
			t.Fatal("EV_ERROR with EACCES must return false (buggy old code returned true)")
		}
		if runCase(unix.EINVAL) {
			t.Fatal("EV_ERROR with EINVAL must return false")
		}
		if !runCase(unix.ESRCH) {
			t.Fatal("EV_ERROR with ESRCH must return true")
		}
	})
}
