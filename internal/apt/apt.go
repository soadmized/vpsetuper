package apt

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/command"
)

const (
	dpkg           = "dpkg"
	dpkgQuery      = "dpkg-query"
	InstallAction  = "install"
	packageTimeout = 15 * time.Minute
)

type Packages map[string]string

type Manager struct {
	run          command.Runner
	protected    Packages
	architecture string
}

func New(run command.Runner, architecture string) *Manager {
	return &Manager{run: run, protected: make(Packages), architecture: architecture}
}

func (m *Manager) Installed(ctx context.Context) (Packages, error) {
	out, err := m.run(ctx, command.Spec{
		Name: dpkgQuery,
		Args: []string{"-W", "-f=${binary:Package}\t${db:Status-Abbrev}\t${Version}\n"},
	})
	if err != nil {
		return nil, err
	}

	return parseInstalled(out)
}

func parseInstalled(out string) (Packages, error) {
	result := make(Packages)

	for line := range strings.SplitSeq(out, "\n") {
		if line == "" {
			continue
		}

		fields := strings.Split(line, "\t")
		if len(fields) != 3 || len(fields[1]) != 3 {
			return nil, errors.Errorf("unexpected dpkg-query output for %q", line)
		}

		if fields[1][1] == 'i' && fields[1][2] == ' ' {
			result[fields[0]] = fields[2]
		}
	}

	return result, nil
}

func PackageName(qualified string) string {
	name, _, _ := strings.Cut(qualified, ":")

	return name
}

func (m *Manager) Owner(ctx context.Context, path string) (string, error) {
	paths := []string{path}
	if strings.HasPrefix(path, "/usr/") {
		paths = append(paths, strings.TrimPrefix(path, "/usr"))
	} else if strings.HasPrefix(path, "/lib/") || strings.HasPrefix(path, "/bin/") || strings.HasPrefix(path, "/sbin/") {
		paths = append(paths, "/usr"+path)
	}

	for _, candidate := range paths {
		out, err := m.run(ctx, command.Spec{Name: dpkgQuery, Args: []string{"-S", "--", candidate}})
		if command.ExitedWith(err, 1) {
			continue
		}

		if err != nil {
			return "", err
		}

		if owner, ok := packageOwner(out, candidate); ok {
			return owner, nil
		}
	}

	return "", nil
}

func packageOwner(out, path string) (string, bool) {
	for line := range strings.SplitSeq(out, "\n") {
		owner, file, ok := strings.Cut(line, ": ")
		if ok && file == path && !strings.ContainsAny(owner, " ,") {
			return PackageName(owner), true
		}
	}

	return "", false
}

func (m *Manager) Run(ctx context.Context, args ...string) (string, error) {
	options := []string{
		"-o", "DPkg::Lock::Timeout=60",
		"-o", "APT::Get::AutomaticRemove=false",
		"-o", "APT::Get::Purge=false",
		"-o", "APT::Get::AllowUnauthenticated=false",
		"-o", "Acquire::AllowInsecureRepositories=false",
		"-o", "Dpkg::Options::=--force-confold",
	}

	return m.run(ctx, command.Spec{Name: "apt-get", Args: slices.Concat(options, args), Timeout: packageTimeout})
}

func (m *Manager) Simulate(ctx context.Context, removals map[string]bool, args ...string) error {
	_, err := m.Plan(ctx, removals, args...)

	return err
}

func (m *Manager) Plan(ctx context.Context, removals map[string]bool, args ...string) (Packages, error) {
	out, err := m.Run(ctx, append([]string{"-s"}, args...)...)
	if err != nil {
		return nil, err
	}

	return m.checkSimulation(out, removals)
}

func (m *Manager) InstallMissing(ctx context.Context, names []string) error {
	if len(names) == 0 {
		return nil
	}

	plan, err := m.Plan(ctx, nil, append([]string{InstallAction}, names...)...)
	if err != nil {
		return err
	}

	return m.Apply(ctx, Transaction{Install: plan}, append([]string{"-y", "--no-remove", InstallAction}, names...)...)
}

func (m *Manager) VerifyPreserved(ctx context.Context) error {
	packs, err := m.Installed(ctx)
	if err != nil {
		return err
	}

	for name, version := range m.protected {
		if packs[name] != version {
			return errors.Errorf("protected package %s was %s and is now %q", name, version, packs[name])
		}
	}

	return nil
}

func (m *Manager) CheckState(ctx context.Context, log io.Writer) error {
	out, err := m.Audit(ctx)
	if err != nil {
		return err
	}

	if strings.TrimSpace(out) != "" {
		_, _ = fmt.Fprintln(log, out)
		_, _ = fmt.Fprintln(log, "After reviewing dpkg's output, finish pending configuration with sudo dpkg --configure -a.")
		_, _ = fmt.Fprintln(log, "For broken dependencies review sudo apt-get -s -f install.")

		return errors.New("dpkg has pending or broken package state")
	}

	_, err = m.Run(ctx, "check")
	if err != nil {
		return err
	}

	return nil
}

func (m *Manager) Audit(ctx context.Context) (string, error) {
	return m.run(ctx, command.Spec{Name: dpkg, Args: []string{"--audit"}})
}

func (m *Manager) Files(ctx context.Context, name string) (string, error) {
	return m.run(ctx, command.Spec{Name: dpkgQuery, Args: []string{"-L", name}})
}

func (m *Manager) Update(ctx context.Context) error {
	_, err := m.Run(ctx, "-o", "APT::Update::Error-Mode=any", "update")

	return err
}

func (m *Manager) Protect(installed Packages, names ...string) {
	for _, name := range names {
		if version := installed[name]; version != "" {
			m.protected[name] = version
		}
	}
}

func (m *Manager) checkSimulation(out string, removals map[string]bool) (Packages, error) {
	changes := make(Packages)

	for line := range strings.SplitSeq(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}

		name := PackageName(fields[1])

		switch fields[0] {
		case "Inst":
			if m.protected[name] != "" {
				return nil, errors.Errorf("apt would change protected package %s", name)
			}

			_, version, _ := strings.Cut(line, "(")

			parts := strings.Fields(version)
			if len(parts) == 0 {
				return nil, errors.Errorf("could not read apt install plan for %s", name)
			}

			changes[fields[1]] = strings.TrimSuffix(parts[0], ")")
		case "Remv":
			if !removals[name] || m.protected[name] != "" {
				return nil, errors.Errorf("apt would remove unapproved package %s", name)
			}
		case "Purg":
			return nil, errors.Errorf("apt would purge %s", name)
		}
	}

	return changes, nil
}
