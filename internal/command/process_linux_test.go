package command

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestCommandTimeoutStopsChildren(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		command Spec
		wantErr assert.ErrorAssertionFunc
	}{
		{
			name:    "background child",
			command: Spec{Name: "sh", Args: []string{"-c", "sleep 20 & wait"}, Timeout: 100 * time.Millisecond},
			wantErr: errorIs(context.DeadlineExceeded),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			start := time.Now()
			_, err := Run(t.Context(), tt.command)
			tt.wantErr(t, err)
			assert.LessOrEqual(t, time.Since(start), 4*time.Second, "child processes kept command pipes open")
		})
	}
}
