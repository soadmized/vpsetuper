package docker

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/command"
	"github.com/soadmized/vpsetuper/internal/fileutil"
)

type aptSource struct {
	path, uri, key             string
	suites, components, arches []string
	addArches, removeArches    []string
	trusted                    bool
}

func (i *Installer) dockerURI() string {
	return "https://download.docker.com/linux/" + i.distro.ID
}

func (i *Installer) existingDockerSource(ctx context.Context) (string, error) {
	sources, err := dockerSources("/etc/apt")
	if err != nil {
		return "", err
	}

	var compatible string

	for _, source := range sources {
		if !source.supportsArchitecture(i.distro.Arch) {
			continue
		}

		err := i.validateDockerSource(source)
		if err != nil {
			return "", err
		}

		if compatible != "" {
			return "", errors.Errorf("duplicate docker apt sources in %s and %s", compatible, source.path)
		}

		compatible = source.path
	}

	actual, err := i.dockerIndexSource(ctx, false)
	if err != nil {
		return "", err
	}

	if actual != compatible {
		return "", errors.Errorf("APT's native Docker index source %q differs from the validated source %q", actual, compatible)
	}

	if compatible == "" && len(sources) != 0 {
		return "", errors.Errorf("Docker source in %s excludes %s. Enable its native package index before retrying",
			sources[0].path, i.distro.Arch)
	}

	return compatible, nil
}

func (source aptSource) supportsArchitecture(arch string) bool {
	return !slices.Contains(source.removeArches, arch) &&
		(len(source.arches) == 0 || slices.Contains(source.arches, arch) || slices.Contains(source.addArches, arch))
}

func (i *Installer) dockerIndexSource(ctx context.Context, fetched bool) (string, error) {
	args := []string{"indextargets"}
	if !fetched {
		args = append(args, "--no-release-info")
	}

	args = append(args, "--format", "$(URI)\t$(SOURCESENTRY)", "Identifier: Packages")

	out, err := i.packages.Run(ctx, args...)
	if err != nil {
		return "", errors.Wrap(err, "inspect APT's effective Docker package indexes")
	}

	end := "/binary-" + i.distro.Arch + "/Packages"
	want := i.dockerURI() + "/dists/" + i.distro.Codename + "/stable" + end

	for line := range strings.SplitSeq(out, "\n") {
		uri, entry, ok := strings.Cut(line, "\t")
		if !ok || !dockerURL(uri) || !strings.HasSuffix(uri, end) || uri != want {
			continue
		}

		path, _, _ := strings.Cut(entry, ":")
		if filepath.IsAbs(path) {
			return path, nil
		}
	}

	return "", nil
}

func (i *Installer) validateDockerSource(source aptSource) error {
	if source.uri != i.dockerURI() || !slices.Contains(source.suites, i.distro.Codename) ||
		!slices.Contains(source.components, "stable") || source.trusted {
		return errors.Errorf("docker apt source in %s conflicts with %s %s/stable", source.path, i.dockerURI(), i.distro.Codename)
	}

	return validateDockerKey(source)
}

func validateDockerKey(source aptSource) error {
	if strings.HasPrefix(source.key, "-----BEGIN PGP PUBLIC KEY BLOCK----- ") &&
		strings.HasSuffix(source.key, " -----END PGP PUBLIC KEY BLOCK-----") {
		return nil
	}

	if !filepath.IsAbs(source.key) {
		return errors.Errorf("docker apt source in %s needs a dedicated signed-by key file", source.path)
	}

	key, err := fileutil.Read(source.key, 0)
	if err != nil {
		return errors.Wrap(err, "inspect existing docker signing key")
	}

	if !key.Exists() || key.Mode().Perm()&0004 == 0 {
		return errors.Errorf("docker apt key %s must be readable by apt", source.key)
	}

	return nil
}

