package apt

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/fileutil"
)

const (
	GuardProcess = "__vpsetuper_apt_guard"
	StatusPath   = "/var/lib/dpkg/status"
)

type Transaction struct {
	Install      Packages           `json:"install"`
	Remove       Packages           `json:"remove"`
	StatusDigest *[sha256.Size]byte `json:"statusDigest"`
}

type guardPolicy struct {
	Transaction

	Architecture string   `json:"architecture"`
	Protected    Packages `json:"protected"`
}

// Apply checks the actual dpkg operations in the APT process that holds the
// package manager locks. A simulation alone cannot enforce the approved plan.
func (m *Manager) Apply(ctx context.Context, transaction Transaction, args ...string) error {
	dir, err := os.MkdirTemp("/tmp", "vpsetuper-apt-")
	if err != nil {
		return errors.Wrap(err, "create apt transaction guard directory")
	}

	defer func() { _ = os.RemoveAll(dir) }()

	hook := filepath.Join(dir, "guard")
	policyPath := filepath.Join(dir, "policy.json")
	executable := filepath.Join("/proc", strconv.Itoa(os.Getpid()), "exe")

	err = os.Symlink(executable, hook)
	if err != nil {
		return errors.Wrap(err, "link apt guard executable")
	}

	policy, err := json.Marshal(guardPolicy{Transaction: transaction, Architecture: m.architecture, Protected: m.protected})
	if err != nil {
		return errors.Wrap(err, "encode apt guard policy")
	}

	err = os.WriteFile(policyPath, policy, 0600)
	if err != nil {
		return errors.Wrap(err, "write apt guard policy")
	}

	options := []string{
		"-o", "Dir::State::status=" + StatusPath,
		"-o", "Debug::NoLocking=false",
		"-o", "DPkg::Pre-Install-Pkgs::=" + hook + " " + GuardProcess + " " + policyPath,
		"-o", "DPkg::Tools::Options::" + hook + "::Version=3",
	}
	_, err = m.Run(ctx, append(options, args...)...)

	return err
}

func CheckTransaction(policyPath string, input io.Reader) error {
	file, err := fileutil.Read(policyPath, 0)
	if err != nil {
		return errors.Wrap(err, "open apt guard policy")
	}

	var policy guardPolicy

	err = json.Unmarshal([]byte(file.Text()), &policy)
	if err != nil {
		return errors.Wrap(err, "decode apt guard policy")
	}

	if policy.StatusDigest != nil {
		status, err := os.ReadFile(StatusPath)
		if err != nil {
			return errors.Wrap(err, "read locked dpkg status")
		}

		if sha256.Sum256(status) != *policy.StatusDigest {
			return errors.New("package state changed since preparing the docker replacement")
		}
	}

	return policy.check(input)
}

func (p guardPolicy) check(input io.Reader) error {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 4096), 1024*1024)

	err := readGuardHeader(scanner)
	if err != nil {
		return err
	}

	removed := make(map[string]bool)

	for scanner.Scan() {
		err := p.checkOperation(scanner.Text(), removed)
		if err != nil {
			return err
		}
	}

	err = scanner.Err()
	if err != nil {
		return errors.Wrap(err, "read apt transaction operations")
	}

	if len(removed) != len(p.Remove) {
		return errors.New("apt would omit a required package removal")
	}

	return nil
}

func readGuardHeader(scanner *bufio.Scanner) error {
	if !scanner.Scan() || scanner.Text() != "VERSION 3" {
		return errors.New("apt did not provide the version 3 transaction protocol")
	}

	for scanner.Scan() {
		// Skip APT configuration up to the blank line before the operations.
		if scanner.Text() == "" {
			return nil
		}
	}

	err := scanner.Err()
	if err != nil {
		return errors.Wrap(err, "read apt transaction configuration")
	}

	return errors.New("missing apt transaction operations")
}

func (p guardPolicy) checkOperation(line string, removed map[string]bool) error {
	fields := strings.SplitN(line, " ", 9)
	if len(fields) != 9 {
		return errors.New("invalid apt transaction operation")
	}

	name, action := fields[0], fields[8]
	if p.Protected[name] != "" {
		return errors.Errorf("apt would change protected package %s", name)
	}

	if action == "**REMOVE**" {
		key, version := p.lookup(p.Remove, name, fields[2])
		if version == "" || version != fields[1] {
			return errors.Errorf("apt would remove unapproved package %s:%s=%s", name, fields[2], fields[1])
		}

		removed[key] = true

		return nil
	}

	_, version := p.lookup(p.Install, name, fields[6])
	knownAction := action == "**CONFIGURE**" || filepath.IsAbs(action)

	if !knownAction || version == "" || version != fields[5] {
		return errors.Errorf("apt would apply an unapproved operation to %s:%s=%s", name, fields[6], fields[5])
	}

	return nil
}

func (p guardPolicy) lookup(packages Packages, name, arch string) (string, string) {
	key := name + ":" + arch
	if version := packages[key]; version != "" {
		return key, version
	}

	if arch == p.Architecture || arch == "all" {
		return name, packages[name]
	}

	return "", ""
}
