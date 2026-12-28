package docker

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/apt"
	"github.com/soadmized/vpsetuper/internal/command"
	"github.com/soadmized/vpsetuper/internal/fileutil"
)

func managedDocker(name string) bool {
	return slices.Contains(dockerTargets(), name) || slices.Contains(dockerConflicts(), name)
}

func (i *Installer) checkDocker(ctx context.Context, installed apt.Packages) error {
	err := i.checkDockerPackages(installed)
	if err != nil {
		return err
	}

	err = i.checkUnmanagedDocker()
	if err != nil {
		return err
	}

	err = i.checkDockerComponents(ctx)
	if err != nil {
		return err
	}

	err = i.checkDockerUnits(ctx)
	if err != nil {
		return err
	}

	return i.checkContainerd(ctx)
}

func (i *Installer) checkDockerPackages(installed apt.Packages) error {
	if installed["docker-desktop"] != "" {
		return errors.New("docker desktop requires migration before apt docker engine can be installed")
	}

	for name := range installed {
		if managedDocker(apt.PackageName(name)) && name != apt.PackageName(name) && name != apt.PackageName(name)+":"+i.distro.Arch {
			return errors.Errorf("docker package %s is installed for a foreign architecture", name)
		}
	}

	return nil
}

func (i *Installer) unmanagedDockerPaths() ([]string, error) {
	paths := []string{"/var/lib/snapd/sequence/docker.json", "/snap/docker/current", "/etc/systemd/user/docker.service"}

	for _, pattern := range []string{
		"/run/user/*/docker.sock", "/run/user/*/docker.pid",
		"/home/*/.config/systemd/user/docker.service", "/home/*/.docker/desktop/docker.sock",
	} {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			return nil, errors.Wrapf(err, "find docker paths matching %s", pattern)
		}

		paths = append(paths, matches...)
	}

	for _, home := range []string{"/root", i.home} {
		if home == "" {
			continue
		}

		for _, name := range []string{
			".config/systemd/user/docker.service", ".docker/desktop/docker.sock", ".docker/cli-plugins/docker-compose",
		} {
			paths = append(paths, filepath.Join(home, name))
		}

		for _, dir := range []string{"bin", ".local/bin"} {
			for _, name := range []string{"docker", dockerDaemon, "docker-compose", "dockerd-rootless.sh"} {
				paths = append(paths, filepath.Join(home, dir, name))
			}
		}
	}

	return paths, nil
}

func (i *Installer) checkUnmanagedDocker() error {
	paths, err := i.unmanagedDockerPaths()
	if err != nil {
		return err
	}

	for _, path := range paths {
		_, err := os.Lstat(path)
		if err == nil {
			return errors.Errorf("non-apt docker installation or plugin found at %s", path)
		} else if !errors.Is(err, os.ErrNotExist) {
			return errors.Wrapf(err, "inspect docker path %s", path)
		}
	}

	return nil
}

func (i *Installer) checkDockerComponents(ctx context.Context) error {
	for _, dir := range []string{"/usr/local/bin", "/usr/local/sbin", "/usr/bin", "/usr/sbin", "/snap/bin"} {
		for _, name := range []string{"docker", dockerDaemon, "docker-compose", "ctr", "containerd", "runc"} {
			err := i.checkManagedPath(ctx, filepath.Join(dir, name))
			if err != nil {
				return err
			}
		}
	}

	for _, dir := range []string{
		"/usr/local/lib/docker/cli-plugins", "/usr/local/libexec/docker/cli-plugins",
		"/usr/lib/docker/cli-plugins", "/usr/libexec/docker/cli-plugins",
	} {
		err := i.checkManagedPath(ctx, filepath.Join(dir, "docker-compose"))
		if err != nil {
			return err
		}
	}

	return nil
}

func (i *Installer) checkDockerUnits(ctx context.Context) error {
	for _, unit := range []string{dockerService, dockerSocketUnit, "containerd.service"} {
		out, err := i.run(ctx, command.Spec{Name: systemctl, Args: []string{systemctlShow, "-p", "LoadState", "-p", "FragmentPath", unit}})
		if err != nil {
			return err
		}

		for line := range strings.SplitSeq(out, "\n") {
			if line == "LoadState=masked" {
				return errors.Errorf("%s is masked", unit)
			}

			if path := strings.TrimPrefix(line, "FragmentPath="); path != line && path != "" {
				err := i.checkManagedPath(ctx, path)
				if err != nil {
					return errors.Wrapf(err, "%s", unit)
				}
			}
		}
	}

	return nil
}

func (i *Installer) checkManagedPath(ctx context.Context, path string) error {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return errors.Wrapf(err, "inspect docker component %s", path)
	}

	owner, err := i.packages.Owner(ctx, path)
	if err != nil {
		return errors.Wrap(err, "identify docker component package")
	}

	if !managedDocker(owner) {
		return errors.Errorf("non-apt or unsupported docker component at %s", path)
	}

	return i.checkDockerSymlink(ctx, path, owner)
}

