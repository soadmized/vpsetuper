package docker

import (
	"context"
	"slices"
	"testing"

	"github.com/soadmized/vpsetuper/internal/apt"
	"github.com/soadmized/vpsetuper/internal/command"
	"github.com/soadmized/vpsetuper/internal/host"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDockerSources(t *testing.T) {
	t.Parallel()

	const uri = "https://download.docker.com/linux/debian"

	const key = "/etc/apt/keyrings/docker.asc"

	const deb822 = "Types: deb\nURIs: " + uri + "\nSuites: bookworm\nComponents:\n stable\nArchitectures: arm64\nSigned-By: " + key + "\n"

	const list = "deb [arch=arm64 signed-by=" + key + "] " + uri + "/ bookworm stable"

	tests := []struct {
		name  string
		input string
		parse func(string, string) []aptSource
	}{
		{name: "deb822", input: deb822 + "\n" + deb822 + "Enabled: no\n", parse: parseDeb822},
		{name: "one line", input: list, parse: parseSourceList},
	}
	want := []aptSource{{
		path:       "test",
		uri:        uri,
		key:        key,
		suites:     []string{testCodename},
		components: []string{"stable"},
		arches:     []string{testArchitecture},
	}}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, want, tt.parse("test", tt.input))
		})
	}
}

func TestDockerSourceArchitectureAndInlineKey(t *testing.T) {
	t.Parallel()

	const stanza = `Types: deb
URIs: https://download.docker.com/linux/debian
Suites: bookworm
Components: stable
Architectures: amd64
Architectures-Add: arm64
Architectures-Remove: amd64
Signed-By:
 -----BEGIN PGP PUBLIC KEY BLOCK-----
 .
 data
 -----END PGP PUBLIC KEY BLOCK-----
`

	sources := parseDeb822("docker.sources", stanza)
	require.Len(t, sources, 1)
	assert.False(t, sources[0].supportsArchitecture("amd64"))
	assert.True(t, sources[0].supportsArchitecture(testArchitecture))

	installer := Installer{distro: host.Distribution{ID: "debian", Codename: testCodename, Arch: testArchitecture}}
	assert.NoError(t, installer.validateDockerSource(sources[0]))
}

func TestDockerIndexSource(t *testing.T) {
	t.Parallel()

	const index = "https://download.docker.com/linux/debian/dists/bookworm/stable/binary-arm64/Packages"

	tests := []struct {
		name    string
		fetched bool
		output  string
		want    string
	}{
		{name: "configured", output: index + "\t/etc/apt/sources.list.d/docker.sources:1\n", want: "/etc/apt/sources.list.d/docker.sources"},
		{name: "fetched", fetched: true, output: index + "\t/etc/apt/sources.list:10\n", want: "/etc/apt/sources.list"},
		{name: "missing", fetched: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			run := func(_ context.Context, call command.Spec) (string, error) {
				assert.Equal(t, "apt-get", call.Name)
				assert.Contains(t, call.Args, "indextargets")
				assert.Equal(t, !tt.fetched, slices.Contains(call.Args, "--no-release-info"))

				return tt.output, nil
			}
			installer := Installer{
				distro:   host.Distribution{ID: "debian", Codename: testCodename, Arch: testArchitecture},
				packages: apt.New(run, testArchitecture),
			}
			got, err := installer.dockerIndexSource(t.Context(), tt.fetched)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
