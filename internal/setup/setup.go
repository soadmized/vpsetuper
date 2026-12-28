package setup

import (
	"context"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/account"
	"github.com/soadmized/vpsetuper/internal/apt"
	"github.com/soadmized/vpsetuper/internal/command"
	"github.com/soadmized/vpsetuper/internal/docker"
	"github.com/soadmized/vpsetuper/internal/host"
	"github.com/soadmized/vpsetuper/internal/hostname"
	"github.com/soadmized/vpsetuper/internal/zsh"
)

func Run(ctx context.Context, username string, stdin *os.File, log io.Writer) error {
	if runtime.GOOS != "linux" {
		return errors.New("vpsetuper requires linux")
	}

	if os.Geteuid() != 0 {
		return errors.New("run vpsetuper as root or through sudo")
	}

	distro, err := host.Detect(ctx, command.Run)
	if err != nil {
		return errors.Wrap(err, "host checks")
	}

	lock, err := host.Lock("/run/vpsetuper.lock")
	if err != nil {
		return errors.Wrap(err, "host lock")
	}

	defer func() { _ = lock.Close() }()

	manager := apt.New(command.Run, distro.Arch)
	recovery := docker.NewInstaller(command.Run, manager, distro, "", log)

	recovered, err := recovery.Recover(ctx)
	if err != nil || recovered {
		return errors.Wrap(err, "resume docker replacement")
	}

	target, err := account.Resolve(username)
	if err != nil {
		return errors.Wrap(err, "resolve target account")
	}

	name, err := hostname.Read(ctx, stdin, log)
	if err != nil {
		return errors.Wrap(err, "hostname input")
	}

	engine := docker.NewInstaller(command.Run, manager, distro, target.Home, log)

	return apply(ctx, manager, engine, target, name, log)
}

func apply(ctx context.Context, manager *apt.Manager, engine *docker.Installer, target account.Account, name string, log io.Writer) error {
	var hostnameChange hostname.Change

	steps := []struct {
		name string
		run  func() error
	}{
		{"Check package state and existing Docker installation", func() error { return checkExisting(ctx, manager, engine, log) }},
		{"Check Bash and Oh My Zsh configuration paths", func() error { return zsh.Check(ctx, target, log) }},
		{"Prepare the hostname configuration", func() error {
			change, err := hostname.Prepare(ctx, command.Run, name)
			if err != nil {
				return errors.Wrap(err, "prepare hostname files")
			}

			hostnameChange = change

			return nil
		}},
		{"Install prerequisites", func() error { return installPrerequisites(ctx, manager) }},
		{"Set hostname", func() error { return hostnameChange.Apply(ctx, command.Run) }},
		{"Configure Bash and Oh My Zsh", func() error { return zsh.Configure(ctx, target, log) }},
		{"Ensure Cron and Make are available", func() error { return host.EnsureTools(ctx, command.Run, manager) }},
		{"Replace Docker Engine and Compose", func() error { return engine.Replace(ctx) }},
		{"Verify package versions", func() error { return manager.VerifyPreserved(ctx) }},
	}

	for _, step := range steps {
		err := ctx.Err()
		if err != nil {
			return errors.Wrap(err, "configure host")
		}

		_, _ = fmt.Fprintln(log, step.name)

		err = step.run()
		if err != nil {
			return errors.Wrap(err, strings.ToLower(step.name))
		}
	}

	_, _ = fmt.Fprintf(log, "Setup complete. Hostname: %s. Oh My Zsh account: %s.\n", name, target.Name)
	_, _ = fmt.Fprintln(log, "Run zsh as that account to start using the configured prompt.")

	return nil
}

func checkExisting(ctx context.Context, manager *apt.Manager, engine *docker.Installer, log io.Writer) error {
	err := manager.CheckState(ctx, log)
	if err != nil {
		return errors.Wrap(err, "check package manager state")
	}

	installed, err := manager.Installed(ctx)
	if err != nil {
		return errors.Wrap(err, "list installed packages")
	}

	err = host.ProtectTools(ctx, manager, installed)
	if err != nil {
		return errors.Wrap(err, "identify existing cron and make packages")
	}

	return errors.Wrap(engine.Check(ctx, installed), "inspect docker installation")
}

func installPrerequisites(ctx context.Context, manager *apt.Manager) error {
	installed, err := manager.Installed(ctx)
	if err != nil {
		return errors.Wrap(err, "list installed packages")
	}

	var missing []string

	for _, name := range []string{"ca-certificates", "curl", "git", "zsh"} {
		if installed[name] == "" {
			missing = append(missing, name)
		}
	}

	if len(missing) != 0 {
		err := manager.Update(ctx)
		if err != nil {
			return errors.Wrap(err, "update package indexes")
		}
	}

	return errors.Wrap(manager.InstallMissing(ctx, missing), "install missing prerequisites")
}
