//go:build windows

package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func configureSysProc(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP,
		HideWindow:    true,
	}
}

// newTreeKiller 组合 Windows Job Object（KILL_ON_JOB_CLOSE）与 taskkill /T /F，确保杀整棵进程树。
func newTreeKiller(cmd *exec.Cmd) (kill func(), cleanup func()) {
	var mu sync.Mutex
	var job windows.Handle

	if h, err := createKillOnCloseJob(cmd.Process.Pid); err == nil {
		job = h
	}

	closeJob := func() {
		mu.Lock()
		defer mu.Unlock()
		if job != 0 {
			_ = windows.CloseHandle(job)
			job = 0
		}
	}

	kill = func() {
		// 先关闭 Job 句柄触发 KILL_ON_JOB_CLOSE，覆盖脱离 Win32 父子链的 MSYS 孙进程
		closeJob()

		// 再用 taskkill 清理不在同一 Job 中的进程树分支
		systemRoot := os.Getenv("SystemRoot")
		if systemRoot == "" {
			systemRoot = `C:\Windows`
		}
		taskkillPath := filepath.Join(systemRoot, "System32", "taskkill.exe")
		tkCmd := exec.Command(taskkillPath, "/PID", strconv.Itoa(cmd.Process.Pid), "/T", "/F")
		if _, statErr := os.Stat(taskkillPath); statErr != nil {
			tkCmd = exec.Command("taskkill", "/PID", strconv.Itoa(cmd.Process.Pid), "/T", "/F")
		}
		tkCmd.SysProcAttr = &syscall.SysProcAttr{
			HideWindow:    true,
			CreationFlags: windows.CREATE_NO_WINDOW,
		}
		tkCmd.WaitDelay = 2 * time.Second
		if startErr := tkCmd.Start(); startErr == nil {
			done := make(chan struct{})
			go func() {
				_ = tkCmd.Wait()
				close(done)
			}()
			timer := time.NewTimer(3 * time.Second)
			select {
			case <-done:
			case <-timer.C:
				if tkCmd.Process != nil {
					_ = tkCmd.Process.Kill()
				}
				<-done
			}
			timer.Stop()
		}

		_ = cmd.Process.Kill()
	}

	return kill, closeJob
}

func createKillOnCloseJob(pid int) (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		_ = windows.CloseHandle(job)
		return 0, err
	}

	ph, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		_ = windows.CloseHandle(job)
		return 0, err
	}
	defer func() { _ = windows.CloseHandle(ph) }()

	if err := windows.AssignProcessToJobObject(job, ph); err != nil {
		_ = windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}
