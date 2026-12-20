package setup

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/cockroachdb/errors"
)

type aptSource struct {
	path, uri, key             string
	suites, components, arches []string
	trusted                    bool
}

func (s *setup) dockerURI() string {
	return "https://download.docker.com/linux/" + s.os.id
}

func (s *setup) existingDockerSource() (string, error) {
	sources, err := dockerSources("/etc/apt")
	if err != nil {
		return "", err
	}
	var compatible string
	for _, source := range sources {
		if len(source.arches) > 0 && !contains(source.arches, s.os.arch) {
			continue
		}
		if source.uri != s.dockerURI() || !contains(source.suites, s.os.codename) ||
			!contains(source.components, "stable") || source.trusted {
			return "", errors.Errorf("docker apt source in %s conflicts with %s %s/stable", source.path, s.dockerURI(), s.os.codename)
		}
		if !filepath.IsAbs(source.key) {
			return "", errors.Errorf("docker apt source in %s needs a dedicated signed-by key file", source.path)
		}
		key, err := snapshot(source.key, 0)
		if err != nil {
			return "", err
		}
		if key.info == nil || key.info.Mode().Perm()&0004 == 0 {
			return "", errors.Errorf("docker apt key %s must be readable by apt", source.key)
		}
		if compatible != "" {
			return "", errors.Errorf("duplicate docker apt sources in %s and %s", compatible, source.path)
		}
		compatible = source.path
	}
	return compatible, nil
}

func (s *setup) dockerRepository(ctx context.Context) error {
	path, err := s.existingDockerSource()
	if err != nil {
		return err
	}
	if path == "" {
		if err := s.writeDockerRepository(ctx); err != nil {
			return err
		}
	} else {
		_, _ = fmt.Fprintf(s.log, "Using Docker APT source %s\n", path)
	}
	_, err = s.apt(ctx, "-o", "APT::Update::Error-Mode=any", "update")
	return err
}

func (s *setup) writeDockerRepository(ctx context.Context) error {
	const sourcesPath = "/etc/apt/sources.list.d/vpsetuper-docker.sources"
	const keyPath = "/etc/apt/keyrings/vpsetuper-docker.asc"
	if err := rootDirectory(filepath.Dir(sourcesPath), 0755); err != nil {
		return err
	}
	file, err := snapshot(sourcesPath, 0)
	if err != nil {
		return err
	}
	if file.info != nil {
		return errors.Errorf("%s exists but does not contain a compatible docker source", sourcesPath)
	}
	if err := rootDirectory(filepath.Dir(keyPath), 0755); err != nil {
		return err
	}
	key, err := snapshot(keyPath, 0)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("/tmp", "vpsetuper-docker-key-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	download := filepath.Join(dir, "docker.asc")
	if _, err := s.run(ctx, command{name: "curl", args: curlArgs(s.dockerURI()+"/gpg", download), timeout: downloadTimeout}); err != nil {
		return err
	}
	data, err := os.ReadFile(download)
	if err != nil {
		return err
	}
	text := strings.TrimSpace(string(data))
	if !strings.HasPrefix(text, "-----BEGIN PGP PUBLIC KEY BLOCK-----\n") ||
		!strings.HasSuffix(text, "-----END PGP PUBLIC KEY BLOCK-----") {
		return errors.Errorf("unexpected key downloaded from %s/gpg", s.dockerURI())
	}
	if key.info != nil && key.info.Mode().Perm()&0004 == 0 {
		return errors.Errorf("docker apt key %s must be readable by apt", keyPath)
	}
	if err := key.write(data, 0644, true, nil); err != nil {
		return err
	}
	source := fmt.Sprintf("Types: deb\nURIs: %s\nSuites: %s\nComponents: stable\nArchitectures: %s\nSigned-By: %s\n",
		s.dockerURI(), s.os.codename, s.os.arch, keyPath)
	return file.write([]byte(source), 0644, true, nil)
}

func dockerSources(dir string) ([]aptSource, error) {
	var sources []aptSource
	paths, err := filepath.Glob(filepath.Join(dir, "sources.list.d", "*"))
	if err != nil {
		return nil, err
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
			return nil, err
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
	consume := func() {
		if strings.EqualFold(fields["enabled"], "no") || !contains(strings.Fields(fields["types"]), "deb") {
			return
		}
		for _, uri := range strings.Fields(fields["uris"]) {
			if dockerURL(uri) {
				sources = append(sources, aptSource{
					path: path, uri: strings.TrimRight(uri, "/"), key: fields["signed-by"],
					suites: strings.Fields(fields["suites"]), components: strings.Fields(fields["components"]),
					arches: strings.Fields(fields["architectures"]), trusted: strings.EqualFold(fields["trusted"], "yes"),
				})
			}
		}
	}
	key := ""
	for line := range strings.SplitSeq(text+"\n\n", "\n") {
		if strings.TrimSpace(line) == "" {
			consume()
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
		source := aptSource{path: path, uri: strings.TrimRight(args[0], "/"), suites: args[1:2], components: args[2:]}
		for _, option := range strings.Fields(options) {
			name, value, _ := strings.Cut(option, "=")
			switch name {
			case "arch":
				source.arches = strings.Split(value, ",")
			case "signed-by":
				source.key = value
			case "trusted":
				source.trusted = strings.EqualFold(value, "yes")
			}
		}
		sources = append(sources, source)
	}
	return sources
}

func dockerURL(value string) bool {
	uri, err := url.Parse(value)
	return err == nil && strings.EqualFold(uri.Hostname(), "download.docker.com")
}

func contains(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}
