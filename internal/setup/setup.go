package setup

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/cockroachdb/errors"
)

type account struct {
	Name   string
	Home   string
	UID    uint32
	GID    uint32
	Groups []uint32
}

type distribution struct {
	id, codename, arch string
}

type setup struct {
	run       runner
	log       io.Writer
	os        distribution
	user      account
	protected map[string]string
	hostname  hostnameChange
}

func Run(ctx context.Context, username string, stdin *os.File, log io.Writer) error {
	if runtime.GOOS != "linux" {
		return errors.New("vpsetuper requires linux")
	}
	if os.Geteuid() != 0 {
		return errors.New("run vpsetuper as root or through sudo")
	}
	target, err := findAccount(username)
	if err != nil {
		return err
	}
	s := setup{run: systemRun, log: log, user: target}
	if err := s.checkPlatform(ctx); err != nil {
		return errors.Wrap(err, "host checks")
	}
	hostname, err := hostnameFromStdin(ctx, stdin, log)
	if err != nil {
		return errors.Wrap(err, "hostname input")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	lock, err := lockHost("/run/vpsetuper.lock")
	if err != nil {
		return errors.Wrap(err, "host lock")
	}
	defer func() { _ = lock.Close() }()
	return s.configure(ctx, hostname)
}

func (s *setup) configure(ctx context.Context, hostname string) error {
	steps := []struct {
		name string
		run  func(context.Context) error
	}{
		{"Check package state and existing Docker installation", s.checkExisting},
		{"Check Oh My Zsh configuration paths", func(ctx context.Context) error { return s.userProcess(ctx, "check") }},
		{"Prepare the hostname configuration", func(ctx context.Context) error { return s.prepareHostname(ctx, hostname) }},
		{"Install prerequisites", s.prerequisites},
		{"Set hostname", func(ctx context.Context) error { return s.setHostname(ctx, hostname) }},
		{"Configure Oh My Zsh", func(ctx context.Context) error { return s.userProcess(ctx, "apply") }},
		{"Ensure Cron and Make are available", s.ensureTools},
		{"Replace Docker Engine and Compose", s.replaceDocker},
		{"Verify package versions", s.verifyPreserved},
	}
	for _, step := range steps {
		if err := ctx.Err(); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(s.log, step.name)
		if err := step.run(ctx); err != nil {
			return errors.Wrap(err, strings.ToLower(step.name))
		}
	}
	_, _ = fmt.Fprintf(s.log, "Setup complete. Hostname: %s. Oh My Zsh account: %s.\n", hostname, s.user.Name)
	return nil
}

func (s *setup) checkPlatform(ctx context.Context) error {
	data, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return err
	}
	release, err := parseOSRelease(string(data))
	if err != nil {
		return err
	}
	arch, err := s.run(ctx, command{name: "dpkg", args: []string{"--print-architecture"}})
	if err != nil {
		return err
	}
	release.arch = strings.TrimSpace(arch)
	if release.arch != "amd64" && release.arch != "arm64" {
		return errors.Errorf("unsupported apt architecture %q", release.arch)
	}
	s.os = release
	manager, err := s.run(ctx, command{name: "systemctl", args: []string{"show", "--property=Version", "--value"}})
	if err != nil {
		return errors.Wrap(err, "a running systemd system manager is required")
	}
	if strings.TrimSpace(manager) == "" {
		return errors.New("a running systemd system manager is required")
	}
	return nil
}

func parseOSRelease(text string) (distribution, error) {
	supported := map[string]map[string]string{
		"debian": {"12": "bookworm", "13": "trixie"},
		"ubuntu": {"22.04": "jammy", "24.04": "noble", "26.04": "resolute"},
	}
	fields := make(map[string]string)
	for line := range strings.SplitSeq(text, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && (key == "ID" || key == "VERSION_ID" || key == "VERSION_CODENAME") {
			fields[key] = strings.Trim(strings.TrimSpace(value), "\"'")
		}
	}
	id, version, codename := fields["ID"], fields["VERSION_ID"], fields["VERSION_CODENAME"]
	if want := supported[id][version]; want == "" || want != codename {
		return distribution{}, errors.Errorf("unsupported distribution %q %q (%q)", id, version, codename)
	}
	return distribution{id: id, codename: codename}, nil
}

func findAccount(name string) (account, error) {
	fromSudo := name == "" && os.Getenv("SUDO_USER") != ""
	if name == "" {
		name = os.Getenv("SUDO_USER")
		if name == "" {
			name = "root"
		}
	}
	entry, err := user.Lookup(name)
	if err != nil {
		return account{}, err
	}
	if fromSudo && entry.Uid != os.Getenv("SUDO_UID") {
		return account{}, errors.Errorf("sudo account %q does not match the caller uid", name)
	}
	uid, err := strconv.ParseUint(entry.Uid, 10, 32)
	if err != nil {
		return account{}, err
	}
	gid, err := strconv.ParseUint(entry.Gid, 10, 32)
	if err != nil {
		return account{}, err
	}
	if !filepath.IsAbs(entry.HomeDir) || filepath.Clean(entry.HomeDir) == "/" {
		return account{}, errors.Errorf("invalid home directory for %s", name)
	}
	groups, err := entry.GroupIds()
	if err != nil {
		return account{}, err
	}
	target := account{Name: entry.Username, Home: filepath.Clean(entry.HomeDir), UID: uint32(uid), GID: uint32(gid)}
	for _, group := range groups {
		id, err := strconv.ParseUint(group, 10, 32)
		if err != nil {
			return account{}, err
		}
		target.Groups = append(target.Groups, uint32(id))
	}
	return target, nil
}
