package setup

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
)

const (
	commandTimeout  = 30 * time.Second
	serviceTimeout  = 2 * time.Minute
	downloadTimeout = 5 * time.Minute
	packageTimeout  = 15 * time.Minute

	systemPath = "/usr/sbin:/usr/bin:/sbin:/bin"
)

type command struct {
	name    string
	args    []string
	timeout time.Duration
	user    *account
	stdin   io.Reader
	files   []*os.File
	dir     string
	env     []string
}

type runner func(context.Context, command) (string, error)

func systemRun(ctx context.Context, spec command) (string, error) {
	path, err := executable(spec.name, systemPath)
	if err != nil {
		return "", err
	}

	timeout := spec.timeout
	if timeout == 0 {
		timeout = commandTimeout
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, path, spec.args...)

	cmd.Stdin = spec.stdin
	cmd.ExtraFiles = spec.files
	cmd.Dir = "/"

	if spec.dir != "" {
		cmd.Dir = spec.dir
	}

	home, username := "/root", "root"
	if spec.user != nil {
		home, username = spec.user.Home, spec.user.Name
	}

	cmd.Env = append([]string{
		"PATH=" + systemPath, "LC_ALL=C", "HOME=" + home, "USER=" + username, "LOGNAME=" + username,
		"DEBIAN_FRONTEND=noninteractive", "SYSTEMD_COLORS=0", "GIT_TERMINAL_PROMPT=0",
	}, spec.env...)

	configureProcess(cmd, spec.user)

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
			return stdout.String(), errors.Errorf("%s %q: %w\n%s", spec.name, spec.args, err, detail)
		}

		return stdout.String(), errors.Wrapf(err, "%s %q", spec.name, spec.args)
	}
	return stdout.String(), nil
}

func executable(name, pathList string) (string, error) {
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

func exitedWith(err error, status int) bool {
	var exit *exec.ExitError

	return errors.As(err, &exit) && exit.ExitCode() == status
}