func (i *Installer) dockerRepository(ctx context.Context) error {
	path, err := i.existingDockerSource(ctx)
	if err != nil {
		return err
	}

	if path == "" {
		err := i.writeDockerRepository(ctx)
		if err != nil {
			return err
		}
	} else {
		_, _ = fmt.Fprintf(i.log, "Using Docker APT source %s\n", path)
	}

	err = i.packages.Update(ctx)
	if err != nil {
		return errors.Wrap(err, "refresh docker package indexes")
	}

	fetched, err := i.dockerIndexSource(ctx, true)
	if err != nil {
		return err
	}

	if fetched == "" {
		return errors.Errorf("APT has no downloaded stable Docker package index for %s/%s", i.distro.Codename, i.distro.Arch)
	}

	return nil
}

func (i *Installer) writeDockerRepository(ctx context.Context) error {
	const sourcesPath = "/etc/apt/sources.list.d/vpsetuper-docker.sources"

	const keyPath = "/etc/apt/keyrings/vpsetuper-docker.asc"

	err := fileutil.RootDirectory(filepath.Dir(sourcesPath), 0755)
	if err != nil {
		return errors.Wrap(err, "prepare apt sources directory")
	}

	file, err := fileutil.Read(sourcesPath, 0)
	if err != nil {
		return errors.Wrap(err, "inspect docker apt source file")
	}

	if file.Exists() {
		return errors.Errorf("%s exists but does not contain a compatible docker source", sourcesPath)
	}

	err = fileutil.RootDirectory(filepath.Dir(keyPath), 0755)
	if err != nil {
		return errors.Wrap(err, "prepare apt keyring directory")
	}

	key, err := fileutil.Read(keyPath, 0)
	if err != nil {
		return errors.Wrap(err, "inspect docker apt key file")
	}

	data, err := i.downloadDockerKey(ctx)
	if err != nil {
		return err
	}

	if key.Exists() && key.Mode().Perm()&0004 == 0 {
		return errors.Errorf("docker apt key %s must be readable by apt", keyPath)
	}

	err = key.Write(data, 0644, true, nil)
	if err != nil {
		return errors.Wrap(err, "write docker apt key file")
	}

	source := fmt.Sprintf("Types: deb\nURIs: %s\nSuites: %s\nComponents: stable\nArchitectures: %s\nSigned-By: %s\n",
		i.dockerURI(), i.distro.Codename, i.distro.Arch, keyPath)

	return errors.Wrap(file.Write([]byte(source), 0644, true, nil), "write docker apt source file")
}

func (i *Installer) downloadDockerKey(ctx context.Context) ([]byte, error) {
	dir, err := os.MkdirTemp("/tmp", "vpsetuper-docker-key-")
	if err != nil {
		return nil, errors.Wrap(err, "create temporary apt key directory")
	}

	defer func() { _ = os.RemoveAll(dir) }()

	download := filepath.Join(dir, "docker.asc")

	err = command.Download(ctx, i.run, i.dockerURI()+"/gpg", download)
	if err != nil {
		return nil, errors.Wrap(err, "download docker apt signing key")
	}

	data, err := os.ReadFile(download)
	if err != nil {
		return nil, errors.Wrapf(err, "read downloaded apt key %s", download)
	}

	text := strings.TrimSpace(string(data))
	if !strings.HasPrefix(text, "-----BEGIN PGP PUBLIC KEY BLOCK-----\n") ||
		!strings.HasSuffix(text, "-----END PGP PUBLIC KEY BLOCK-----") {
		return nil, errors.Errorf("unexpected key downloaded from %s/gpg", i.dockerURI())
	}

	return data, nil
}

