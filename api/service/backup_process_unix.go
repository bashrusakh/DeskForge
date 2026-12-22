//go:build unix

package service

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// configureBackupProcess puts the dump/restore client in its own process group
// and makes cancellation kill the whole group, so a client that spawned a
// helper cannot outlive the request.
func configureBackupProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			if errors.Is(err, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			return err
		}
		return nil
	}
}
