package host

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParseOSRelease(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		want    Distribution
		wantErr assert.ErrorAssertionFunc
	}{
		{
			name:    "quoted ubuntu version",
			input:   "ID=ubuntu\nVERSION_ID=\"24.04\"\nVERSION_CODENAME=noble\n",
			want:    Distribution{ID: "ubuntu", Codename: "noble"},
			wantErr: assert.NoError,
		},
		{
			name:    "wrong codename",
			input:   "ID=ubuntu\nVERSION_ID=24.04\nVERSION_CODENAME=jammy",
			wantErr: assert.Error,
		},
		{
			name:    "unsupported distro",
			input:   "ID=linuxmint\nID_LIKE=ubuntu\nVERSION_ID=24.04\nVERSION_CODENAME=noble",
			wantErr: assert.Error,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := parseOSRelease(tt.input)
			tt.wantErr(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
