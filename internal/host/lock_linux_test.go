package host

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLockHost(t *testing.T) {
	t.Parallel()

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
			t.Parallel()

			path := filepath.Join(t.TempDir(), "host.lock")
			if tt.lockBefore {
				first, err := Lock(path)
				require.NoError(t, err)

				if tt.releaseBefore {
					require.NoError(t, first.Close())
				} else {
					t.Cleanup(func() { assert.NoError(t, first.Close()) })
				}
			}

			lock, err := Lock(path)
			tt.wantErr(t, err)

			if lock != nil {
				assert.NoError(t, lock.Close())
			}
		})
	}
}
