package host

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/command"
)

const (
	systemctl      = "systemctl"
	serviceTimeout = 2 * time.Minute
)

type Distribution struct {
	ID, Codename, Arch string
}

func Detect(ctx context.Context, run command.Runner) (Distribution, error) {
	data, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return Distribution{}, errors.Wrap(err, "read os release")
	}

	release, err := parseOSRelease(string(data))
	if err != nil {
		return Distribution{}, err
	}

	arch, err := run(ctx, command.Spec{Name: "dpkg", Args: []string{"--print-architecture"}})
	if err != nil {
		return Distribution{}, err
	}

	release.Arch = strings.TrimSpace(arch)
	if release.Arch != "amd64" && release.Arch != "arm64" {
		return Distribution{}, errors.Errorf("unsupported apt architecture %q", release.Arch)
	}

	manager, err := run(ctx, command.Spec{Name: systemctl, Args: []string{"show", "--property=Version", "--value"}})
	if err != nil {
		return Distribution{}, errors.Wrap(err, "a running systemd system manager is required")
	}

	if strings.TrimSpace(manager) == "" {
		return Distribution{}, errors.New("a running systemd system manager is required")
	}

	return release, nil
}

func parseOSRelease(text string) (Distribution, error) {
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
		return Distribution{}, errors.Errorf("unsupported distribution %q %q (%q)", id, version, codename)
	}

	return Distribution{ID: id, Codename: codename}, nil
}

func EnableService(ctx context.Context, run command.Runner, unit string) error {
	_, err := run(ctx, command.Spec{Name: systemctl, Args: []string{"enable", "--now", unit}, Timeout: serviceTimeout})
	if err != nil {
		return err
	}

	for _, verb := range []string{"is-active", "is-enabled"} {
		_, err := run(ctx, command.Spec{Name: systemctl, Args: []string{verb, "--quiet", unit}})
		if err != nil {
			return err
		}
	}

	return nil
}
