package host

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/account"
	"github.com/soadmized/vpsetuper/internal/apt"
	"github.com/soadmized/vpsetuper/internal/command"
	"github.com/soadmized/vpsetuper/internal/fileutil"
)

const StateDirectory = "/var/lib/vpsetuper"

func ProtectTools(ctx context.Context, manager *apt.Manager, installed apt.Packages) error {
	manager.Protect(installed, "cron", "make")

	provider, err := cronProvider(ctx, manager, installed)
	if err != nil {
		return err
	}

	if provider != "" {
		manager.Protect(installed, provider)
	}

	return nil
}

func cronProvider(ctx context.Context, manager *apt.Manager, installed apt.Packages) (string, error) {
	if installed["cron"] != "" {
		return "cron", nil
	}

	path, err := command.Lookup("crontab", command.SystemPath)
	if errors.Is(err, exec.ErrNotFound) {
		return "", nil
	}

	if err != nil {
		return "", errors.Wrap(err, "locate crontab")
	}

	name, err := crontabOwner(ctx, manager, path)
	if err != nil {
		return "", err
	}

	if name == "" || installed[name] == "" {
		return "", errors.Errorf("cannot safely install cron alongside unmanaged crontab at %s", path)
	}

	units, err := manager.Files(ctx, name)
	if err != nil {
		return "", errors.Wrap(err, "list cron provider files")
	}

	if cronServiceExists(units) {
		return name, nil
	}

	return "", errors.Errorf("cannot identify the service for cron provider %s", name)
}

func crontabOwner(ctx context.Context, manager *apt.Manager, path string) (string, error) {
	name, err := manager.Owner(ctx, path)
	if err != nil || name != "" {
		return name, errors.Wrap(err, "identify package owning crontab")
	}

	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", errors.Wrapf(err, "resolve crontab path %s", path)
	}

	owner, err := manager.Owner(ctx, resolved)

	return owner, errors.Wrap(err, "identify package owning the resolved crontab")
}

func cronServiceExists(units string) bool {
	for path := range strings.SplitSeq(units, "\n") {
		if strings.Contains(path, "/systemd/system/") &&
			(strings.HasSuffix(path, ".service") || strings.HasSuffix(path, ".timer")) {
			_, err := os.Stat(path)
			if err == nil {
				return true
			}
		}
	}

	return false
}

func EnsureTools(ctx context.Context, run command.Runner, manager *apt.Manager) error {
	installed, err := manager.Installed(ctx)
	if err != nil {
		return errors.Wrap(err, "list packages before installing cron and make")
	}

	provider, err := cronProvider(ctx, manager, installed)
	if err != nil {
		return err
	}

	var missing []string

	if provider == "" {
		missing = append(missing, "cron")
	}

	makePath, err := findMake(installed)
	if err != nil {
		return err
	}

	if makePath == "" {
		missing = append(missing, "make")
	}

	err = installTools(ctx, run, manager, provider, missing)
	if err != nil {
		return err
	}

	return verifyTools(ctx, run, makePath)
}

func installTools(ctx context.Context, run command.Runner, manager *apt.Manager, provider string, missing []string) error {
	if len(missing) != 0 {
		err := manager.Update(ctx)
		if err != nil {
			return errors.Wrap(err, "refresh package indexes for cron and make")
		}
	}

	err := fileutil.RootDirectory(StateDirectory, 0700)
	if err != nil {
		return errors.Wrap(err, "prepare setup state directory")
	}

	cronPendingPath := filepath.Join(StateDirectory, "cron-enable-pending")

	err = beginCronSetup(cronPendingPath, provider)
	if err != nil {
		return err
	}

	err = manager.InstallMissing(ctx, missing)
	if err != nil {
		return errors.Wrap(err, "install missing cron or make packages")
	}

	return finishCronSetup(ctx, run, cronPendingPath)
}

const cronPending = "enable cron.service\n"

func beginCronSetup(path, provider string) error {
	marker, err := fileutil.Read(path, account.EffectiveUID())
	if err != nil {
		return errors.Wrap(err, "inspect cron setup marker")
	}

	if marker.Exists() && provider != "" && provider != "cron" {
		return errors.Errorf("pending cron.service setup conflicts with provider %s", provider)
	}

	if provider == "" {
		return errors.Wrap(marker.Write([]byte(cronPending), 0600, false, nil), "record pending cron setup")
	}

	return nil
}

func finishCronSetup(ctx context.Context, run command.Runner, path string) error {
	marker, err := fileutil.Read(path, account.EffectiveUID())
	if err != nil || !marker.Exists() {
		return errors.Wrap(err, "inspect cron setup marker")
	}

	if marker.Text() != cronPending {
		return errors.Errorf("unexpected cron setup marker %s", path)
	}

	err = EnableService(ctx, run, "cron.service")
	if err != nil {
		return err
	}

	return errors.Wrap(marker.Remove(), "clear pending cron setup")
}

func verifyTools(ctx context.Context, run command.Runner, makePath string) error {
	_, err := command.Lookup("crontab", command.SystemPath)
	if err != nil {
		return errors.Wrap(err, "verify crontab is available")
	}

	if makePath == "" {
		makePath = "/usr/bin/make"
	}

	_, err = run(ctx, command.Spec{Name: makePath, Args: []string{"--version"}})

	return err
}

func findMake(installed apt.Packages) (string, error) {
	path, err := command.Lookup("make", command.SystemPath+":/usr/local/bin")
	if installed["make"] == "" && errors.Is(err, exec.ErrNotFound) {
		return "", nil
	}

	return path, errors.Wrap(err, "locate make")
}