func (i *Installer) checkDockerSymlink(ctx context.Context, path, owner string) error {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return errors.Wrapf(err, "resolve docker component %s", path)
	}

	resolvedOwner, err := i.packages.Owner(ctx, resolved)
	if err != nil {
		return errors.Wrap(err, "identify package owning the resolved docker component")
	}

	if !managedDocker(resolvedOwner) && (owner != pkgPodmanDocker || resolvedOwner != "podman") {
		return errors.Errorf("%s points to unmanaged component %s", path, resolved)
	}

	info, err := os.Stat(resolved)
	if err != nil {
		return errors.Wrapf(err, "inspect resolved docker component %s", resolved)
	}

	if !fileutil.OwnedFile(info, 0) {
		return errors.Errorf("unsafe docker component at %s", resolved)
	}

	return nil
}

func (i *Installer) checkContainerd(ctx context.Context) error {
	err := i.checkContainerServices(ctx)
	if err != nil {
		return err
	}

	out, err := i.run(ctx, command.Spec{
		Name: systemctl, Args: []string{systemctlShow, "--property=MainPID", "--property=LoadState", "containerd.service"},
	})
	if err != nil {
		return errors.Wrap(err, "identify the running containerd process")
	}

	pid, err := containerdPID(out)
	if err != nil {
		return err
	}

	sockets, err := containerdSockets(pid)
	if err != nil {
		return err
	}

	if pid == 0 && len(sockets) == 0 {
		return nil
	}

	return i.checkContainerdNamespaces(ctx, sockets)
}

func (i *Installer) checkContainerdNamespaces(ctx context.Context, sockets []string) error {
	var probeErr error

	verified := false

	for _, socket := range sockets {
		out, err := i.run(ctx, command.Spec{
			Name: "ctr", Args: []string{"--address", socket, "namespaces", "list", "--quiet"},
			Timeout: 4 * time.Second,
		})
		if err != nil {
			probeErr = errors.Join(probeErr, err)

			continue
		}

		verified = true

		for namespace := range strings.FieldsSeq(out) {
			if namespace != "moby" && namespace != "plugins.moby" {
				return errors.Errorf("containerd on %s has a non-docker namespace %q", socket, namespace)
			}
		}
	}

	if !verified {
		return errors.Join(errors.New("cannot verify who uses containerd through its listening sockets"), probeErr)
	}

	return nil
}

func containerdPID(properties string) (int, error) {
	var value string

	for line := range strings.SplitSeq(properties, "\n") {
		if line == "LoadState="+unitNotFound {
			return 0, nil
		}

		if pid, ok := strings.CutPrefix(line, "MainPID="); ok {
			value = pid
		}
	}

	pid, err := strconv.Atoi(value)
	if err != nil || pid < 0 {
		return 0, errors.Errorf("unexpected containerd.service MainPID %q", value)
	}

	return pid, nil
}

func containerdSockets(pid int) ([]string, error) {
	if pid == 0 {
		const socket = "/run/containerd/containerd.sock"

		_, err := os.Stat(socket)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, nil
			}

			return nil, errors.Wrap(err, "inspect the default containerd socket")
		}

		return []string{socket}, nil
	}

	// Match sockets actually owned by the daemon. This covers command-line
	// overrides, imported configuration and systemd drop-ins.
	process := filepath.Join("/proc", strconv.Itoa(pid))
	fdDir := filepath.Join(process, "fd")

	fds, err := os.ReadDir(fdDir)
	if err != nil {
		return nil, errors.Wrap(err, "list containerd process file descriptors")
	}

	inodes := make(map[string]bool)

	for _, fd := range fds {
		target, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}

		if err != nil {
			return nil, errors.Wrap(err, "inspect containerd process file descriptor")
		}

		if inode, ok := strings.CutPrefix(target, "socket:["); ok {
			inodes[strings.TrimSuffix(inode, "]")] = true
		}
	}

	table, err := os.ReadFile(filepath.Join(process, "net", "unix"))
	if err != nil {
		return nil, errors.Wrap(err, "read containerd Unix socket table")
	}

	return listeningUnixSockets(string(table), inodes), nil
}

func listeningUnixSockets(table string, inodes map[string]bool) []string {
	var sockets []string

	for line := range strings.SplitSeq(table, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 8 || fields[3] != "00010000" || fields[4] != "0001" || !inodes[fields[6]] {
			continue
		}

		_, path, _ := strings.Cut(line, " "+fields[6]+" ")
		if filepath.IsAbs(path) {
			sockets = append(sockets, path)
		}
	}

	return sockets
}

func (i *Installer) checkContainerServices(ctx context.Context) error {
	units, err := i.run(ctx, command.Spec{
		Name: systemctl,
		Args: []string{"list-units", "--type=service", "--state=running", "--no-legend", "--plain", "--no-pager"},
	})
	if err != nil {
		return err
	}

	for _, name := range []string{"kubelet.service", "k3s.service", "k3s-agent.service", "rke2-server.service",
		"rke2-agent.service", "cri-docker.service", "cri-dockerd.service", "snap.microk8s.daemon-containerd.service"} {
		for line := range strings.SplitSeq(units, "\n") {
			if fields := strings.Fields(line); len(fields) > 0 && fields[0] == name {
				return errors.Errorf("containerd or docker may be used by %s", name)
			}
		}
	}

	return nil
}
