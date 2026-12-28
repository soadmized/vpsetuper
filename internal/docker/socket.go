package docker

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/account"
	"github.com/soadmized/vpsetuper/internal/command"
	"github.com/soadmized/vpsetuper/internal/fileutil"
)

const (
	defaultDockerSocket = "/var/run/docker.sock"
	dockerService       = "docker.service"
	dockerSocketUnit    = "docker.socket"
	dockerDaemon        = "dockerd"
	defaultDaemonConfig = "/etc/docker/daemon.json"
	unitNotFound        = "not-found"
	systemctlShow       = "show"
)

type daemonOptions struct {
	configPath string
	hosts      []string
}

func (i *Installer) localDockerSocket(ctx context.Context) (string, error) {
	service, err := i.dockerUnitProperties(ctx, dockerService, "ExecStart", "MainPID")
	if err != nil {
		return "", err
	}

	options, err := daemonProcessOptions(service)
	if err != nil {
		return "", err
	}

	listeners, err := daemonListeners(options)
	if err != nil {
		return "", err
	}

	socket := unixListener(listeners)
	if socket != "" {
		return socket, nil
	}

	if containsSocketActivation(listeners) {
		return i.activatedSocket(ctx, service["LoadState"] == unitNotFound)
	}

	return "", errors.New("docker has no supported local Unix socket. Configure one before replacing packages")
}

func (i *Installer) dockerUnitProperties(ctx context.Context, unit string, names ...string) (map[string]string, error) {
	args := make([]string, 0, len(names)+3)
	args = append(args, systemctlShow, "--property=LoadState")

	for _, name := range names {
		args = append(args, "--property="+name)
	}

	out, err := i.run(ctx, command.Spec{Name: systemctl, Args: append(args, unit)})
	if err != nil {
		return nil, errors.Wrapf(err, "inspect %s endpoint", unit)
	}

	return unitProperties(out), nil
}

func unitProperties(output string) map[string]string {
	properties := make(map[string]string)

	for line := range strings.SplitSeq(output, "\n") {
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}

		if previous := properties[name]; previous != "" {
			value = previous + "\n" + value
		}

		properties[name] = value
	}

	return properties
}

func daemonProcessOptions(service map[string]string) (daemonOptions, error) {
	pidText := service["MainPID"]
	if pidText == "" || pidText == "0" {
		return parseDaemonOptions(service)
	}

	pid, err := strconv.Atoi(pidText)
	if err != nil || pid <= 0 {
		return daemonOptions{}, errors.Errorf("invalid Docker service MainPID %q", pidText)
	}

	cmdline, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return daemonOptions{}, errors.Wrap(err, "read the running Docker daemon arguments")
	}

	return daemonOptionsFromArgs(strings.Split(strings.TrimSuffix(string(cmdline), "\x00"), "\x00"))
}

func parseDaemonOptions(service map[string]string) (daemonOptions, error) {
	options := daemonOptions{configPath: defaultDaemonConfig}
	if service["LoadState"] == unitNotFound {
		options.hosts = []string{"fd://"}

		return options, nil
	}

	start := service["ExecStart"]

	_, args, ok := strings.Cut(start, " ; argv[]=")
	if !ok {
		return options, errors.New("cannot determine the effective dockerd command from docker.service")
	}

	args, _, _ = strings.Cut(args, " ; ")

	if strings.ContainsAny(args, "$\n") {
		return options, errors.New("cannot resolve the stopped Docker daemon's endpoint options. Start docker.service and retry")
	}

	return daemonOptionsFromArgs(strings.Fields(args))
}

func daemonOptionsFromArgs(argv []string) (daemonOptions, error) {
	options := daemonOptions{configPath: defaultDaemonConfig}
	if len(argv) == 0 || filepath.Base(argv[0]) != dockerDaemon {
		return options, errors.New("docker.service must invoke dockerd directly")
	}

	return parseDaemonFlags(argv[1:], options)
}

func parseDaemonFlags(args []string, options daemonOptions) (daemonOptions, error) {
	for index := 0; index < len(args); index++ {
		arg := args[index]

		name, value, assigned := strings.Cut(arg, "=")

		if shortValue, ok := strings.CutPrefix(arg, "-H"); ok {
			name, value, assigned = "-H", strings.TrimPrefix(shortValue, "="), shortValue != ""
		}

		switch name {
		case "-H", "--host", "--config-file":
		default:
			continue
		}

		if !assigned && index+1 < len(args) {
			index++
			value = args[index]
		}

		if value == "" || strings.HasPrefix(value, "-") {
			return options, errors.Errorf("docker.service has no explicit value for %s", name)
		}

		if name == "--config-file" {
			options.configPath = value
		} else {
			options.hosts = append(options.hosts, value)
		}
	}

	return options, nil
}

func daemonListeners(options daemonOptions) ([]string, error) {
	if !filepath.IsAbs(options.configPath) {
		return nil, errors.New("dockerd configuration path must be absolute")
	}

	file, err := fileutil.Read(options.configPath, account.EffectiveUID())
	if err != nil {
		return nil, errors.Wrap(err, "read dockerd endpoint configuration")
	}

	var config struct {
		Hosts []string `json:"hosts"`
	}

	if file.Exists() {
		err = json.Unmarshal([]byte(file.Text()), &config)
		if err != nil {
			return nil, errors.Wrapf(err, "read dockerd hosts in %s", options.configPath)
		}
	}

	if len(options.hosts) != 0 && config.Hosts != nil {
		return nil, errors.Errorf("dockerd hosts are configured in both docker.service and %s", options.configPath)
	}

	if len(options.hosts) != 0 {
		return options.hosts, nil
	}

	if len(config.Hosts) != 0 {
		return config.Hosts, nil
	}

	return []string{"unix://" + defaultDockerSocket}, nil
}

func unixListener(listeners []string) string {
	for _, host := range listeners {
		if host == "unix://" {
			return defaultDockerSocket
		}

		path, ok := strings.CutPrefix(host, "unix://")
		if ok && filepath.IsAbs(path) {
			return filepath.Clean(path)
		}
	}

	return ""
}

func containsSocketActivation(listeners []string) bool {
	for _, host := range listeners {
		if host == "fd://" || host == "fd://*" {
			return true
		}
	}

	return false
}

func (i *Installer) activatedSocket(ctx context.Context, freshInstall bool) (string, error) {
	socket, err := i.dockerUnitProperties(ctx, dockerSocketUnit, "Listen")
	if err != nil {
		return "", err
	}

	if socket["LoadState"] == unitNotFound && freshInstall {
		// The package being installed provides the default socket unit.
		return defaultDockerSocket, nil
	}

	if socket["LoadState"] == "loaded" {
		for listener := range strings.SplitSeq(socket["Listen"], "\n") {
			path, ok := strings.CutSuffix(listener, " (Stream)")
			if ok && filepath.IsAbs(path) {
				return filepath.Clean(path), nil
			}
		}
	}

	return "", errors.New("docker.socket has no usable local Unix stream listener")
}
