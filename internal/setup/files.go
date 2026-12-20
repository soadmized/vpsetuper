package setup

import (
	"bytes"
	"os"
	"path/filepath"
	"syscall"

	"github.com/cockroachdb/errors"
)

type fileSnapshot struct {
	path string
	data []byte
	info os.FileInfo
}

func snapshot(path string, uid uint32) (fileSnapshot, error) {
	result := fileSnapshot{path: path}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	if !ownedFile(info, uid) {
		return result, errors.Errorf("%s: expected a regular file owned by uid %d with safe permissions", path, uid)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return result, err
	}
	result.data, result.info = data, info
	return result, nil
}

func ownedFile(info os.FileInfo, uid uint32) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return info.Mode().IsRegular() && ok && stat.Uid == uid && info.Mode().Perm()&0022 == 0
}

func (original fileSnapshot) write(data []byte, mode os.FileMode, backup bool, validate func(string) error) error {
	if original.info != nil && bytes.Equal(original.data, data) {
		return nil
	}
	temp, err := os.CreateTemp(filepath.Dir(original.path), "."+filepath.Base(original.path)+".*")
	if err != nil {
		return err
	}
	defer func() {
		_ = temp.Close()
		_ = os.Remove(temp.Name())
	}()

	if original.info != nil {
		mode = original.info.Mode().Perm()
		stat := original.info.Sys().(*syscall.Stat_t)
		if err := temp.Chown(int(stat.Uid), int(stat.Gid)); err != nil {
			return errors.Wrapf(err, "preserving ownership of %s", original.path)
		}
	}
	if err := temp.Chmod(mode); err != nil {
		return err
	}
	if _, err := temp.Write(data); err != nil {
		return err
	}
	if err := temp.Sync(); err != nil {
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if validate != nil {
		if err := validate(temp.Name()); err != nil {
			return err
		}
	}
	current, err := os.Lstat(original.path)
	if original.info == nil {
		if !errors.Is(err, os.ErrNotExist) {
			return errors.Errorf("%s appeared during setup", original.path)
		}
	} else {
		if err != nil || !os.SameFile(original.info, current) {
			return errors.Errorf("%s was replaced during setup", original.path)
		}
		data, err := os.ReadFile(original.path)
		if err != nil || !bytes.Equal(data, original.data) {
			return errors.Errorf("%s changed during setup", original.path)
		}
		if backup {
			if err := original.backup(); err != nil {
				return err
			}
		}
	}
	if err := os.Rename(temp.Name(), original.path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(original.path))
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return dir.Sync()
}

func (original fileSnapshot) backup() error {
	if original.info == nil {
		return nil
	}
	file, err := os.CreateTemp(filepath.Dir(original.path), filepath.Base(original.path)+".vpsetuper-backup.*")
	if err != nil {
		return err
	}
	_, writeErr := file.Write(original.data)
	err = errors.Join(writeErr, file.Sync(), file.Close())
	if err != nil {
		_ = os.Remove(file.Name())
	}
	return err
}

func rootDirectory(path string, mode os.FileMode) error {
	if err := os.Mkdir(path, mode); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || stat.Uid != 0 || info.Mode().Perm()&0022 != 0 {
		return errors.Errorf("%s: expected a root-owned directory with safe permissions", path)
	}
	return nil
}
