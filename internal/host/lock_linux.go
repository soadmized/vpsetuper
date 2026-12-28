//go:build linux

package host

import (
	"os"
	"syscall"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/account"
	"github.com/soadmized/vpsetuper/internal/fileutil"
)

func Lock(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, errors.Wrapf(err, "open lock file %s", path)
	}

	info, err := file.Stat()
	if err == nil && !fileutil.OwnedFile(info, account.EffectiveUID()) {
		err = errors.Errorf("unsafe lock file %s", path)
	}

	if err == nil {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			err = errors.New("another vpsetuper process holds the lock")
		}
	}

	if err != nil {
		_ = file.Close()

		return nil, err
	}

	return file, nil
}
