package fileutil

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/account"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSnapshot(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		symlink bool
		wantErr assert.ErrorAssertionFunc
	}{
		{name: "regular file", wantErr: assert.NoError},
		{name: "symlink", symlink: true, wantErr: assert.Error},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			path := filepath.Join(dir, "config")
			require.NoError(t, os.WriteFile(path, []byte("value\n"), 0600))

			if tt.symlink {
				link := filepath.Join(dir, "link")
				require.NoError(t, os.Symlink(path, link))
				path = link
			}

			_, err := Read(path, account.EffectiveUID())
			tt.wantErr(t, err)
		})
	}
}

func TestFileValidationAndBackup(t *testing.T) {
	t.Parallel()

	const original = "previous value\n"

	const replacement = "valid replacement\n"

	validationFailed := errors.New("validation failed")

	tests := []struct {
		name          string
		replacement   string
		validationErr error
		want          string
		wantBackups   []string
		wantErr       assert.ErrorAssertionFunc
	}{
		{
			name:          "invalid replacement",
			replacement:   "invalid",
			validationErr: validationFailed,
			want:          original,
			wantErr:       errorIs(validationFailed),
		},
		{
			name:        "valid replacement",
			replacement: replacement,
			want:        replacement,
			wantBackups: []string{original},
			wantErr:     assert.NoError,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "config")
			require.NoError(t, os.WriteFile(path, []byte(original), 0640)) //nolint:gosec // The fixture verifies mode preservation.
			file, err := Read(path, account.EffectiveUID())
			require.NoError(t, err)

			err = file.Write([]byte(tt.replacement), 0600, true, func(string) error {
				return tt.validationErr
			})
			tt.wantErr(t, err)

			got, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(got))

			info, err := os.Stat(path)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0640), info.Mode().Perm())

			copies, err := filepath.Glob(path + ".vpsetuper-backup.*")
			require.NoError(t, err)
			require.Len(t, copies, len(tt.wantBackups))

			for i, backupPath := range copies {
				data, err := os.ReadFile(backupPath)
				require.NoError(t, err)
				assert.Equal(t, tt.wantBackups[i], string(data))
			}
		})
	}
}

func errorIs(target error) assert.ErrorAssertionFunc {
	return func(t assert.TestingT, got error, msgAndArgs ...any) bool {
		return assert.ErrorIs(t, got, target, msgAndArgs...)
	}
}

func TestSnapshotNoopDetectsExternalEdit(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config")
	original := []byte("original\n")
	edited := []byte("edited externally\n")

	require.NoError(t, os.WriteFile(path, original, 0600))

	snapshot, err := Read(path, account.EffectiveUID())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, edited, 0600))
	require.Error(t, snapshot.Write(original, 0600, false, nil))

	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, edited, got)
}
