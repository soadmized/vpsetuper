package setup

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/cockroachdb/errors"
)

type packages map[string]string

func (s *setup) installed(ctx context.Context) (packages, error) {
	out, err := s.run(ctx, command{name: "dpkg-query", args: []string{"-W", "-f=${binary:Package}\t${db:Status-Abbrev}\t${Version}\n"}})
	if err != nil {
		return nil, err
	}

	return parseInstalled(out)
}

func parseInstalled(out string) (packages, error) {
	result := make(packages)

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

func packageName(qualified string) string {
	name, _, _ := strings.Cut(qualified, ":")

	return name
}

func (s *setup) owner(ctx context.Context, path string) (string, error) {
	paths := []string{path}
	if strings.HasPrefix(path, "/usr/") {
		paths = append(paths, strings.TrimPrefix(path, "/usr"))
	} else if strings.HasPrefix(path, "/lib/") || strings.HasPrefix(path, "/bin/") || strings.HasPrefix(path, "/sbin/") {
		paths = append(paths, "/usr"+path)
	}

	for _, candidate := range paths {
		out, err := s.run(ctx, command{name: "dpkg-query", args: []string{"-S", "--", candidate}})
		if exitedWith(err, 1) {
			continue
		}

		if err != nil {
			return "", err
		}

		for line := range strings.SplitSeq(out, "\n") {
			owner, file, ok := strings.Cut(line, ": ")
			if ok && file == candidate && !strings.ContainsAny(owner, " ,") {
				return packageName(owner), nil
			}
		}
	}

	return "", nil
}

func (s *setup) apt(ctx context.Context, args ...string) (string, error) {
	options := []string{
		"-o", "DPkg::Lock::Timeout=60",
		"-o", "APT::Get::AutomaticRemove=false",
		"-o", "APT::Get::Purge=false",
		"-o", "APT::Get::AllowUnauthenticated=false",
		"-o", "Acquire::AllowInsecureRepositories=false",
		"-o", "Dpkg::Options::=--force-confold",
	}

	return s.run(ctx, command{name: "apt-get", args: append(options, args...), timeout: packageTimeout})
}

func (s *setup) simulate(ctx context.Context, removals map[string]bool, args ...string) error {
	_, err := s.packagePlan(ctx, removals, args...)

	return err
}

func (s *setup) packagePlan(ctx context.Context, removals map[string]bool, args ...string) (packages, error) {
	out, err := s.apt(ctx, append([]string{"-s"}, args...)...)
	if err != nil {
		return nil, err
	}

	return s.checkSimulation(out, removals)
}

func (s *setup) checkSimulation(out string, removals map[string]bool) (packages, error) {
	changes := make(packages)

	for line := range strings.SplitSeq(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}

		name := packageName(fields[1])

		switch fields[0] {
		case "Inst":
			if s.protected[name] != "" {
				return nil, errors.Errorf("apt would change protected package %s", name)
			}

			_, version, ok := strings.Cut(line, "(")
			parts := strings.Fields(version)
			if !ok || len(parts) == 0 {
				return nil, errors.Errorf("could not read apt install plan for %s", name)
			}

			changes[fields[1]] = strings.TrimSuffix(parts[0], ")")
		case "Remv":
			if !removals[name] || s.protected[name] != "" {
				return nil, errors.Errorf("apt would remove %s outside the docker replacement", name)
			}
		case "Purg":
			return nil, errors.Errorf("apt would purge %s", name)
		}
	}

	return changes, nil
}

func (s *setup) installMissing(ctx context.Context, names []string) error {
	if len(names) == 0 {
		return nil
	}

	if err := s.simulate(ctx, nil, append([]string{"install"}, names...)...); err != nil {
		return err
	}

	_, err := s.apt(ctx, append([]string{"-y", "--no-remove", "install"}, names...)...)

	return err
}

