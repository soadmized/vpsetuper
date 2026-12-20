package setup

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/cockroachdb/errors"
)

const (
	dockerStateDir = "/var/lib/vpsetuper"
	dockerCacheDir = "/var/cache/vpsetuper"
	dockerArchives = dockerCacheDir + "/archives"
	dockerJournal  = dockerStateDir + "/docker-replacement.json"

	pkgDockerCE               = "docker-ce"
	pkgDockerCECLI            = "docker-ce-cli"
	pkgContainerdIO           = "containerd.io"
	pkgDockerBuildxPlugin     = "docker-buildx-plugin"
	pkgDockerComposePlugin    = "docker-compose-plugin"
	pkgDockerIO               = "docker.io"
	pkgDockerCompose          = "docker-compose"
	pkgDockerComposeV2        = "docker-compose-v2"
	pkgDockerDoc              = "docker-doc"
	pkgDockerBuildx           = "docker-buildx"
	pkgPodmanDocker           = "podman-docker"
	pkgContainerd             = "containerd"
	pkgRunc                   = "runc"
	pkgDockerCERootlessExtras = "docker-ce-rootless-extras"
)

var dockerTargets = []string{
	pkgDockerCE, pkgDockerCECLI, pkgContainerdIO, pkgDockerBuildxPlugin, pkgDockerComposePlugin,
}

var dockerConflicts = []string{
	pkgDockerIO, pkgDockerCompose, pkgDockerComposeV2, pkgDockerDoc, pkgDockerBuildx,
	pkgPodmanDocker, pkgContainerd, pkgRunc, pkgDockerCERootlessExtras,
}

type dockerPlan struct {
	Previous packages `json:"previous_packages"`
	Target   []string `json:"target_packages"`
	Remove   []string `json:"remove_packages"`
	Archives string   `json:"archives"`
	Stage    string   `json:"stage"`
	journal  string
}

func managedDocker(name string) bool {
	return slices.Contains(dockerTargets, name) || slices.Contains(dockerConflicts, name)
}

func (s *setup) checkDocker(ctx context.Context, installed packages) error {
	if installed["docker-desktop"] != "" {
		return errors.New("docker desktop requires migration before apt docker engine can be installed")
	}

	for name := range installed {
		if managedDocker(packageName(name)) && name != packageName(name) && name != packageName(name)+":"+s.os.arch {
			return errors.Errorf("docker package %s is installed for a foreign architecture", name)
		}
	}

	paths := []string{"/var/lib/snapd/sequence/docker.json", "/snap/docker/current"}
	paths = append(paths, "/etc/systemd/user/docker.service")

	for _, pattern := range []string{
		"/run/user/*/docker.sock", "/run/user/*/docker.pid",
		"/home/*/.config/systemd/user/docker.service", "/home/*/.docker/desktop/docker.sock",
	} {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			return err
		}
		paths = append(paths, matches...)
	}
	for _, home := range []string{"/root", s.user.Home} {
		for _, name := range []string{".config/systemd/user/docker.service", ".docker/desktop/docker.sock", ".docker/cli-plugins/docker-compose"} {
			paths = append(paths, filepath.Join(home, name))
		}
		for _, dir := range []string{"bin", ".local/bin"} {
			for _, name := range []string{"docker", "dockerd", "docker-compose", "dockerd-rootless.sh"} {
				paths = append(paths, filepath.Join(home, dir, name))
			}
		}
	}
	for _, path := range paths {
		if _, err := os.Lstat(path); err == nil {
			return errors.Errorf("non-apt docker installation or plugin found at %s", path)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}

	for _, dir := range []string{"/usr/local/bin", "/usr/local/sbin", "/usr/bin", "/usr/sbin", "/snap/bin"} {
		for _, name := range []string{"docker", "dockerd", "docker-compose", "ctr", "containerd", "runc"} {
			if err := s.checkManagedPath(ctx, filepath.Join(dir, name)); err != nil {
				return err
			}
		}
	}
	for _, dir := range []string{
		"/usr/local/lib/docker/cli-plugins", "/usr/local/libexec/docker/cli-plugins",
		"/usr/lib/docker/cli-plugins", "/usr/libexec/docker/cli-plugins",
	} {
		if err := s.checkManagedPath(ctx, filepath.Join(dir, "docker-compose")); err != nil {
			return err
		}
	}
	for _, unit := range []string{"docker.service", "docker.socket", "containerd.service"} {
		out, err := s.run(ctx, command{name: "systemctl", args: []string{"show", "-p", "LoadState", "-p", "FragmentPath", unit}})
		if err != nil {
			return err
		}
		for line := range strings.SplitSeq(out, "\n") {
			if line == "LoadState=masked" {
				return errors.Errorf("%s is masked", unit)
			}
			if path := strings.TrimPrefix(line, "FragmentPath="); path != line && path != "" {
				if err := s.checkManagedPath(ctx, path); err != nil {
					return errors.Wrapf(err, "%s", unit)
				}
			}
		}
	}
	return s.checkContainerd(ctx)
}

