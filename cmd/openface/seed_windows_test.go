//go:build windows

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestWindowsDaemonLockContentionAndRelease(t *testing.T) {
	home := t.TempDir()

	// Before acquiring lock, lock file does not exist.
	if supported, held := isDaemonLockHeld(home); supported || held {
		t.Fatalf("expected unlocked nonexistent lock, got supported=%v held=%v", supported, held)
	}

	lockFile, err := acquireDaemonLock(home)
	if err != nil {
		t.Fatalf("acquireDaemonLock failed: %v", err)
	}
	defer releaseDaemonLock(lockFile)

	// A second acquire while held must fail immediately.
	if second, err := acquireDaemonLock(home); err == nil {
		releaseDaemonLock(second)
		t.Fatalf("expected second acquireDaemonLock to fail while lock is held")
	}

	// isDaemonLockHeld must report supported=true, held=true.
	if supported, held := isDaemonLockHeld(home); !supported || !held {
		t.Fatalf("expected supported=true held=true, got supported=%v held=%v", supported, held)
	}

	// Releasing the lock allows re-acquisition.
	releaseDaemonLock(lockFile)
	lockFile = nil
	if supported, held := isDaemonLockHeld(home); !supported || held {
		t.Fatalf("expected supported=true held=false after release, got supported=%v held=%v", supported, held)
	}
	reacquired, err := acquireDaemonLock(home)
	if err != nil {
		t.Fatalf("re-acquire after release failed: %v", err)
	}
	releaseDaemonLock(reacquired)
}

func TestWindowsDetachedProcAndAlive(t *testing.T) {
	if !isProcessAlive(os.Getpid()) {
		t.Fatalf("expected current Windows PID %d to be reported alive", os.Getpid())
	}
	if isProcessAlive(0) || isProcessAlive(-1) {
		t.Fatalf("expected invalid PIDs to report not alive")
	}
	cmd := exec.Command("cmd.exe", "/c", "echo", "ok")
	configureDetachedProc(cmd)
	if cmd.SysProcAttr == nil {
		t.Fatalf("expected SysProcAttr to be configured")
	}
	const wantFlags = 0x00000008 | 0x00000200
	if cmd.SysProcAttr.CreationFlags&wantFlags != wantFlags {
		t.Fatalf("expected DETACHED_PROCESS|CREATE_NEW_PROCESS_GROUP (0x%x), got 0x%x", wantFlags, cmd.SysProcAttr.CreationFlags)
	}
}

func TestWindowsStartupVBSAutostart(t *testing.T) {
	appData := t.TempDir()
	t.Setenv("APPDATA", appData)
	seedHome := filepath.Join(t.TempDir(), "openface seed")

	vbsPath, err := installAutostartService(seedHome)
	if err != nil {
		t.Fatalf("installAutostartService failed: %v", err)
	}
	if !strings.HasSuffix(strings.ToLower(vbsPath), "openface-seed.vbs") {
		t.Fatalf("expected openface-seed.vbs path, got %q", vbsPath)
	}
	raw, err := os.ReadFile(vbsPath)
	if err != nil {
		t.Fatalf("failed reading startup vbs: %v", err)
	}
	body := string(raw)
	if !strings.Contains(body, `CreateObject("WScript.Shell")`) || !strings.Contains(body, `, 0, False`) {
		t.Fatalf("expected headless WScript.Shell launcher, got:\n%s", body)
	}
	if !strings.Contains(body, seedHome) {
		t.Fatalf("expected seedHome %q inside launcher, got:\n%s", seedHome, body)
	}
	if !strings.Contains(body, "daemon.log") || !strings.Contains(body, "2>&1") {
		t.Fatalf("expected Windows startup launcher to redirect stdout/stderr to daemon.log, got:\n%s", body)
	}

	removeAutostartService()
	if _, err := os.Stat(vbsPath); !os.IsNotExist(err) {
		t.Fatalf("expected removeAutostartService to delete %q, err=%v", vbsPath, err)
	}
}

func TestWindowsGracefulStopSentinelWatcherAndTerminateHelper(t *testing.T) {
	home := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startStopSentinelWatcher(ctx, home, cancel)
	// Stale stop sentinel carrying a mismatched PID must be ignored.
	if err := os.WriteFile(seedStopSentinelPath(home), []byte("99999999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
		t.Fatal("stale stop sentinel with mismatched PID must NOT cancel context")
	case <-time.After(450 * time.Millisecond):
	}
	// Matching PID cancels cleanly.
	if err := os.WriteFile(seedStopSentinelPath(home), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("expected Windows stop sentinel watcher to cancel context cleanly")
	}
	// Invalid/non-existent PID returns cleanly without leaving sentinel file behind.
	if err := terminateDaemonProcess(home, 0, 50*time.Millisecond); err != nil {
		t.Fatalf("terminateDaemonProcess(pid=0) failed: %v", err)
	}
}