func (s *setup) checkExisting(ctx context.Context) error {
	out, err := s.run(ctx, command{name: "dpkg", args: []string{"--audit"}})
	if err != nil {
		return err
	}

	if strings.TrimSpace(out) != "" {
		_, _ = fmt.Fprintln(s.log, out)
		_, _ = fmt.Fprintln(s.log, "After reviewing dpkg's output, finish pending configuration with sudo dpkg --configure -a. For broken dependencies review sudo apt-get -s -f install.")

		return errors.New("dpkg has pending or broken package state")
	}

	if _, err := s.apt(ctx, "check"); err != nil {
		return err
	}

	installed, err := s.installed(ctx)
	if err != nil {
		return err
	}

	s.protected = make(map[string]string)
	for _, name := range []string{"cron", "make"} {
		if version := installed[name]; version != "" {
			s.protected[name] = version
		}
	}

	provider, err := s.cronProvider(ctx, installed)
	if err != nil {
		return err
	}

	if provider != "" {
		s.protected[provider] = installed[provider]
	}

	if err := s.checkDocker(ctx, installed); err != nil {
		return err
	}

	_, err = s.existingDockerSource()

	return err
}

func (s *setup) prerequisites(ctx context.Context) error {
	if _, err := s.apt(ctx, "-o", "APT::Update::Error-Mode=any", "update"); err != nil {
		return err
	}

	installed, err := s.installed(ctx)
	if err != nil {
		return err
	}

	var missing []string

	for _, name := range []string{"ca-certificates", "curl", "git", "zsh"} {
		if installed[name] == "" {
			missing = append(missing, name)
		}
	}

	return s.installMissing(ctx, missing)
}

func (s *setup) cronProvider(ctx context.Context, installed packages) (string, error) {
	if installed["cron"] != "" {
		return "cron", nil
	}

	path, err := executable("crontab", systemPath)
	if errors.Is(err, exec.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}

	name, err := s.owner(ctx, path)
	if err != nil {
		return "", err
	}

	if name == "" {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", err
		}

		name, err = s.owner(ctx, resolved)
		if err != nil {
			return "", err
		}
	}

	if name == "" || installed[name] == "" {
		return "", errors.Errorf("cannot safely install cron alongside unmanaged crontab at %s", path)
	}

	units, err := s.run(ctx, command{name: "dpkg-query", args: []string{"-L", name}})
	if err != nil {
		return "", err
	}

	for path := range strings.SplitSeq(units, "\n") {
		if strings.Contains(path, "/systemd/system/") &&
			(strings.HasSuffix(path, ".service") || strings.HasSuffix(path, ".timer")) {
			if _, err := os.Stat(path); err == nil {
				return name, nil
			}
		}
	}

	return "", errors.Errorf("cannot identify the service for cron provider %s", name)
}

func (s *setup) ensureTools(ctx context.Context) error {
	installed, err := s.installed(ctx)
	if err != nil {
		return err
	}

	provider, err := s.cronProvider(ctx, installed)
	if err != nil {
		return err
	}

	var missing []string

	if provider == "" {
		missing = append(missing, "cron")
	}

	makePath, err := executable("make", systemPath+":/usr/local/bin")
	if err != nil {
		if installed["make"] != "" || !errors.Is(err, exec.ErrNotFound) {
			return err
		}

		missing = append(missing, "make")
	}

	if err := s.installMissing(ctx, missing); err != nil {
		return err
	}

	if provider == "" {
		if err := s.enableService(ctx, "cron.service"); err != nil {
			return err
		}
	}

	if _, err := executable("crontab", systemPath); err != nil {
		return err
	}

	if makePath == "" {
		makePath = "/usr/bin/make"
	}

	_, err = s.run(ctx, command{name: makePath, args: []string{"--version"}})

	return err
}

func (s *setup) verifyPreserved(ctx context.Context) error {
	packs, err := s.installed(ctx)
	if err != nil {
		return err
	}

	for name, version := range s.protected {
		if packs[name] != version {
			return errors.Errorf("protected package %s was %s and is now %q", name, version, packs[name])
		}
	}

	return nil
}

func (s *setup) enableService(ctx context.Context, unit string) error {
	_, err := s.run(ctx, command{name: "systemctl", args: []string{"enable", "--now", unit}, timeout: serviceTimeout})
	if err != nil {
		return err
	}

	for _, verb := range []string{"is-active", "is-enabled"} {
		_, err := s.run(ctx, command{name: "systemctl", args: []string{verb, "--quiet", unit}})
		if err != nil {
			return err
		}
	}

	return nil
}
