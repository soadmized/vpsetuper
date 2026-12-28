package docker

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/apt"
	"github.com/soadmized/vpsetuper/internal/command"
	"github.com/soadmized/vpsetuper/internal/fileutil"
	"github.com/soadmized/vpsetuper/internal/host"
)

const (
	dockerStateDir = host.StateDirectory
	dockerCacheDir = "/var/cache/vpsetuper"
	dockerArchives = dockerCacheDir + "/archives"
	dockerJournal  = dockerStateDir + "/docker-replacement.json"

	systemctl = "systemctl"
)

type Installer struct {
	run      command.Runner
	packages *apt.Manager
	distro   host.Distribution
	home     string
	log      io.Writer
}

func NewInstaller(run command.Runner, packages *apt.Manager, distro host.Distribution, home string, log io.Writer) *Installer {
	return &Installer{run: run, packages: packages, distro: distro, home: home, log: log}
}

func (i *Installer) Check(ctx context.Context, installed apt.Packages) error {
	err := i.checkDocker(ctx, installed)
	if err != nil {
		return err
	}

	_, err = i.localDockerSocket(ctx)
	if err != nil {
		return err
	}

	_, err = i.existingDockerSource(ctx)

	return err
}

func (i *Installer) Replace(ctx context.Context) error {
	plan, err := i.prepareDockerPlan(ctx)
	if err != nil {
		return err
	}

	return i.replace(ctx, plan)
}

func (i *Installer) Recover(ctx context.Context) (bool, error) {
	plan, err := readDockerPlan(dockerJournal, dockerArchives)
	if err != nil || !plan.resuming() {
		return false, err
	}

	_, _ = fmt.Fprintf(i.log, "Resuming Docker replacement from stage %s.\n", plan.Stage)

	err = i.recoverPlan(ctx, plan)
	if err != nil {
		return true, err
	}

	_, _ = fmt.Fprintln(i.log, "Docker replacement recovery complete.")

	return true, nil
}

func (i *Installer) recoverPlan(ctx context.Context, plan dockerPlan) error {
	err := i.checkRecoveryState(ctx, plan)
	if err != nil {
		return err
	}

	if plan.Socket == "" {
		plan.Socket, err = i.localDockerSocket(ctx)
		if err != nil {
			return err
		}
	}

	err = i.replace(ctx, plan)
	if err != nil {
		return err
	}

	return errors.Wrap(i.packages.VerifyPreserved(ctx), "verify package versions after docker recovery")
}

func (i *Installer) checkRecoveryState(ctx context.Context, plan dockerPlan) error {
	err := i.packages.CheckState(ctx, i.log)
	if err != nil {
		return errors.Wrap(err, "check package manager state before docker recovery")
	}

	installed, err := i.packages.Installed(ctx)
	if err != nil {
		return errors.Wrap(err, "list installed packages before docker recovery")
	}

	// The journal already bounds dependency changes approved on the first run.
	i.packages.Protect(installed, "cron", "make")

	remaining, err := i.pendingRemovals(plan, installed)
	if err != nil {
		return err
	}

	if len(remaining) != 0 {
		return i.checkDocker(ctx, installed)
	}

	return i.checkUnmanagedDocker()
}

func (i *Installer) replace(ctx context.Context, plan dockerPlan) error {
	status, remaining, err := i.readReplacementState(ctx, plan)
	if err != nil {
		return err
	}

	prepared, err := i.prepareDockerPackages(ctx, plan, status, remaining)
	if err != nil {
		return err
	}

	if plan.Prepared == nil {
		plan.Prepared = prepared
	}

	clientConfig, err := os.MkdirTemp("/tmp", "vpsetuper-docker-")
	if err != nil {
		return errors.Wrap(err, "create temporary docker client configuration directory")
	}

	defer func() { _ = os.RemoveAll(clientConfig) }()

	err = i.recordPreparedReplacement(ctx, plan, clientConfig)
	if err != nil {
		return err
	}

	err = i.applyDockerPackages(ctx, plan, status, remaining)
	if err != nil {
		i.reportDockerFailure(ctx, plan)

		return err
	}

	err = i.verifyDocker(ctx, plan, clientConfig)
	if err != nil {
		i.reportDockerFailure(ctx, plan)

		return err
	}

	return saveDockerPlan(plan, stageVerified)
}

