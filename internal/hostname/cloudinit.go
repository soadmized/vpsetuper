package hostname

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"os/exec"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/command"
	"github.com/soadmized/vpsetuper/internal/fileutil"
)

const cloudDropIn = "/etc/cloud/cloud.cfg.d/99-vpsetuper-hostname.cfg"

// Cloud-init depends on the system YAML parser. Inspect only the hostname keys,
// and report the path of any higher-priority file that would override them.
const cloudConfigCheck = `
import glob, json, os, sys, yaml
from cloudinit import distros, helpers, templater, util

managed, short, full = sys.argv[1:]
dropins = sorted(glob.glob('/etc/cloud/cloud.cfg.d/*.cfg'))
higher = ['/run/cloud-init/cloud.cfg', '/var/lib/cloud/instance/vendor-cloud-config.txt',
          '/var/lib/cloud/instance/vendor2-cloud-config.txt', '/var/lib/cloud/instance/cloud-config.txt']
paths = ['/etc/cloud/cloud.cfg'] + [p for p in dropins if p != managed] + higher
keys = {}
seen_higher = {}
for path in paths:
    if not os.path.isfile(path):
        continue
    try:
        with open(path, encoding='utf-8') as file:
            value = yaml.safe_load(file)
    except (OSError, yaml.YAMLError):
        sys.exit('cannot read cloud-init configuration in ' + path)
    if value is None:
        continue
    if not isinstance(value, dict):
        sys.exit('unexpected cloud-init configuration in ' + path)
    for key in ('preserve_hostname', 'manage_etc_hosts', 'hostname', 'fqdn'):
        if key in value:
            keys[key] = value[key]
            if path in higher or (path in dropins and path > managed):
                seen_higher[key] = (path, value[key])
mode = keys.get('manage_etc_hosts', False)
template_mode = util.translate_bool(mode, addons=['template'])
if not template_mode and mode != 'localhost' and mode not in (False, None, 'false', 'no', 'off', '0'):
    sys.exit('unsupported cloud-init manage_etc_hosts value: ' + str(mode))
expected = {'preserve_hostname': True}
if template_mode or mode == 'localhost':
    expected.update(hostname=short, fqdn=full)
for key, wanted in expected.items():
    if key in seen_higher and seen_higher[key][1] != wanted:
        sys.exit(seen_higher[key][0] + ' overrides ' + key)
result = {'setNames': 'hostname' in expected}
if template_mode:
    config = util.read_conf_with_confd('/etc/cloud/cloud.cfg')
    system = config.get('system_info', {})
    paths = helpers.Paths(system.get('paths', {}))
    name = system.get('distro', 'ubuntu')
    family = distros.fetch(name)(name, system, paths).osfamily
    result['template'] = paths.template_tpl % ('hosts.' + family)
    result['rendered'] = templater.render_from_file(
        result['template'], {'hostname': short, 'fqdn': full})
print(json.dumps(result))
`

func cloudHostname(ctx context.Context, run command.Runner, target, hosts string) (fileutil.Snapshot, []byte, error) {
	settings, err := cloudHostnameSettings(ctx, run, target, hosts)
	if err != nil {
		return fileutil.Snapshot{}, nil, err
	}

	file, err := fileutil.Read(cloudDropIn, 0)
	if err == nil && file.Exists() && !strings.HasPrefix(file.Text(), "# Managed by vpsetuper\n") {
		return fileutil.Snapshot{}, nil, errors.Errorf("%s already exists and is managed externally", cloudDropIn)
	}

	return file, []byte(settings), errors.Wrap(err, "inspect managed cloud-init configuration")
}

func cloudInitActive(ctx context.Context, run command.Runner) (bool, error) {
	const cloudInit = "cloud-init"

	_, err := command.Lookup(cloudInit, command.SystemPath)
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return false, nil
		}

		return false, errors.Wrap(err, "locate cloud-init")
	}

	status, err := run(ctx, command.Spec{Name: cloudInit, Args: []string{"status", "--wait"}, Timeout: command.DownloadTimeout})
	if strings.Contains(status, "status: disabled") {
		return false, nil
	}

	if err != nil && !command.ExitedWith(err, 2) {
		return false, err
	}

	return true, nil
}

func cloudHostnameSettings(ctx context.Context, run command.Runner, target, hosts string) (string, error) {
	short := shortName(target)

	out, err := run(ctx, command.Spec{Name: "python3", Args: []string{"-I", "-c", cloudConfigCheck, cloudDropIn, short, target}})
	if err != nil {
		return "", err
	}

	var config struct {
		SetNames bool   `json:"setNames"`
		Template string `json:"template"`
		Rendered string `json:"rendered"`
	}

	err = json.Unmarshal([]byte(out), &config)
	if err != nil {
		return "", errors.Wrap(err, "decode cloud-init hosts settings")
	}

	settings := "# Managed by vpsetuper\npreserve_hostname: true\n"

	if config.SetNames {
		settings += fmt.Sprintf("hostname: %q\nfqdn: %q\n", short, target)
	}

	if config.Template != "" {
		err := verifyCloudHostsTemplate(config.Rendered, hosts, target, short)
		if err != nil {
			return "", errors.Wrapf(err, "render cloud-init hosts template %s", config.Template)
		}
	}

	return settings, nil
}

func verifyCloudHostsTemplate(rendered, expected, target, short string) error {
	lines := strings.Split(rendered, "\n")

	index, err := findHostsEntry(lines, map[string]bool{target: true, short: true}, target, short)
	if err != nil {
		return err
	}

	if index == -1 {
		return errors.Errorf("missing %s at %s", target, hostsLoopback)
	}

	entry, _, _ := strings.Cut(lines[index], "#")

	fields := strings.Fields(entry)
	if !strings.EqualFold(fields[1], target) ||
		(target != short && (len(fields) < 3 || !strings.EqualFold(fields[2], short))) {
		return errors.Errorf("expected %s and %s as the first names at %s", target, short, hostsLoopback)
	}

	renderedNames := hostsMappings(rendered)

	for address, names := range hostsMappings(expected) {
		for name := range names {
			if !renderedNames[address][name] {
				return errors.Errorf("cloud-init would drop existing hosts entry %s %s", address, name)
			}
		}
	}

	return nil
}

func hostsMappings(text string) map[netip.Addr]map[string]bool {
	mappings := make(map[netip.Addr]map[string]bool)

	for line := range strings.SplitSeq(text, "\n") {
		body, _, _ := strings.Cut(line, "#")

		fields := strings.Fields(body)
		if len(fields) < 2 {
			continue
		}

		address, err := netip.ParseAddr(fields[0])
		if err != nil {
			continue
		}

		if mappings[address] == nil {
			mappings[address] = make(map[string]bool)
		}

		for _, name := range fields[1:] {
			mappings[address][strings.ToLower(name)] = true
		}
	}

	return mappings
}
