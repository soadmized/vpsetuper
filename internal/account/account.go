package account

import (
	"os"
	"os/user"
	"path/filepath"
	"strconv"

	"github.com/cockroachdb/errors"
)

type Account struct {
	Name   string
	Home   string
	UID    uint32
	GID    uint32
	Groups []uint32
}

func EffectiveUID() uint32 {
	return uint32(os.Geteuid()) //nolint:gosec // The OS returns an unsigned uid_t.
}

func Resolve(name string) (Account, error) {
	fromSudo := name == "" && os.Getenv("SUDO_USER") != ""

	if name == "" {
		name = os.Getenv("SUDO_USER")
		if name == "" {
			name = "root"
		}
	}

	entry, err := user.Lookup(name)
	if err != nil {
		return Account{}, errors.Wrapf(err, "look up account %q", name)
	}

	if fromSudo && entry.Uid != os.Getenv("SUDO_UID") {
		return Account{}, errors.Errorf("sudo account %q does not match the caller uid", name)
	}

	return parseAccount(entry, name)
}

func parseAccount(entry *user.User, name string) (Account, error) {
	uid, err := strconv.ParseUint(entry.Uid, 10, 32)
	if err != nil {
		return Account{}, errors.Wrap(err, "parse account uid")
	}

	gid, err := strconv.ParseUint(entry.Gid, 10, 32)
	if err != nil {
		return Account{}, errors.Wrap(err, "parse account gid")
	}

	if !filepath.IsAbs(entry.HomeDir) || filepath.Clean(entry.HomeDir) == "/" {
		return Account{}, errors.Errorf("invalid home directory for %s", name)
	}

	groups, err := entry.GroupIds()
	if err != nil {
		return Account{}, errors.Wrapf(err, "list groups for account %q", name)
	}

	target := Account{
		Name: entry.Username, Home: filepath.Clean(entry.HomeDir), UID: uint32(uid), GID: uint32(gid),
	}

	for _, group := range groups {
		id, err := strconv.ParseUint(group, 10, 32)
		if err != nil {
			return Account{}, errors.Wrap(err, "parse supplementary gid")
		}

		target.Groups = append(target.Groups, uint32(id))
	}

	return target, nil
}