func (plan dockerPlan) resuming() bool {
	return plan.Stage != "" && plan.Stage != stageVerified
}

func (i *Installer) readReplacementState(ctx context.Context, plan dockerPlan) ([]byte, apt.Packages, error) {
	installed, err := i.packages.Installed(ctx)
	if err != nil {
		return nil, nil, errors.Wrap(err, "read installed packages before docker replacement")
	}

	remaining, err := i.pendingRemovals(plan, installed)
	if err != nil {
		return nil, nil, err
	}

	status, err := os.ReadFile(apt.StatusPath)

	return status, remaining, errors.Wrap(err, "read dpkg status for docker replacement")
}

func (i *Installer) recordPreparedReplacement(ctx context.Context, plan dockerPlan, clientConfig string) error {
	if plan.resuming() {
		return nil
	}

	err := i.reportDockerReplacement(ctx, plan, clientConfig)
	if err != nil {
		return err
	}

	return saveDockerPlan(plan, stagePrepared)
}

func (i *Installer) prepareDockerPlan(ctx context.Context) (dockerPlan, error) {
	installed, err := i.packages.Installed(ctx)
	if err != nil {
		return dockerPlan{}, errors.Wrap(err, "list packages before replacing docker")
	}

	err = i.checkDocker(ctx, installed)
	if err != nil {
		return dockerPlan{}, err
	}

	socket, err := i.localDockerSocket(ctx)
	if err != nil {
		return dockerPlan{}, err
	}

	err = i.dockerRepository(ctx)
	if err != nil {
		return dockerPlan{}, err
	}

	plan, err := i.planDocker(ctx, installed)
	if err != nil {
		return plan, err
	}

	for _, dir := range []struct {
		path string
		mode os.FileMode
	}{{dockerStateDir, 0700}, {dockerCacheDir, 0755}, {dockerArchives, 0755}} {
		err := fileutil.RootDirectory(dir.path, dir.mode)
		if err != nil {
			return plan, errors.Wrap(err, "prepare docker package cache and state directories")
		}
	}

	plan.Socket = socket

	return plan, nil
}

func (i *Installer) reportDockerFailure(ctx context.Context, plan dockerPlan) {
	_, _ = fmt.Fprintf(i.log, "Replacement state: %s. Cached packages: %s.\n", plan.journal, plan.Archives)

	inspect, cancel := context.WithTimeout(context.WithoutCancel(ctx), command.DefaultTimeout)
	defer cancel()

	audit, auditErr := i.packages.Audit(inspect)
	if auditErr != nil {
		_, _ = fmt.Fprintln(i.log, auditErr)
	} else if strings.TrimSpace(audit) != "" {
		_, _ = fmt.Fprintln(i.log, audit)
		_, _ = fmt.Fprintln(i.log, "Review pending packages, then run sudo dpkg --configure -a before retrying.")
	}

	status, _ := i.run(inspect, command.Spec{Name: systemctl, Args: []string{"is-active", dockerService}})
	if status != "" {
		_, _ = fmt.Fprintln(i.log, "Docker service state:", strings.TrimSpace(status))
	}

	const inspectCommand = "sudo apt-get -s --no-install-recommends -o Dir::Cache::archives=%s install %s"

	_, _ = fmt.Fprintf(i.log, "To inspect the remaining package installation: "+inspectCommand+"\n",
		plan.Archives, strings.Join(plan.Target, " "))
	_, _ = fmt.Fprintln(i.log, "After resolving the reported package or service error, rerun vpsetuper with the same hostname.")
}
