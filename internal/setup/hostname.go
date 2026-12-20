package setup

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"github.com/cockroachdb/errors"
)

var hostnameLabel = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]*[a-zA-Z0-9])?$`)

func hostnameFromStdin(ctx context.Context, input *os.File, log io.Writer) (string, error) {
	type result struct {
		name string
		err  error
	}
	ready := make(chan result, 1)
	go func() {
		name, err := readHostname(input, log, isTerminal(input))
		ready <- result{name, err}
	}()
	select {
	case answer := <-ready:
		return answer.name, answer.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func readHostname(input io.Reader, log io.Writer, terminal bool) (string, error) {
	reader := bufio.NewReaderSize(input, 256)
	for {
		if terminal {
			_, _ = fmt.Fprint(log, "Hostname: ")
		}
		line, long, err := reader.ReadLine()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return "", errors.New("expected a hostname on stdin")
			}
			return "", err
		}
		name := strings.TrimSpace(string(line))
		if !long && validHostname(name) {
			return strings.ToLower(name), nil
		}
		if !terminal {
			return "", errors.New("expected a dns hostname of up to 64 bytes")
		}
		_, _ = fmt.Fprintln(log, "Enter a DNS hostname of up to 64 bytes.")
		for long {
			_, long, err = reader.ReadLine()
			if err != nil {
				return "", err
			}
		}
	}
}

func validHostname(name string) bool {
	if len(name) == 0 || len(name) > 64 {
		return false
	}
	for label := range strings.SplitSeq(name, ".") {
		if len(label) > 63 || !hostnameLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func updateHosts(input, oldStatic, oldCurrent, target string) (string, error) {
	lines := strings.Split(strings.TrimSuffix(input, "\n"), "\n")
	if input == "" {
		lines = nil
	}
	short := shortName(target)
	desired := []string{target}
	if short != target {
		desired = append(desired, short)
	}
	names := map[string]bool{target: true, short: true}
	for _, old := range []string{oldStatic, oldCurrent} {
		if old != "" {
			names[old], names[shortName(old)] = true, true
		}
	}
	match := -1
	var aliases []string
	for i, line := range lines {
		body, _, _ := strings.Cut(line, "#")
		fields := strings.Fields(body)
		if len(fields) < 2 {
			continue
		}
		matches := false
		for _, alias := range fields[1:] {
			matches = matches || names[strings.ToLower(alias)]
		}
		if !matches {
			continue
		}
		if fields[0] != "127.0.1.1" {
			for _, alias := range fields[1:] {
				if strings.EqualFold(alias, target) || strings.EqualFold(alias, short) {
					return "", errors.Errorf("/etc/hosts line %d already maps %s to %s", i+1, alias, fields[0])
				}
			}
			continue
		}
		if match != -1 {
			return "", errors.Errorf("multiple hostname entries at /etc/hosts lines %d and %d", match+1, i+1)
		}
		match = i
		for _, alias := range fields[1:] {
			if !names[strings.ToLower(alias)] {
				aliases = append(aliases, alias)
			}
		}
	}
	if match == -1 {
		lines = append(lines, "127.0.1.1\t"+strings.Join(desired, " "))
	} else {
		body, comment, hasComment := strings.Cut(lines[match], "#")
		fields := strings.Fields(body)
		current := strings.Join(fields[1:], " ")
		want := strings.Join(append(desired, aliases...), " ")
		if current != want {
			lines[match] = "127.0.1.1\t" + want
			if hasComment {
				lines[match] += "\t#" + comment
			}
		}
	}
	return strings.Join(lines, "\n") + "\n", nil
}

func shortName(name string) string {
	short, _, _ := strings.Cut(name, ".")
	return short
}

type hostnameChange struct {
	static, current string
	file            fileSnapshot
	hosts           fileSnapshot
	hostsData       []byte
	cloud           fileSnapshot
	cloudData       []byte
}

func (s *setup) prepareHostname(ctx context.Context, target string) error {
	cloud, cloudData, err := s.cloudHostname(ctx, target)
	if err != nil {
		return err
	}
	host, err := snapshot("/etc/hostname", 0)
	if err != nil {
		return err
	}
	current, err := os.Hostname()
	if err != nil {
		return err
	}
	hosts, err := snapshot("/etc/hosts", 0)
	if err != nil {
		return err
	}
	static := strings.TrimSpace(string(host.data))
	data, err := updateHosts(string(hosts.data), static, current, target)
	if err != nil {
		return err
	}
	s.hostname = hostnameChange{
		static: static, current: current, file: host, hosts: hosts, hostsData: []byte(data), cloud: cloud, cloudData: cloudData,
	}
	return nil
}

func (s *setup) setHostname(ctx context.Context, target string) error {
	change := s.hostname
	if change.static != target {
		if err := change.file.backup(); err != nil {
			return err
		}
	}
	if change.static != target || change.current != target {
		_, err := s.run(ctx, command{name: "hostnamectl", args: []string{"--static", "--transient", "set-hostname", target}})
		if err != nil {
			return err
		}
	}
	current, err := os.Hostname()
	if err != nil {
		return err
	}
	host, err := snapshot("/etc/hostname", 0)
	if err != nil {
		return err
	}
	if current != target || strings.TrimSpace(string(host.data)) != target {
		return errors.Errorf("hostname verification failed (running %q, static %q)", current, strings.TrimSpace(string(host.data)))
	}
	if err := change.hosts.write(change.hostsData, 0644, true, nil); err != nil {
		return errors.Wrapf(err, "hostname was set to %s; could not update /etc/hosts", target)
	}
	if change.cloud.path != "" {
		if err := change.cloud.write(change.cloudData, 0644, true, nil); err != nil {
			return errors.Wrapf(err, "hostname was set to %s; could not update cloud-init", target)
		}
	}
	return nil
}

const cloudDropIn = "/etc/cloud/cloud.cfg.d/99-vpsetuper-hostname.cfg"

// Cloud-init depends on the system YAML parser. Inspect only the hostname keys,
// and report the path of any higher-priority file that would override them.
const cloudConfigCheck = `
import glob, json, os, sys, yaml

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
expected = {'preserve_hostname': True}
if mode in (True, 'template', 'localhost'):
    expected.update(hostname=short, fqdn=full)
