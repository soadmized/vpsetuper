//go:build !linux

package setup

import (
	"os"
	"os/exec"

	"github.com/cockroachdb/errors"
)

func configureProcess(*exec.Cmd, *account) {}
func stopProcessGroup(*exec.Cmd)           {}
func isTerminal(*os.File) bool             { return false }

func lockHost(string) (*os.File, error) {
	return nil, errors.New("vpsetuper requires linux")
}
