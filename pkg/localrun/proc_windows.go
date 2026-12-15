//go:build windows

package localrun

import (
	"os/exec"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

type processController struct {
	mu  sync.Mutex
	job windows.Handle
}

func configureProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &windows.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP,
	}
}

func attachProcessController(cmd *exec.Cmd) *processController {
	if cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 0 {
		return nil
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil || job == 0 {
		return nil
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		_ = windows.CloseHandle(job)
		return nil
	}
	procH, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		_ = windows.CloseHandle(job)
		return nil
	}
	defer windows.CloseHandle(procH)
	if err := windows.AssignProcessToJobObject(job, procH); err != nil {
		_ = windows.CloseHandle(job)
		return nil
	}
	return &processController{job: job}
}

func (c *processController) close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	job := c.job
	c.job = 0
	c.mu.Unlock()
	if job != 0 {
		_ = windows.CloseHandle(job)
	}
}

func terminateProcessTree(cmd *exec.Cmd, ctrl *processController, _ bool, _ bool) {
	if ctrl != nil {
		ctrl.mu.Lock()
		job := ctrl.job
		ctrl.mu.Unlock()
		if job != 0 {
			if err := windows.TerminateJobObject(job, 1); err == nil {
				return
			}
		}
	}
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}

func isProcessGone(pid int) bool {
	if pid <= 0 {
		return true
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return true
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return true
	}
	const stillActive = 259 // STILL_ACTIVE
	return code != stillActive
}
