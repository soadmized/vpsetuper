package fileutil

import (
	"bytes"
	"os"
	"path/filepath"
	"syscall"

	"github.com/cockroachdb/errors"
)

type Snapshot struct {
	path string
	data []byte
	info os.FileInfo
}

func Read(path string, uid uint32) (Snapshot, error) {
	result := Snapshot{path: path}

	info, err := os.Lstat(path)

	if errors.Is(err, os.ErrNotExist) {
		return result, nil
	}

	if err != nil {
		return result, errors.Wrapf(err, "inspect file %s", path)
	}

	if !OwnedFile(info, uid) {
		return result, errors.Errorf("%s: expected a regular file owned by uid %d with safe permissions", path, uid)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return result, errors.Wrapf(err, "read file %s", path)
	}

	result.data, result.info = data, info

	return result, nil
}

func (original Snapshot) Path() string { return original.path }

func (original Snapshot) Text() string { return string(original.data) }

func (original Snapshot) Exists() bool { return original.info != nil }

func (original Snapshot) Mode() os.FileMode {
	if original.info == nil {
		return 0
	}

	return original.info.Mode()
}

func OwnedFile(info os.FileInfo, uid uint32) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)

	return info.Mode().IsRegular() && ok && stat.Uid == uid && info.Mode().Perm()&0022 == 0
}

func (original Snapshot) Write(data []byte, mode os.FileMode, backup bool, validate func(string) error) error {
	if original.info != nil && bytes.Equal(original.data, data) {
		return original.checkUnchanged()
	}

	temp, err := os.CreateTemp(filepath.Dir(original.path), "."+filepath.Base(original.path)+".*")
	if err != nil {
		return errors.Wrapf(err, "create temporary file for %s", original.path)
	}

	defer func() {
		_ = temp.Close()
		_ = os.Remove(temp.Name())
	}()

	err = original.writeTemporary(temp, data, mode, validate)
	if err != nil {
		return err
	}

	err = original.checkUnchanged()
	if err != nil {
		return err
	}

	if backup {
		err := original.Backup()
		if err != nil {
			return err
		}
	}

	err = os.Rename(temp.Name(), original.path)
	if err != nil {
		return errors.Wrapf(err, "replace file %s", original.path)
	}

	return syncParent(original.path)
}

func (original Snapshot) Remove() error {
	if !original.Exists() {
		return nil
	}

	err := original.checkUnchanged()
	if err != nil {
		return err
	}

	err = os.Remove(original.path)
	if err != nil {
		return errors.Wrapf(err, "remove %s", original.path)
	}

	return syncParent(original.path)
}

func syncParent(path string) error {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return errors.Wrapf(err, "open parent directory of %s", path)
	}

	defer func() { _ = dir.Close() }()

	return errors.Wrapf(dir.Sync(), "sync parent directory of %s", path)
}

func (original Snapshot) Backup() error {
	if original.info == nil {
		return nil
	}

	file, err := os.CreateTemp(filepath.Dir(original.path), filepath.Base(original.path)+".vpsetuper-backup.*")
	if err != nil {
		return errors.Wrapf(err, "create backup for %s", original.path)
	}

	_, writeErr := file.Write(original.data)

	err = errors.Join(writeErr, file.Sync(), file.Close())
	if err != nil {
		_ = os.Remove(file.Name())
	}

	return err
}

func (original Snapshot) writeTemporary(temp *os.File, data []byte, mode os.FileMode, validate func(string) error) error {
	if original.info != nil {
		mode = original.info.Mode().Perm()

		stat, ok := original.info.Sys().(*syscall.Stat_t)
		if !ok {
			return errors.Errorf("cannot read original ownership of %s", original.path)
		}

		err := temp.Chown(int(stat.Uid), int(stat.Gid))
		if err != nil {
			return errors.Wrapf(err, "preserving ownership of %s", original.path)
		}
	}

	err := temp.Chmod(mode)
	if err != nil {
		return errors.Wrapf(err, "set permissions on temporary file for %s", original.path)
	}

	_, err = temp.Write(data)
	if err != nil {
		return errors.Wrapf(err, "write temporary file for %s", original.path)
	}

	err = temp.Sync()
	if err != nil {
		return errors.Wrapf(err, "sync temporary file for %s", original.path)
	}

	err = temp.Close()
	if err != nil {
		return errors.Wrapf(err, "close temporary file for %s", original.path)
	}

	if validate != nil {
		err := validate(temp.Name())
		if err != nil {
			return err
		}
	}

	return nil
}

func (original Snapshot) checkUnchanged() error {
	current, err := os.Lstat(original.path)
	if original.info == nil {
		if !errors.Is(err, os.ErrNotExist) {
			return errors.Errorf("%s appeared during setup", original.path)
		}

		return nil
	}

	if err != nil || !os.SameFile(original.info, current) {
		return errors.Errorf("%s was replaced during setup", original.path)
	}

	if !sameFileMetadata(original.info, current) {
		return errors.Errorf("ownership or permissions of %s changed during setup", original.path)
	}

	data, err := os.ReadFile(original.path)
	if err != nil || !bytes.Equal(data, original.data) {
		return errors.Errorf("%s changed during setup", original.path)
	}

	return nil
}

func sameFileMetadata(original, current os.FileInfo) bool {
	oldStat, oldOK := original.Sys().(*syscall.Stat_t)
	newStat, newOK := current.Sys().(*syscall.Stat_t)

	return oldOK && newOK && original.Mode() == current.Mode() && oldStat.Uid == newStat.Uid && oldStat.Gid == newStat.Gid
}

func RootDirectory(path string, mode os.FileMode) error {
	err := os.Mkdir(path, mode)
	if err != nil && !errors.Is(err, os.ErrExist) {
		return errors.Wrapf(err, "create directory %s", path)
	}

	info, err := os.Lstat(path)
	if err != nil {
		return errors.Wrapf(err, "inspect directory %s", path)
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || stat.Uid != 0 || info.Mode().Perm()&0022 != 0 {
		return errors.Errorf("%s: expected a root-owned directory with safe permissions", path)
	}

	return nil
}
