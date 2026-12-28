package docker

import (
	"context"
	"encoding/json"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/account"
	"github.com/soadmized/vpsetuper/internal/apt"
	"github.com/soadmized/vpsetuper/internal/command"
	"github.com/soadmized/vpsetuper/internal/fileutil"
)

const (
	dpkg                      = "dpkg"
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

func dockerTargets() []string {
	return []string{pkgDockerCE, pkgDockerCECLI, pkgContainerdIO, pkgDockerBuildxPlugin, pkgDockerComposePlugin}
}

func dockerConflicts() []string {
	return []string{
		pkgDockerIO, pkgDockerCompose, pkgDockerComposeV2, pkgDockerDoc, pkgDockerBuildx,
		pkgPodmanDocker, pkgContainerd, pkgRunc, pkgDockerCERootlessExtras,
	}
}

type dockerPlan struct {
	Prepared apt.Packages `json:"preparedPackages"`
	Previous apt.Packages `json:"previous_packages"` //nolint:tagliatelle // Preserve existing journals.
	Target   []string     `json:"target_packages"`   //nolint:tagliatelle // Preserve existing journals.
	Remove   []string     `json:"remove_packages"`   //nolint:tagliatelle // Preserve existing journals.
	Archives string       `json:"archives"`
	Socket   string       `json:"socket,omitempty"`
	Stage    dockerStage  `json:"stage"`
	journal  string
}

var aptVersion = regexp.MustCompile(`^[0-9][0-9a-zA-Z~+.:\-]*$`)

func (i *Installer) newestDockerVersion(ctx context.Context, name string) (string, error) {
	out, err := i.run(ctx, command.Spec{Name: "apt-cache", Args: []string{"madison", name}})
	if err != nil {
		return "", err
	}

	var best string

	other := make(map[string]bool)

	for line := range strings.SplitSeq(out, "\n") {
		version, official := i.dockerVersionSource(line)
		if version == "" {
			continue
		}

		if !official {
			other[version] = true

			continue
		}

		if best == "" {
			best = version

			continue
		}

		greater, err := i.versionGreater(ctx, version, best)
		if err != nil {
			return "", err
		}

		if greater {
			best = version
		}
	}

	if best == "" {
		return "", errors.Errorf("no stable docker version of %s is available for %s/%s", name, i.distro.Codename, i.distro.Arch)
	}

	if other[best] {
		return "", errors.Errorf("version %s of %s is also listed by another apt source", best, name)
	}

	return best, nil
}

func (i *Installer) dockerVersionSource(line string) (string, bool) {
	fields := strings.SplitN(line, "|", 3)
	if len(fields) != 3 {
		return "", false
	}

	version := strings.TrimSpace(fields[1])

	source := strings.Fields(fields[2])

	if !aptVersion.MatchString(version) || len(source) < 3 {
		return "", false
	}

	return version, strings.TrimRight(source[0], "/") == i.dockerURI() &&
		source[1] == i.distro.Codename+"/stable" && source[2] == i.distro.Arch
}

func (i *Installer) versionGreater(ctx context.Context, left, right string) (bool, error) {
	_, err := i.run(ctx, command.Spec{Name: dpkg, Args: []string{"--compare-versions", left, "gt", right}})
	if command.ExitedWith(err, 1) {
		return false, nil
	}

	return err == nil, err
}

func installedDockerPackages(installed apt.Packages) apt.Packages {
	previous := make(apt.Packages)

	for name, version := range installed {
		if managedDocker(apt.PackageName(name)) {
			previous[name] = version
		}
	}

	return previous
}

func (i *Installer) planDocker(ctx context.Context, installed apt.Packages) (dockerPlan, error) {
	previous := installedDockerPackages(installed)

	plan := dockerPlan{
		Previous: previous, Remove: slices.Sorted(maps.Keys(previous)),
		Archives: dockerArchives, journal: dockerJournal,
	}

	err := i.checkDockerHolds(ctx)
	if err != nil {
		return plan, err
	}

	for _, name := range dockerTargets() {
		version, err := i.newestDockerVersion(ctx, name)
		if err != nil {
			return plan, err
		}

		err = i.checkDockerDowngrade(ctx, previous, name, version)
		if err != nil {
			return plan, err
		}

		plan.Target = append(plan.Target, name+"="+version)
	}

	return plan, nil
}

func (i *Installer) checkDockerHolds(ctx context.Context) error {
	held, err := i.run(ctx, command.Spec{Name: "apt-mark", Args: []string{"showhold"}})
	if err != nil {
		return err
	}

	for name := range strings.FieldsSeq(held) {
		if managedDocker(apt.PackageName(name)) {
			return errors.Errorf("docker package %s is held by apt", name)
		}
	}

	return nil
}

func (i *Installer) checkDockerDowngrade(ctx context.Context, previous apt.Packages, name, version string) error {
	for _, key := range []string{name, name + ":" + i.distro.Arch} {
		if existing := previous[key]; existing != "" {
			newer, err := i.versionGreater(ctx, existing, version)
			if err != nil {
				return err
			}

			if newer {
				return errors.Errorf("installed %s %s is newer than stable %s; automatic downgrade may affect docker data", key, existing, version)
			}
		}
	}

	return nil
}

func (i *Installer) verifyArchives(ctx context.Context, dir string, wanted apt.Packages) error {
	if len(wanted) == 0 {
		return nil
	}

	matches, err := filepath.Glob(filepath.Join(dir, "*.deb"))
	if err != nil {
		return errors.Wrapf(err, "list docker package archives in %s", dir)
	}

	available := make(map[string]bool)

	for _, path := range matches {
		out, err := i.run(ctx, command.Spec{
			Name: "dpkg-deb",
			Args: []string{"--showformat=${Package}\t${Version}\t${Architecture}\n", "--show", path},
		})
		if err != nil {
			return err
		}

		fields := strings.Fields(out)
		if len(fields) != 3 {
			return errors.Errorf("unexpected package metadata in %s", path)
		}

		if fields[2] == i.distro.Arch || fields[2] == "all" {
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

func saveDockerPlan(plan dockerPlan, stage dockerStage) error {
	plan.Stage = stage

	file, err := fileutil.Read(plan.journal, account.EffectiveUID())
	if err != nil {
		return errors.Wrap(err, "open docker replacement journal")
	}

	data, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return errors.Wrap(err, "encode docker replacement plan")
	}

	return errors.Wrap(file.Write(append(data, '\n'), 0600, false, nil), "write docker replacement journal")
}
