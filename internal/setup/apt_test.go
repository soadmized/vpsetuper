package setup

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cockroachdb/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseInstalled(t *testing.T) {
	tests := []struct {
		name    string
		output  string
		want    packages
		wantErr assert.ErrorAssertionFunc
	}{
		{
			name:    "installed and held",
			output:  "cron\tii \t3\nmake\thi \t4\n",
			want:    packages{"cron": "3", "make": "4"},
			wantErr: assert.NoError,
		},
		{
			name:    "removed and missing",
			output:  "docker.io\trc \t20\nmissing\tun \t\n",
			want:    packages{},
			wantErr: assert.NoError,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseInstalled(tt.output)
			tt.wantErr(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestAPTProtectsPackages(t *testing.T) {
	tests := []struct {
		name    string
		plan    string
		want    packages
		wantErr assert.ErrorAssertionFunc
	}{
		{
			name:    "unrelated removal",
			plan:    "Remv chrony [4]\n",
			wantErr: assert.Error,
		},
		{
			name:    "package purge",
			plan:    "Purg docker.io [20]\n",
			wantErr: assert.Error,
		},
		{
			name:    "protected upgrade",
			plan:    "Inst cron [3] (4 stable [arm64])\n",
			wantErr: assert.Error,
		},
		{
			name:    "docker replacement",
			plan:    "Remv docker.io [20]\nInst docker-ce (5:29 stable [arm64])\n",
			want:    packages{"docker-ce": "5:29"},
			wantErr: assert.NoError,
		},
	}
	s := setup{protected: map[string]string{"cron": "3"}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := s.checkSimulation(tt.plan, map[string]bool{"docker.io": true})
			tt.wantErr(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestDockerDownloadAndReinstall(t *testing.T) {
	downloadFailed := errors.New("simulated download failure")
	installFailed := errors.New("simulated install failure")
	tests := []struct {
		name           string
		downloadErr    error
		installErr     error
		wantOperations []string
		wantJournal    string
		wantErr        assert.ErrorAssertionFunc
	}{
		{
			name:           "same version",
			wantOperations: []string{"download", "remove", "install"},
			wantErr:        assert.NoError,
		},
		{
			name:           "download failure",
			downloadErr:    downloadFailed,
			wantOperations: []string{"download"},
			wantErr:        errorIs(downloadFailed),
		},
		{
			name:           "install failure",
			installErr:     installFailed,
			wantOperations: []string{"download", "remove", "install"},
			wantJournal:    `"stage": "installing"`,
			wantErr:        errorIs(installFailed),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			plan := dockerPlan{
				Previous: packages{"docker-ce": "5:29"},
				Target:   []string{"docker-ce=5:29"},
				Remove:   []string{"docker-ce"},
				Archives: root,
				journal:  filepath.Join(root, "state.json"),
			}
			require.NoError(t, os.WriteFile(filepath.Join(root, "docker-ce.deb"), nil, 0600))

			var operations []string
			s := setup{os: distribution{arch: "arm64"}, log: io.Discard}
			s.run = func(_ context.Context, call command) (string, error) {
				switch {
				case call.name == "dpkg-query":
					return "docker-ce\tii \t5:29\n", nil
				case call.name == "dpkg-deb":
					return "docker-ce\t5:29\tarm64\n", nil
				case slices.Contains(call.args, "-s") && slices.Contains(call.args, "remove"):
					return "Remv docker-ce [5:29]\n", nil
				case slices.Contains(call.args, "-s") && slices.Contains(call.args, "install"):
					return "Inst docker-ce (5:29 stable [arm64])\n", nil
				case slices.Contains(call.args, "--download-only"):
					require.Contains(t, call.args, "--reinstall")
					operations = append(operations, "download")
					return "", tt.downloadErr
				case slices.Contains(call.args, "remove"):
					operations = append(operations, "remove")
					return "", nil
				case slices.Contains(call.args, "install") && slices.Contains(call.args, "--no-download"):
					operations = append(operations, "install")
					return "", tt.installErr
				default:
					return "", errors.Errorf("unexpected command: %s %v", call.name, call.args)
				}
			}

			prepared, err := s.prepareDockerPackages(t.Context(), plan)
			if err == nil {
				err = s.applyDockerPackages(t.Context(), plan, prepared)
			}
			tt.wantErr(t, err)
			assert.Equal(t, tt.wantOperations, operations)
			if tt.wantJournal != "" {
				journal, err := os.ReadFile(plan.journal)
				require.NoError(t, err)
				assert.Contains(t, string(journal), tt.wantJournal)
			}
		})
	}
}

func TestCommandArgumentsAndCancellation(t *testing.T) {
	const literal = "spaces; `uname` $(echo unexpected)"
	tests := []struct {
		name    string
		command command
		cancel  bool
		want    string
		wantErr assert.ErrorAssertionFunc
	}{
		{
			name:    "literal argument",
			command: command{name: "printf", args: []string{"%s", literal}},
			want:    literal,
			wantErr: assert.NoError,
		},
		{
			name:    "canceled context",
			command: command{name: "sleep", args: []string{"5"}},
			cancel:  true,
			wantErr: errorIs(context.Canceled),
		},
		{
			name:    "command failure",
			command: command{name: "sh", args: []string{"-c", "printf 'Mixed Case\\n' >&2; exit 7"}},
			wantErr: func(t assert.TestingT, err error, msgAndArgs ...any) bool {
				hasOutput := assert.ErrorContains(t, err, "Mixed Case", msgAndArgs...)
				hasExitCode := assert.True(t, exitedWith(err, 7), "expected exit code 7: %v", err)
				return hasOutput && hasExitCode
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tt.cancel {
				cancel()
			}
			got, err := systemRun(ctx, tt.command)
			tt.wantErr(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func errorIs(target error) assert.ErrorAssertionFunc {
	return func(t assert.TestingT, got error, msgAndArgs ...any) bool {
		return assert.ErrorIs(t, got, target, msgAndArgs...)
	}
}
