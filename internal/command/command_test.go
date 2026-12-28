package command

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandArgumentsAndCancellation(t *testing.T) {
	t.Parallel()

	const literal = "spaces; `uname` $(echo unexpected)"

	tests := []struct {
		name           string
		command        Spec
		cancel         bool
		want           string
		wantErr        assert.ErrorAssertionFunc
		wantDiagnostic string
		wantExitStatus int
	}{
		{
			name:    "literal argument",
			command: Spec{Name: "printf", Args: []string{"%s", literal}},
			want:    literal,
			wantErr: assert.NoError,
		},
		{
			name:    "canceled context",
			command: Spec{Name: "sleep", Args: []string{"5"}},
			cancel:  true,
			wantErr: errorIs(context.Canceled),
		},
		{
			name:           "command failure",
			command:        Spec{Name: "sh", Args: []string{"-c", "printf 'Mixed Case\\n' >&2; exit 7"}},
			wantErr:        assert.Error,
			wantDiagnostic: "Mixed Case",
			wantExitStatus: 7,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			if tt.cancel {
				cancel()
			}

			got, err := Run(ctx, tt.command)
			tt.wantErr(t, err)
			assert.Equal(t, tt.want, got)

			if tt.wantDiagnostic != "" {
				require.ErrorContains(t, err, tt.wantDiagnostic)
				assert.True(t, ExitedWith(err, tt.wantExitStatus), "expected exit code %d: %v", tt.wantExitStatus, err)
			}
		})
	}
}

func errorIs(target error) assert.ErrorAssertionFunc {
	return func(t assert.TestingT, got error, msgAndArgs ...any) bool {
		return assert.ErrorIs(t, got, target, msgAndArgs...)
	}
}
