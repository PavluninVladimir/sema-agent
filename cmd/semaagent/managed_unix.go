//go:build !windows

package main

import (
	"os"
	"os/exec"
	"syscall"
)

func managedPath() string { return "/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin" }
func managedProcess(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error {
		err := syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
		if err == syscall.ESRCH {
			return os.ErrProcessDone
		}
		return err
	}
}
