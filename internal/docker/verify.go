package docker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/command"
	"github.com/soadmized/vpsetuper/internal/host"
)

func dockerCommand(config, socket string, args ...string) command.Spec {
	return command.Spec{
		Name: "/usr/bin/docker",
		Args: append([]string{"--config", config, "--host", "unix://" + socket}, args...),
	}
}

func (i *Installer) reportDockerReplacement(ctx context.Context, plan dockerPlan, config string) error {
	_, _ = fmt.Fprintf(i.log, "Docker packages to install: %s\n", strings.Join(plan.Target, ", "))
	for _, name := range plan.Remove {
		_, _ = fmt.Fprintf(i.log, "Remove %s %s\n", name, plan.Previous[name])
	}

	if len(plan.Remove) == 0 {
		return nil
	}

	_, _ = fmt.Fprintln(i.log, "Docker may stop serving containers during package replacement.")

	_, err := os.Stat(plan.Socket)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}

		return errors.Wrap(err, "inspect local docker socket")
	}

	path, err := command.Lookup("docker", command.SystemPath)
	if errors.Is(err, exec.ErrNotFound) {
		return nil
	}

	if err != nil {
		return errors.Wrap(err, "locate the installed docker executable")
	}

	spec := dockerCommand(config, plan.Socket, "ps", "--format", "{{.ID}} {{.Names}}")
	spec.Name = path

	out, err := i.run(ctx, spec)
	if err != nil {
		return errors.Wrap(err, "cannot inspect containers on the local docker socket")
	}

	if strings.TrimSpace(out) != "" {
		_, _ = fmt.Fprintln(i.log, "Running containers:")
		_, _ = fmt.Fprint(i.log, out)
	} else {
		_, _ = fmt.Fprintln(i.log, "No running containers.")
	}

	return nil
}

func (i *Installer) verifyDocker(ctx context.Context, plan dockerPlan, config string) error {
	err := i.verifyDockerPackages(ctx, plan)
	if err != nil {
		return err
	}

	err = host.EnableService(ctx, i.run, dockerService)
	if err != nil {
		return errors.Wrap(err, "start and enable docker")
	}

	out, err := i.run(ctx, dockerCommand(config, plan.Socket, "version", "--format", "{{.Client.Version}} / {{.Server.Version}}"))
	if err != nil {
		return err
	}

	_, _ = fmt.Fprintf(i.log, "Docker client / server: %s\n", strings.TrimSpace(out))

	return i.verifyDockerCompose(ctx, config, plan.Socket)
}

func (i *Installer) verifyDockerPackages(ctx context.Context, plan dockerPlan) error {
	installed, err := i.packages.Installed(ctx)
	if err != nil {
		return errors.Wrap(err, "list installed packages for docker verification")
	}

	for _, target := range plan.Target {
		name, version, _ := strings.Cut(target, "=")
		if installed[name] != version && installed[name+":"+i.distro.Arch] != version {
			return errors.Errorf("could not verify installed docker package %s", target)
		}
	}

	err = i.requireOwner(ctx, "/usr/bin/docker", pkgDockerCECLI)
	if err != nil {
		return err
	}

	return nil
}

func (i *Installer) verifyDockerCompose(ctx context.Context, config, socket string) error {
	out, err := i.run(ctx, dockerCommand(config, socket, "info", "--format", "{{json .ClientInfo.Plugins}}"))
	if err != nil {
		return err
	}

	var plugins []struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}

	err = json.Unmarshal([]byte(out), &plugins)
	if err != nil {
		return errors.Wrap(err, "cannot read docker cli plugins")
	}

	for _, plugin := range plugins {
		if plugin.Name != "compose" {
			continue
		}

		err := i.requireOwner(ctx, plugin.Path, pkgDockerComposePlugin)
		if err != nil {
			return err
		}

		out, err := i.run(ctx, dockerCommand(config, socket, "compose", "version"))
		if err != nil {
			return err
		}

		_, _ = fmt.Fprintln(i.log, strings.TrimSpace(out))

		return nil
	}

	return errors.New("docker cli did not discover the installed compose plugin")
}

func (i *Installer) requireOwner(ctx context.Context, path, expected string) error {
	owner, err := i.packages.Owner(ctx, path)
	if err != nil {
		return errors.Wrap(err, "verify package ownership of the docker executable")
	}

	if owner != expected {
		return errors.Errorf("%s belongs to %q; expected package %s", path, owner, expected)
	}

	return i.checkManagedPath(ctx, path)
}
