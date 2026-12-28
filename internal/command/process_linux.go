//go:build linux

package command

import (
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/account"
)

func configureProcess(cmd *exec.Cmd, user *account.Account) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if user != nil {
		cmd.SysProcAttr.Credential = &syscall.Credential{
			Uid: user.UID, Gid: user.GID, Groups: user.Groups,
		}
	}

	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}

		return errors.Wrap(err, "terminate process group")
	}
	cmd.WaitDelay = 5 * time.Second
}

func stopProcessGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
