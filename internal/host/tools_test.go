package host

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/command"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCronSetupResumes(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "pending")

	var calls []string

	failure := errors.New("systemd failure")
	run := func(_ context.Context, spec command.Spec) (string, error) {
		calls = append(calls, spec.Args[0])

		return "", failure
	}

	require.NoError(t, beginCronSetup(path, "cron"))
	require.NoError(t, finishCronSetup(t.Context(), run, path))
	assert.Empty(t, calls)

	require.NoError(t, beginCronSetup(path, ""))
	require.Error(t, finishCronSetup(t.Context(), run, path))
	require.FileExists(t, path)

	failure = nil

	require.NoError(t, beginCronSetup(path, "cron"))
	require.NoError(t, finishCronSetup(t.Context(), run, path))
	assert.Equal(t, []string{"enable", "enable", "is-active", "is-enabled"}, calls)
	assert.NoFileExists(t, path)
}