for key, wanted in expected.items():
    if key in seen_higher and seen_higher[key][1] != wanted:
        sys.exit(seen_higher[key][0] + ' overrides ' + key)
print(json.dumps(mode))
`

func (s *setup) cloudHostname(ctx context.Context, target string) (fileSnapshot, []byte, error) {
	if _, err := executable("cloud-init", systemPath); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return fileSnapshot{}, nil, nil
		}
		return fileSnapshot{}, nil, err
	}
	status, err := s.run(ctx, command{name: "cloud-init", args: []string{"status", "--wait"}, timeout: downloadTimeout})
	if strings.Contains(status, "status: disabled") {
		return fileSnapshot{}, nil, nil
	}
	if err != nil && !exitedWith(err, 2) {
		return fileSnapshot{}, nil, err
	}
	short := shortName(target)
	mode, err := s.run(ctx, command{name: "python3", args: []string{"-I", "-c", cloudConfigCheck, cloudDropIn, short, target}})
	if err != nil {
		return fileSnapshot{}, nil, err
	}
	var value any
	if err := json.Unmarshal([]byte(mode), &value); err != nil {
		return fileSnapshot{}, nil, err
	}
	settings := "# Managed by vpsetuper\npreserve_hostname: true\n"
	switch value {
	case true, "template", "localhost":
		settings += fmt.Sprintf("hostname: %q\nfqdn: %q\n", short, target)
	case nil, false:
	default:
		return fileSnapshot{}, nil, errors.Errorf("unsupported cloud-init manage_etc_hosts value %v", value)
	}
	if value == true || value == "template" {
		const path = "/etc/cloud/templates/hosts.debian.tmpl"
		data, err := os.ReadFile(path)
		if err != nil {
			return fileSnapshot{}, nil, err
		}
		source := string(data)
		if !strings.Contains(source, "$fqdn") && !strings.Contains(source, "{{fqdn") && !strings.Contains(source, "{{ fqdn") {
			return fileSnapshot{}, nil, errors.Errorf("%s does not render the configured fqdn", path)
		}
	}
	file, err := snapshot(cloudDropIn, 0)
	if err == nil && file.info != nil && !strings.HasPrefix(string(file.data), "# Managed by vpsetuper\n") {
		return fileSnapshot{}, nil, errors.Errorf("%s already exists and is managed externally", cloudDropIn)
	}
	return file, []byte(settings), err
}
