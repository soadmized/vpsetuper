package setup

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLockHost(t *testing.T) {
	tests := []struct {
		name          string
		lockBefore    bool
		releaseBefore bool
		wantErr       assert.ErrorAssertionFunc
	}{
		{name: "available", wantErr: assert.NoError},
		{
			name:       "held",
			lockBefore: true,
			wantErr: func(t assert.TestingT, err error, msgAndArgs ...any) bool {
				return assert.ErrorContains(t, err, "holds the lock", msgAndArgs...)
			},
		},
		{name: "released", lockBefore: true, releaseBefore: true, wantErr: assert.NoError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "host.lock")
			if tt.lockBefore {
				first, err := lockHost(path)
				require.NoError(t, err)
				if tt.releaseBefore {
					require.NoError(t, first.Close())
				} else {
					t.Cleanup(func() { assert.NoError(t, first.Close()) })
				}
			}
			lock, err := lockHost(path)
			tt.wantErr(t, err)
			if lock != nil {
				assert.NoError(t, lock.Close())
			}
		})
	}
}

func TestCommandTimeoutStopsChildren(t *testing.T) {
	tests := []struct {
		name    string
		command command
		wantErr assert.ErrorAssertionFunc
	}{
		{
			name: "background child",
			command: command{
				name:    "sh",
				args:    []string{"-c", "sleep 20 & wait"},
				timeout: 100 * time.Millisecond,
			},
			wantErr: errorIs(context.DeadlineExceeded),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start := time.Now()
			_, err := systemRun(t.Context(), tt.command)
			tt.wantErr(t, err)
			assert.LessOrEqual(t, time.Since(start), 4*time.Second, "child processes kept command pipes open")
		})
	}
}
