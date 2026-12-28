package docker

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/account"
	"github.com/soadmized/vpsetuper/internal/apt"
	"github.com/soadmized/vpsetuper/internal/fileutil"
)

type dockerStage string

const (
	stagePrepared   dockerStage = "prepared"
	stageRemoving   dockerStage = "removing"
	stageInstalling dockerStage = "installing"
	stageVerified   dockerStage = "verified"
)

func readDockerPlan(path, archives string) (dockerPlan, error) {
	file, err := fileutil.Read(path, account.EffectiveUID())
	if err != nil || !file.Exists() {
		return dockerPlan{}, errors.Wrap(err, "open docker replacement journal")
	}

	var plan dockerPlan

	err = json.Unmarshal([]byte(file.Text()), &plan)
	if err != nil {
		return plan, errors.Wrap(err, "decode docker replacement journal")
	}

	plan.journal = path

	return plan, plan.validateJournal(archives)
}

func (plan dockerPlan) validateJournal(archives string) error {
	if plan.Archives != archives {
		return errors.New("unexpected archive directory in docker replacement journal")
	}

	if plan.Socket != "" && !filepath.IsAbs(plan.Socket) {
		return errors.New("invalid Docker socket in replacement journal")
	}

	switch plan.Stage {
	case stagePrepared, stageRemoving, stageInstalling, stageVerified:
	default:
		return errors.Errorf("unknown docker replacement stage %q", plan.Stage)
	}

	if !slices.Equal(plan.Remove, slices.Sorted(maps.Keys(plan.Previous))) {
		return errors.New("incomplete docker replacement journal")
	}

	for name, version := range plan.Previous {
		if !managedDocker(apt.PackageName(name)) || !aptVersion.MatchString(version) {
			return errors.Errorf("invalid docker removal in replacement journal: %q", name)
		}
	}

	return validateDockerTargets(plan.Target)
}

func validateDockerTargets(targets []string) error {
	found := make(map[string]bool)

	for _, target := range targets {
		name, version, ok := strings.Cut(target, "=")
		if !ok || !slices.Contains(dockerTargets(), name) || !aptVersion.MatchString(version) || found[name] {
			return errors.Errorf("invalid docker target in replacement journal: %q", target)
		}

		found[name] = true
	}

	if len(found) != len(dockerTargets()) {
		return errors.New("incomplete docker targets in replacement journal")
	}

	return nil
}

func (i *Installer) pendingRemovals(plan dockerPlan, installed apt.Packages) (apt.Packages, error) {
	current := installedDockerPackages(installed)
	if plan.Stage == "" || plan.Stage == stagePrepared {
		if !maps.Equal(current, plan.Previous) {
			return nil, errors.New("installed docker packages changed during preparation")
		}

		return current, nil
	}

	if plan.Stage == stageInstalling {
		allowed := make(apt.Packages)

		for _, target := range plan.Target {
			name, version, _ := strings.Cut(target, "=")
			allowed[name], allowed[name+":"+i.distro.Arch] = version, version
		}

		err := checkPrepared(current, allowed)
		if err != nil {
			return nil, errors.Wrap(err, "unexpected docker packages during installation recovery")
		}

		return apt.Packages{}, nil
	}

	for name, version := range current {
		if plan.Previous[name] != version {
			return nil, errors.Errorf("unexpected package during docker removal recovery: %s=%s", name, version)
		}
	}

	return current, nil
}

func (i *Installer) prepareDockerPackages(ctx context.Context, plan dockerPlan, status []byte, remove apt.Packages) (apt.Packages, error) {
	afterRemoval, err := statusWithout(status, remove, i.distro.Arch)
	if err != nil {
		return nil, err
	}

	dir, err := os.MkdirTemp("/tmp", "vpsetuper-dpkg-")
	if err != nil {
		return nil, errors.Wrap(err, "create dpkg status snapshot directory")
	}

	defer func() { _ = os.RemoveAll(dir) }()

	path, err := writeStatusSnapshot(dir, afterRemoval)
	if err != nil {
		return nil, err
	}

	args := append([]string{"-o", "Dir::State::status=" + path}, dockerInstallArgs(plan)...)

	changes, err := i.packages.Plan(ctx, nil, args...)
	if err != nil {
		return nil, errors.Wrap(err, "plan docker installation against post-removal package state")
	}

	if plan.Stage == "" {
		options := append(dockerCacheOptions(plan), "-y", "--download-only")

		_, err := i.packages.Run(ctx, append(options, args...)...)
		if err != nil {
			return nil, errors.Wrap(err, "download docker packages for post-removal package state")
		}
	} else if plan.Prepared != nil {
		err := checkPrepared(changes, plan.Prepared)
		if err != nil {
			return nil, err
		}
	}

	err = i.verifyArchives(ctx, plan.Archives, changes)
	if err != nil {
		return nil, err
	}

	return changes, nil
}

