//go:build !linux

package host

import (
	"os"

	"github.com/cockroachdb/errors"
)

func Lock(string) (*os.File, error) {
	return nil, errors.New("vpsetuper requires linux")
}
