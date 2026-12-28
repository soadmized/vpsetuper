package docker

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/apt"
	"github.com/soadmized/vpsetuper/internal/command"
	"github.com/soadmized/vpsetuper/internal/host"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	downloadOperation = "download"
	testArchitecture  = "arm64"
	testEngineVersion = "5:29"
	testCodename      = "bookworm"
	dockerStatus      = "Package: docker-ce\nStatus: install ok installed\nArchitecture: arm64\nVersion: 5:29\n\n"
)

func TestDockerDownloadAndReinstall(t *testing.T) {
	t.Parallel()

	downloadFailed := errors.New("simulated download failure")
	installFailed := errors.New("simulated install failure")

	tests := []struct {
		name           string
		downloadErr    error
		installErr     error
		skipArchive    bool
		resume         bool
		wantOperations []string
		wantStage      dockerStage
		wantErr        assert.ErrorAssertionFunc
	}{
		{
			name:           "same version",
			wantOperations: []string{downloadOperation, "remove", apt.InstallAction},
			wantStage:      stageInstalling,
			wantErr:        assert.NoError,
		},
		{
			name:           "download failure",
			downloadErr:    downloadFailed,
			wantOperations: []string{downloadOperation},
			wantErr:        assert.Error,
		},
		{
			name:           "resume offline",
			resume:         true,
			wantOperations: []string{apt.InstallAction},
			wantStage:      stageInstalling,
			wantErr:        assert.NoError,
		},
		{
			name:           "missing archive",
			skipArchive:    true,
			wantOperations: []string{downloadOperation},
			wantErr:        assert.Error,
		},
		{
			name:           "install failure",
			installErr:     installFailed,
			wantOperations: []string{downloadOperation, "remove", apt.InstallAction},
			wantStage:      stageInstalling,
			wantErr:        assert.Error,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			plan := dockerPlan{
				Previous: apt.Packages{pkgDockerCE: testEngineVersion},
				Target:   []string{"docker-ce=5:29"},
				Remove:   []string{pkgDockerCE},
				Archives: root,
				journal:  filepath.Join(root, "state.json"),
			}

			fake := dockerPackageRunner{
				downloadErr: tt.downloadErr, installErr: tt.installErr, skipArchive: tt.skipArchive,
				archivePath: filepath.Join(root, "docker-ce.deb"),
			}

			status := []byte(dockerStatus)

			remaining := plan.Previous

			if tt.resume {
				plan.Stage = stageInstalling
				plan.Prepared = apt.Packages{pkgDockerCE: testEngineVersion}

				require.NoError(t, os.WriteFile(fake.archivePath, nil, 0600))

				status, remaining = nil, nil
			}

			manager := apt.New(fake.run, testArchitecture)
			installer := NewInstaller(fake.run, manager, host.Distribution{Arch: testArchitecture}, "", io.Discard)

			prepared, err := installer.prepareDockerPackages(t.Context(), plan, status, remaining)
			if err == nil {
				plan.Prepared = prepared
				err = installer.applyDockerPackages(t.Context(), plan, status, remaining)
			}

			tt.wantErr(t, err)
			assert.Equal(t, tt.wantOperations, fake.operations)

			if tt.wantStage == "" {
				assert.NoFileExists(t, plan.journal)

				return
			}

			data, err := os.ReadFile(plan.journal)
			require.NoError(t, err)

			var journal dockerPlan

			require.NoError(t, json.Unmarshal(data, &journal))
			assert.Equal(t, tt.wantStage, journal.Stage)
		})
	}
}

type dockerPackageRunner struct {
	downloadErr, installErr error
	archivePath             string
	skipArchive             bool
	operations              []string
}

func (fake *dockerPackageRunner) run(_ context.Context, call command.Spec) (string, error) {
	switch {
	case call.Name == "dpkg-deb":
		return "docker-ce\t5:29\tarm64\n", nil
	case slices.Contains(call.Args, "-s"):
		return simulateDockerPackageCommand(call)
	case slices.Contains(call.Args, "--download-only"):
		return "", fake.download(call.Args)
	case slices.Contains(call.Args, "remove"):
		if !slices.ContainsFunc(call.Args, func(arg string) bool { return strings.HasPrefix(arg, "DPkg::Pre-Install-Pkgs::=") }) {
			return "", errors.New("docker removal must use the apt guard")
		}

		fake.operations = append(fake.operations, "remove")

		return "", nil
	case slices.Contains(call.Args, apt.InstallAction) && slices.Contains(call.Args, "--no-download"):
		fake.operations = append(fake.operations, apt.InstallAction)

		return "", fake.installErr
	default:
		return "", errors.Errorf("unexpected command: %s %v", call.Name, call.Args)
	}
}

func (fake *dockerPackageRunner) download(args []string) error {
	err := checkDockerTestSnapshot(args)
	if err != nil {
		return err
	}

	fake.operations = append(fake.operations, downloadOperation)
	if fake.downloadErr != nil || fake.skipArchive {
		return fake.downloadErr
	}

	return errors.Wrap(os.WriteFile(fake.archivePath, nil, 0600), "create fake package archive")
}

func simulateDockerPackageCommand(call command.Spec) (string, error) {
	switch {
	case slices.Contains(call.Args, "remove"):
		return "Remv docker-ce [5:29]\n", nil
	case slices.Contains(call.Args, apt.InstallAction):
		err := checkDockerTestSnapshot(call.Args)
		if err != nil {
			return "", err
		}

		return "Inst docker-ce (5:29 stable [arm64])\n", nil
	default:
		return "", errors.Errorf("unexpected simulation: %s %v", call.Name, call.Args)
	}
}

func checkDockerTestSnapshot(args []string) error {
	for _, arg := range args {
		if path, ok := strings.CutPrefix(arg, "Dir::State::status="); ok {
			data, err := os.ReadFile(path)
			if err != nil {
				return errors.Wrap(err, "read test package snapshot")
			}

			if len(data) != 0 {
				return errors.New("docker still installed in package status snapshot")
			}
		}
	}

	return nil
}
