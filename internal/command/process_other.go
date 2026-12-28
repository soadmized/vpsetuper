//go:build !linux

package command

import (
	"os/exec"

	"github.com/soadmized/vpsetuper/internal/account"
)

func configureProcess(*exec.Cmd, *account.Account) {}
func stopProcessGroup(*exec.Cmd)                   {}
