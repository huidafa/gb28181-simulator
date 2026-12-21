//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"time"
)

// configureDetachedProcess 在 Unix 下让后台进程脱离当前会话与控制终端
func configureDetachedProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// processAlive 判断指定 PID 的进程是否仍在运行
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}
	return errors.Is(err, syscall.EPERM)
}

// terminateProcess 先发送 SIGTERM，超时后发送 SIGKILL
func terminateProcess(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("无效进程号: %d", pid)
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}