func dockerSources(dir string) ([]aptSource, error) {
	var sources []aptSource

	paths, err := filepath.Glob(filepath.Join(dir, "sources.list.d", "*"))
	if err != nil {
		return nil, errors.Wrapf(err, "list apt source files in %s", dir)
	}

	for _, path := range append([]string{filepath.Join(dir, "sources.list")}, paths...) {
		if filepath.Ext(path) != ".list" && filepath.Ext(path) != ".sources" {
			continue
		}

		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}

		if err != nil {
			return nil, errors.Wrapf(err, "read apt source %s", path)
		}

		if strings.HasSuffix(path, ".sources") {
			sources = append(sources, parseDeb822(path, string(data))...)
		} else {
			sources = append(sources, parseSourceList(path, string(data))...)
		}
	}

	return sources, nil
}

func parseDeb822(path, text string) []aptSource {
	var sources []aptSource

	fields := make(map[string]string)
	key := ""

	for line := range strings.SplitSeq(text+"\n\n", "\n") {
		if strings.TrimSpace(line) == "" {
			sources = append(sources, deb822DockerSources(path, fields)...)
			clear(fields)

			key = ""

			continue
		}

		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}

		if line[0] == ' ' || line[0] == '\t' {
			if key != "" {
				fields[key] += " " + strings.TrimSpace(line)
			}

			continue
		}

		name, value, ok := strings.Cut(line, ":")
		if ok {
			key = strings.ToLower(name)
			fields[key] = strings.TrimSpace(value)
		}
	}

	return sources
}

func deb822DockerSources(path string, fields map[string]string) []aptSource {
	var sources []aptSource

	if strings.EqualFold(fields["enabled"], "no") || !slices.Contains(strings.Fields(fields["types"]), "deb") {
		return nil
	}

	for uri := range strings.FieldsSeq(fields["uris"]) {
		if dockerURL(uri) {
			sources = append(sources, aptSource{
				path: path, uri: strings.TrimRight(uri, "/"), key: strings.TrimSpace(fields["signed-by"]),
				suites: strings.Fields(fields["suites"]), components: strings.Fields(fields["components"]),
				arches: strings.Fields(fields["architectures"]), trusted: unsafeSourceOptions(fields),
				addArches:    append([]string(nil), strings.Fields(fields["architectures-add"])...),
				removeArches: append([]string(nil), strings.Fields(fields["architectures-remove"])...),
			})
		}
	}

	return sources
}

func parseSourceList(path, text string) []aptSource {
	var sources []aptSource

	for line := range strings.SplitSeq(text, "\n") {
		line, _, _ = strings.Cut(line, "#")

		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "deb" {
			continue
		}

		body := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "deb"))
		options := ""

		if strings.HasPrefix(body, "[") {
			var ok bool

			options, body, ok = strings.Cut(strings.TrimPrefix(body, "["), "]")
			if !ok {
				continue
			}
		}

		args := strings.Fields(body)
		if len(args) < 3 || !dockerURL(args[0]) {
			continue
		}

		source := sourceListEntry(path, args, options)
		sources = append(sources, source)
	}

	return sources
}

func sourceListEntry(path string, args []string, options string) aptSource {
	source := aptSource{path: path, uri: strings.TrimRight(args[0], "/"), suites: args[1:2], components: args[2:]}
	values := make(map[string]string)

	for option := range strings.FieldsSeq(options) {
		name, value, _ := strings.Cut(option, "=")

		values[name] = value

		switch name {
		case "arch":
			source.arches = strings.Split(value, ",")
		case "arch+":
			source.addArches = strings.Split(value, ",")
		case "arch-":
			source.removeArches = strings.Split(value, ",")
		case "signed-by":
			source.key = value
		}
	}

	source.trusted = unsafeSourceOptions(values)

	return source
}

func unsafeSourceOptions(fields map[string]string) bool {
	for _, name := range []string{"trusted", "allow-insecure", "allow-weak", "allow-downgrade-to-insecure"} {
		switch strings.ToLower(fields[name]) {
		case "", "no", "false", "0", "off", "disable", "without":
		default:
			return true
		}
	}

	return false
}

func dockerURL(value string) bool {
	uri, err := url.Parse(value)

	return err == nil && strings.EqualFold(uri.Hostname(), "download.docker.com")
}