func (s *setup) checkManagedPath(ctx context.Context, path string) error {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	owner, err := s.owner(ctx, path)
	if err != nil {
		return err
	}
	if !managedDocker(owner) {
		return errors.Errorf("non-apt or unsupported docker component at %s", path)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	resolvedOwner, err := s.owner(ctx, resolved)
	if err != nil {
		return err
	}
	if !managedDocker(resolvedOwner) && (owner != pkgPodmanDocker || resolvedOwner != "podman") {
		return errors.Errorf("%s points to unmanaged component %s", path, resolved)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return err
	}
	if !ownedFile(info, 0) {
		return errors.Errorf("unsafe docker component at %s", resolved)
	}
	return nil
}

func (s *setup) checkContainerd(ctx context.Context) error {
	units, err := s.run(ctx, command{name: "systemctl", args: []string{
		"list-units", "--type=service", "--state=running", "--no-legend", "--plain", "--no-pager",
	}})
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
	const socket = "/run/containerd/containerd.sock"
	if _, err := os.Stat(socket); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	out, err := s.run(ctx, command{name: "ctr", args: []string{"--address", socket, "namespaces", "list", "--quiet"}})
	if err != nil {
		return errors.Wrap(err, "cannot verify who uses containerd")
	}
	for _, namespace := range strings.Fields(out) {
		if namespace != "moby" && namespace != "plugins.moby" {
			return errors.Errorf("containerd has a non-docker namespace %q", namespace)
		}
	}
	return nil
}

var aptVersion = regexp.MustCompile(`^[0-9][0-9a-zA-Z~+.:\-]*$`)

func (s *setup) newestDockerVersion(ctx context.Context, name string) (string, error) {
	out, err := s.run(ctx, command{name: "apt-cache", args: []string{"madison", name}})
	if err != nil {
		return "", err
	}
	var best string
	other := make(map[string]bool)
	for line := range strings.SplitSeq(out, "\n") {
		fields := strings.SplitN(line, "|", 3)
		if len(fields) != 3 {
			continue
		}
		version := strings.TrimSpace(fields[1])
		source := strings.Fields(fields[2])
		if !aptVersion.MatchString(version) || len(source) < 3 {
			continue
		}
		if strings.TrimRight(source[0], "/") != s.dockerURI() || source[1] != s.os.codename+"/stable" || source[2] != s.os.arch {
			other[version] = true
			continue
		}
		if best == "" {
			best = version
			continue
		}
		greater, err := s.versionGreater(ctx, version, best)
		if err != nil {
			return "", err
		}
		if greater {
			best = version
		}
	}
	if best == "" {
		return "", errors.Errorf("no stable docker version of %s is available for %s/%s", name, s.os.codename, s.os.arch)
	}
	if other[best] {
		return "", errors.Errorf("version %s of %s is also listed by another apt source", best, name)
	}
	return best, nil
}

func (s *setup) versionGreater(ctx context.Context, left, right string) (bool, error) {
	_, err := s.run(ctx, command{name: "dpkg", args: []string{"--compare-versions", left, "gt", right}})
	if exitedWith(err, 1) {
		return false, nil
	}
	return err == nil, err
}

func (s *setup) planDocker(ctx context.Context, installed packages) (dockerPlan, error) {
	plan := dockerPlan{Previous: make(packages), Archives: dockerArchives, journal: dockerJournal}
	for name, version := range installed {
		if managedDocker(packageName(name)) {
			plan.Previous[name] = version
			plan.Remove = append(plan.Remove, name)
		}
	}
	slices.Sort(plan.Remove)
	held, err := s.run(ctx, command{name: "apt-mark", args: []string{"showhold"}})
	if err != nil {
		return plan, err
	}
	for _, name := range strings.Fields(held) {
		if managedDocker(packageName(name)) {
			return plan, errors.Errorf("docker package %s is held by apt", name)
		}
	}
	for _, name := range dockerTargets {
		version, err := s.newestDockerVersion(ctx, name)
		if err != nil {
			return plan, err
		}
		for _, key := range []string{name, name + ":" + s.os.arch} {
			if existing := plan.Previous[key]; existing != "" {
				newer, err := s.versionGreater(ctx, existing, version)
				if err != nil {
					return plan, err
				}
				if newer {
					return plan, errors.Errorf("installed %s %s is newer than stable %s; automatic downgrade may affect docker data", key, existing, version)
				}
			}
		}
		plan.Target = append(plan.Target, name+"="+version)
	}
	return plan, nil
}

func (s *setup) prepareDockerPackages(ctx context.Context, plan dockerPlan) (packages, error) {
	removals := make(map[string]bool)
	for _, name := range plan.Remove {
		removals[packageName(name)] = true
	}
	if len(plan.Remove) != 0 {
		if err := s.simulate(ctx, removals, append([]string{"remove"}, plan.Remove...)...); err != nil {
			return nil, err
		}
	}
	args := append([]string{"--no-install-recommends", "--reinstall", "install"}, plan.Target...)
	for _, name := range plan.Remove {
		if slices.Contains(dockerConflicts, packageName(name)) {
			args = append(args, name+"-")
		}
	}
	changes, err := s.packagePlan(ctx, removals, args...)
	if err != nil {
		return nil, err
	}
	if _, err := s.apt(ctx, append([]string{
		"-o", "Dir::Cache::archives=" + plan.Archives, "-y", "--download-only",
	}, args...)...); err != nil {
		return nil, err
	}
	for _, target := range plan.Target {
		name, version, _ := strings.Cut(target, "=")
		changes[name] = version
	}
	if err := s.verifyArchives(ctx, plan.Archives, changes); err != nil {
		return nil, err
	}
	return changes, nil
}

func (s *setup) verifyArchives(ctx context.Context, dir string, wanted packages) error {
	matches, err := filepath.Glob(filepath.Join(dir, "*.deb"))
	if err != nil {
		return err
	}
	available := make(map[string]bool)
	for _, path := range matches {
		out, err := s.run(ctx, command{name: "dpkg-deb", args: []string{
			"--showformat=${Package}\t${Version}\t${Architecture}\n", "--show", path,
		}})
		if err != nil {
			return err
		}
		fields := strings.Fields(out)
		if len(fields) != 3 {
			return errors.Errorf("unexpected package metadata in %s", path)
		}
		if fields[2] == s.os.arch || fields[2] == "all" {
			available[fields[0]+"="+fields[1]] = true
		}
		available[fields[0]+":"+fields[2]+"="+fields[1]] = true
	}
	for name, version := range wanted {
		if !available[name+"="+version] {
			return errors.Errorf("prepared apt cache in %s is missing %s=%s", dir, name, version)
		}
	}
	return nil
}

func (s *setup) replaceDocker(ctx context.Context) error {
	installed, err := s.installed(ctx)
	if err != nil {
		return err
	}
	if err := s.checkDocker(ctx, installed); err != nil {
		return err
	}
	if err := s.dockerRepository(ctx); err != nil {
		return err
	}
	plan, err := s.planDocker(ctx, installed)
	if err != nil {
		return err
	}
	for _, dir := range []struct {
		path string
		mode os.FileMode
	}{{dockerStateDir, 0700}, {dockerCacheDir, 0755}, {dockerArchives, 0755}} {
		if err := rootDirectory(dir.path, dir.mode); err != nil {
			return err
		}
	}
	changes, err := s.prepareDockerPackages(ctx, plan)
	if err != nil {
		return err
	}
	clientConfig, err := os.MkdirTemp("/tmp", "vpsetuper-docker-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(clientConfig) }()
	if err := s.reportDockerReplacement(ctx, plan, clientConfig); err != nil {
		return err
	}
	if err := saveDockerPlan(plan, "prepared"); err != nil {
		return err
	}
	if err := s.applyDockerPackages(ctx, plan, changes); err != nil {
		s.reportDockerFailure(ctx, plan)
		return err
	}
	if err := s.verifyDocker(ctx, plan, clientConfig); err != nil {
		s.reportDockerFailure(ctx, plan)
		return err
	}
	return saveDockerPlan(plan, "verified")
}

func saveDockerPlan(plan dockerPlan, stage string) error {
	plan.Stage = stage
	file, err := snapshot(plan.journal, uint32(os.Geteuid()))
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return err
	}
	return file.write(append(data, '\n'), 0600, false, nil)
}

func (s *setup) applyDockerPackages(ctx context.Context, plan dockerPlan, prepared packages) error {
	installed, err := s.installed(ctx)
	if err != nil {
		return err
	}
	previous := make(packages)
	for name, version := range installed {
		if managedDocker(packageName(name)) {
			previous[name] = version
		}
	}
	if !maps.Equal(previous, plan.Previous) {
		return errors.New("installed docker packages changed during preparation; rerun vpsetuper")
	}
	cache := []string{"-o", "Dir::Cache::archives=" + plan.Archives}
	if len(plan.Remove) != 0 {
		allow := make(map[string]bool)
		for _, name := range plan.Remove {
			allow[packageName(name)] = true
		}
		if err := s.simulate(ctx, allow, append([]string{"remove"}, plan.Remove...)...); err != nil {
			return err
		}
		if err := saveDockerPlan(plan, "removing"); err != nil {
			return err
		}
		args := append(append([]string{}, cache...), "-y", "remove")
		if _, err := s.apt(ctx, append(args, plan.Remove...)...); err != nil {
			return err
		}
	}
	args := append([]string{"--no-remove", "--no-install-recommends", "install"}, plan.Target...)
	changes, err := s.packagePlan(ctx, nil, args...)
	if err != nil {
		return err
	}
	for name, version := range changes {
		if prepared[name] != version && prepared[packageName(name)] != version {
			return errors.Errorf("apt now requires an unprepared package: %s=%s", name, version)
		}
	}
	if err := saveDockerPlan(plan, "installing"); err != nil {
		return err
	}
	args = append(append(cache, "-y", "--no-download"), args...)
	_, err = s.apt(ctx, args...)
	return err
}

func dockerCommand(config string, args ...string) command {
	return command{name: "/usr/bin/docker",
		args: append([]string{"--config", config, "--host", "unix:///var/run/docker.sock"}, args...),
	}
}

func (s *setup) reportDockerReplacement(ctx context.Context, plan dockerPlan, config string) error {
	_, _ = fmt.Fprintf(s.log, "Docker packages to install: %s\n", strings.Join(plan.Target, ", "))
	for _, name := range plan.Remove {
		_, _ = fmt.Fprintf(s.log, "Remove %s %s\n", name, plan.Previous[name])
	}
	if len(plan.Remove) == 0 {
		return nil
	}
	_, _ = fmt.Fprintln(s.log, "Docker may stop serving containers during package replacement.")
	if _, err := os.Stat("/var/run/docker.sock"); err == nil {
		path, lookupErr := executable("docker", systemPath)
		if lookupErr == nil {
			spec := dockerCommand(config, "ps", "--format", "{{.ID}} {{.Names}}")
			spec.name = path
			out, err := s.run(ctx, spec)
			if err != nil {
				return errors.Wrap(err, "cannot inspect containers on the local docker socket")
			}
			if strings.TrimSpace(out) != "" {
				_, _ = fmt.Fprintln(s.log, "Running containers:")
				_, _ = fmt.Fprint(s.log, out)
			} else {
				_, _ = fmt.Fprintln(s.log, "No running containers.")
			}
		} else if !errors.Is(lookupErr, exec.ErrNotFound) {
			return lookupErr
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s *setup) verifyDocker(ctx context.Context, plan dockerPlan, config string) error {
	installed, err := s.installed(ctx)
	if err != nil {
		return err
	}
	for _, target := range plan.Target {
		name, version, _ := strings.Cut(target, "=")
		if installed[name] != version && installed[name+":"+s.os.arch] != version {
			return errors.Errorf("could not verify installed docker package %s", target)
		}
	}
	if err := s.requireOwner(ctx, "/usr/bin/docker", pkgDockerCECLI); err != nil {
		return err
	}
	if err := s.enableService(ctx, "docker.service"); err != nil {
		return err
	}
	out, err := s.run(ctx, dockerCommand(config, "version", "--format", "{{.Client.Version}} / {{.Server.Version}}"))
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(s.log, "Docker client / server: %s\n", strings.TrimSpace(out))
	out, err = s.run(ctx, dockerCommand(config, "info", "--format", "{{json .ClientInfo.Plugins}}"))
	if err != nil {
		return err
	}
	var plugins []struct{ Name, Path string }
	if err := json.Unmarshal([]byte(out), &plugins); err != nil {
		return errors.Wrap(err, "cannot read docker cli plugins")
	}
	for _, plugin := range plugins {
		if plugin.Name != "compose" {
			continue
		}
		if err := s.requireOwner(ctx, plugin.Path, pkgDockerComposePlugin); err != nil {
			return err
		}
		out, err := s.run(ctx, dockerCommand(config, "compose", "version"))
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(s.log, strings.TrimSpace(out))
		return nil
	}
	return errors.New("docker cli did not discover the installed compose plugin")
}

func (s *setup) requireOwner(ctx context.Context, path, expected string) error {
	owner, err := s.owner(ctx, path)
	if err != nil {
		return err
	}
	if owner != expected {
		return errors.Errorf("%s belongs to %q; expected package %s", path, owner, expected)
	}
	return s.checkManagedPath(ctx, path)
}

func (s *setup) reportDockerFailure(ctx context.Context, plan dockerPlan) {
	_, _ = fmt.Fprintf(s.log, "Replacement state: %s. Cached packages: %s.\n", plan.journal, plan.Archives)
	inspect, cancel := context.WithTimeout(context.WithoutCancel(ctx), commandTimeout)
	defer cancel()
	audit, auditErr := s.run(inspect, command{name: "dpkg", args: []string{"--audit"}})
	if auditErr != nil {
		_, _ = fmt.Fprintln(s.log, auditErr)
	} else if strings.TrimSpace(audit) != "" {
		_, _ = fmt.Fprintln(s.log, audit)
		_, _ = fmt.Fprintln(s.log, "Review pending packages, then run sudo dpkg --configure -a before retrying.")
	}
	status, _ := s.run(inspect, command{name: "systemctl", args: []string{"is-active", "docker.service"}})
	if status != "" {
		_, _ = fmt.Fprintln(s.log, "Docker service state:", strings.TrimSpace(status))
	}
	_, _ = fmt.Fprintf(s.log, "To inspect the remaining package installation: sudo apt-get -s --no-install-recommends -o Dir::Cache::archives=%s install %s\n",
		plan.Archives, strings.Join(plan.Target, " "))
	_, _ = fmt.Fprintln(s.log, "After resolving the reported package or service error, rerun vpsetuper with the same hostname.")
}
