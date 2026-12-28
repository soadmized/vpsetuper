package command

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/account"
)

const (
	DefaultTimeout  = 30 * time.Second
	DownloadTimeout = 5 * time.Minute
	SystemPath      = "/usr/sbin:/usr/bin:/sbin:/bin"
)

type Spec struct {
	Name    string
	Args    []string
	Timeout time.Duration
	User    *account.Account
	Stdin   io.Reader
	Files   []*os.File
	Dir     string
	Env     []string
}

type Runner func(context.Context, Spec) (string, error)

func Run(ctx context.Context, spec Spec) (string, error) {
	path, err := Lookup(spec.Name, SystemPath)
	if err != nil {
		return "", err
	}

	timeout := spec.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, path, spec.Args...)

	cmd.Stdin = spec.Stdin
	cmd.ExtraFiles = spec.Files
	cmd.Dir = "/"

	if spec.Dir != "" {
		cmd.Dir = spec.Dir
	}

	home, username := "/root", "root"
	if spec.User != nil {
		home, username = spec.User.Home, spec.User.Name
	}

	cmd.Env = append([]string{
		"PATH=" + SystemPath, "LC_ALL=C", "HOME=" + home, "USER=" + username, "LOGNAME=" + username,
		"DEBIAN_FRONTEND=noninteractive", "SYSTEMD_COLORS=0", "GIT_TERMINAL_PROMPT=0",
	}, spec.Env...)

	configureProcess(cmd, spec.User)

	var stdout, stderr bytes.Buffer

	cmd.Stdout, cmd.Stderr = &stdout, &stderr

	err = cmd.Run()
	if err != nil {
		if ctx.Err() != nil {
			stopProcessGroup(cmd)

			err = errors.Join(ctx.Err(), err)
		}

		detail := strings.TrimSpace(stdout.String() + "\n" + stderr.String())
		if len(detail) > 8000 {
			detail = "…\n" + detail[len(detail)-8000:]
		}

		if detail != "" {
			return stdout.String(), errors.Errorf("%s %q: %w\n%s", spec.Name, spec.Args, err, detail)
		}

		return stdout.String(), errors.Wrapf(err, "%s %q", spec.Name, spec.Args)
	}

	return stdout.String(), nil
}

func Lookup(name, pathList string) (string, error) {
	if filepath.IsAbs(name) {
		return name, nil
	}

	for dir := range strings.SplitSeq(pathList, ":") {
		path := filepath.Join(dir, name)

		info, err := os.Stat(path)
		if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
			return path, nil
		}
	}

	return "", errors.Wrapf(exec.ErrNotFound, "%s", name)
}

func ExitedWith(err error, status int) bool {
	var exit *exec.ExitError

	return errors.As(err, &exit) && exit.ExitCode() == status
}

func Download(ctx context.Context, run Runner, url, path string) error {
	args := []string{"-q", "-fsSL", "--proto", "=https", "--proto-redir", "=https",
		"--connect-timeout", "15", "--max-time", "180", "--output", path, url}
	_, err := run(ctx, Spec{Name: "curl", Args: args, Timeout: DownloadTimeout})

	return err
}
