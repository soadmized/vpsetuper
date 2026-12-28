package docker

import (
	"path/filepath"
	"testing"

	"github.com/soadmized/vpsetuper/internal/apt"
	"github.com/soadmized/vpsetuper/internal/host"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStatusWithout(t *testing.T) {
	t.Parallel()

	const (
		keep    = "Package: cron\nStatus: install ok installed\nArchitecture: arm64\nVersion: 3\n\n"
		foreign = "Package: docker-ce\nStatus: install ok installed\nArchitecture: amd64\nVersion: 5:29\n\n"
	)

	tests := []struct {
		name    string
		remove  apt.Packages
		want    string
		wantErr assert.ErrorAssertionFunc
	}{
		{name: "native only", remove: apt.Packages{"docker-ce": testEngineVersion}, want: keep + foreign, wantErr: assert.NoError},
		{name: "wrong version", remove: apt.Packages{"docker-ce": "5:30"}, wantErr: assert.Error},
		{name: "missing package", remove: apt.Packages{"containerd": "1"}, wantErr: assert.Error},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := statusWithout([]byte(dockerStatus+keep+foreign), tt.remove, testArchitecture)
			tt.wantErr(t, err)
			assert.Equal(t, tt.want, string(got))
		})
	}
}

func TestResumeDockerJournal(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	record := dockerPlan{
		Previous: apt.Packages{pkgDockerIO: "20", pkgContainerd: "1"},
		Remove:   []string{pkgContainerd, pkgDockerIO},
		Target: []string{
			"docker-ce=5:29", "docker-ce-cli=5:29", "containerd.io=2",
			"docker-buildx-plugin=1", "docker-compose-plugin=2",
		},
		Prepared: apt.Packages{pkgDockerCE: testEngineVersion, "iptables": "1"},
		Archives: dir,
		journal:  filepath.Join(dir, "journal"),
	}
	require.NoError(t, saveDockerPlan(record, stageRemoving))
	got, err := readDockerPlan(record.journal, dir)
	require.NoError(t, err)

	record.Stage = stageRemoving
	assert.Equal(t, record, got)

	installer := Installer{distro: host.Distribution{Arch: testArchitecture}}
	remaining, err := installer.pendingRemovals(got, apt.Packages{pkgContainerd: "1", "cron": "3"})
	require.NoError(t, err)
	assert.Equal(t, apt.Packages{pkgContainerd: "1"}, remaining)
}
