//go:build linux

package localrun

import (
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestWaitUntilExitNoReapWithWaitidECHILDAndEINTR(t *testing.T) {
	if waitUntilExitNoReapWithWaitid(0, func(int, int, *unix.Siginfo, int, *unix.Rusage) error {
		t.Fatal("waitid must not be called for pid <= 0")
		return nil
	}) {
		t.Fatal("expected false for pid <= 0")
	}

	// EINTR retries until waitid returns nil -> true.
	calls := 0
	ok := waitUntilExitNoReapWithWaitid(12345, func(idType int, id int, _ *unix.Siginfo, options int, _ *unix.Rusage) error {
		calls++
		if idType != unix.P_PID || id != 12345 || options != (unix.WEXITED|unix.WNOWAIT) {
			t.Fatalf("unexpected waitid args: idType=%d id=%d options=%d", idType, id, options)
		}
		if calls == 1 {
			return syscall.EINTR
		}
		return nil
	})
	if !ok || calls != 2 {
		t.Fatalf("expected EINTR retry then true (calls=2), got ok=%v calls=%d", ok, calls)
	}

	// ECHILD MUST return false (never assume PID is still unreaped — PID may already be recycled!).
	if waitUntilExitNoReapWithWaitid(12345, func(int, int, *unix.Siginfo, int, *unix.Rusage) error {
		return syscall.ECHILD
	}) {
		t.Fatal("SECURITY: waitUntilExitNoReapWithWaitid must return false on ECHILD")
	}

	// Other errors MUST also return false.
	if waitUntilExitNoReapWithWaitid(12345, func(int, int, *unix.Siginfo, int, *unix.Rusage) error {
		return syscall.EINVAL
	}) {
		t.Fatal("expected false on EINVAL")
	}
}
