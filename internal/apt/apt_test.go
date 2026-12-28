package apt

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

const (
	testCron     = "cron"
	testDockerCE = "docker-ce"
	testDockerIO = "docker.io"
)

func TestParseInstalled(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		output  string
		want    Packages
		wantErr assert.ErrorAssertionFunc
	}{
		{
			name:    "installed and held",
			output:  "cron\tii \t3\nmake\thi \t4\n",
			want:    Packages{testCron: "3", "make": "4"},
			wantErr: assert.NoError,
		},
		{
			name:    "removed and missing",
			output:  "docker.io\trc \t20\nmissing\tun \t\n",
			want:    Packages{},
			wantErr: assert.NoError,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := parseInstalled(tt.output)
			tt.wantErr(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestAPTProtectsPackages(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		plan    string
		want    Packages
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
			want:    Packages{testDockerCE: "5:29"},
			wantErr: assert.NoError,
		},
	}

	s := Manager{protected: map[string]string{testCron: "3"}}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := s.checkSimulation(tt.plan, map[string]bool{testDockerIO: true})
			tt.wantErr(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