func writeStatusSnapshot(dir string, data []byte) (string, error) {
	snapshot, err := os.CreateTemp(dir, "status-")
	if err != nil {
		return "", errors.Wrap(err, "create post-removal dpkg status snapshot")
	}

	_, writeErr := snapshot.Write(data)

	return snapshot.Name(), errors.Wrap(errors.Join(writeErr, snapshot.Close()), "write post-removal dpkg status snapshot")
}

// Remove only the exact installed package records approved for the removal
// phase. All other dependency, architecture and status information goes to APT.
func statusWithout(status []byte, remove apt.Packages, nativeArch string) ([]byte, error) {
	if len(remove) == 0 {
		return status, nil
	}

	pending := maps.Clone(remove)

	var retained strings.Builder

	for paragraph := range strings.SplitSeq(strings.TrimRight(string(status), "\n"), "\n\n") {
		fields := statusFields(paragraph)

		key := fields.name + ":" + fields.arch

		if pending[key] == "" && (fields.arch == nativeArch || fields.arch == "all") {
			key = fields.name
		}

		if want := pending[key]; want != "" && strings.HasSuffix(fields.state, " ok installed") {
			if fields.version != want {
				return nil, errors.Errorf("%s changed from %s to %s in dpkg status", key, want, fields.version)
			}

			delete(pending, key)

			continue
		}

		retained.WriteString(paragraph)
		retained.WriteString("\n\n")
	}

	if len(pending) != 0 {
		return nil, errors.Errorf("dpkg status no longer contains %s", strings.Join(slices.Sorted(maps.Keys(pending)), ", "))
	}

	return []byte(retained.String()), nil
}

type statusRecord struct {
	name, arch, version, state string
}

func statusFields(paragraph string) statusRecord {
	var record statusRecord

	for line := range strings.SplitSeq(paragraph, "\n") {
		field, value, _ := strings.Cut(line, ": ")
		switch field {
		case "Package":
			record.name = value
		case "Architecture":
			record.arch = value
		case "Version":
			record.version = value
		case "Status":
			record.state = value
		}
	}

	return record
}

func (i *Installer) applyDockerPackages(ctx context.Context, plan dockerPlan, status []byte, removals apt.Packages) error {
	if len(removals) != 0 {
		err := i.removeDockerPackages(ctx, plan, sha256.Sum256(status), removals)
		if err != nil {
			return err
		}
	}

	args := dockerInstallArgs(plan)

	changes, err := i.packages.Plan(ctx, nil, args...)
	if err != nil {
		return errors.Wrap(err, "plan installation of prepared docker packages")
	}

	err = checkPrepared(changes, plan.Prepared)
	if err != nil {
		return err
	}

	err = saveDockerPlan(plan, stageInstalling)
	if err != nil {
		return err
	}

	options := append(dockerCacheOptions(plan), "-y", "--no-download")
	err = i.packages.Apply(ctx, apt.Transaction{Install: changes}, append(options, args...)...)

	return errors.Wrap(err, "install prepared docker packages")
}

func checkPrepared(changes, prepared apt.Packages) error {
	for name, version := range changes {
		if prepared[name] != version {
			return errors.Errorf("apt now requires an unprepared package: %s=%s", name, version)
		}
	}

	return nil
}

func (i *Installer) removeDockerPackages(ctx context.Context, plan dockerPlan, digest [sha256.Size]byte, removals apt.Packages) error {
	allow := make(map[string]bool)
	for name := range removals {
		allow[apt.PackageName(name)] = true
	}

	args := append([]string{"remove"}, slices.Sorted(maps.Keys(removals))...)

	err := i.packages.Simulate(ctx, allow, args...)
	if err != nil {
		return errors.Wrap(err, "simulate docker package removal")
	}

	err = saveDockerPlan(plan, stageRemoving)
	if err != nil {
		return err
	}

	options := append(dockerCacheOptions(plan), "-y")
	err = i.packages.Apply(ctx, apt.Transaction{Remove: removals, StatusDigest: &digest}, append(options, args...)...)

	return errors.Wrap(err, "remove installed docker packages")
}

func dockerInstallArgs(plan dockerPlan) []string {
	return append([]string{"--no-remove", "--no-install-recommends", apt.InstallAction}, plan.Target...)
}

func dockerCacheOptions(plan dockerPlan) []string {
	return []string{"-o", "Dir::Cache::archives=" + plan.Archives}
}
