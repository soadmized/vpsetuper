package apt

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGuardPolicy(t *testing.T) {
	t.Parallel()

	const (
		header    = "VERSION 3\nAPT::Get::Purge=false\n\n"
		install   = "docker-ce - - none < 5:29 arm64 none /var/cache/docker.deb\n"
		configure = "docker-ce - - none < 5:29 arm64 none **CONFIGURE**\n"
		remove    = "docker.io 20 arm64 none > - - none **REMOVE**\n"
	)

	tests := []struct {
		name        string
		input       string
		transaction Transaction
		wantErr     assert.ErrorAssertionFunc
	}{
		{
			name:        "install",
			input:       header + install + configure,
			transaction: Transaction{Install: Packages{testDockerCE: "5:29"}},
			wantErr:     assert.NoError,
		},
		{name: "remove", input: header + remove, transaction: Transaction{Remove: Packages{testDockerIO: "20"}}, wantErr: assert.NoError},
		{name: "unapproved package", input: header + remove, wantErr: assert.Error},
		{name: "missing removal", input: header, transaction: Transaction{Remove: Packages{testDockerIO: "20"}}, wantErr: assert.Error},
		{
			name:        "protected upgrade",
			input:       header + "cron 3 arm64 none < 4 arm64 none /var/cache/cron.deb\n",
			transaction: Transaction{Install: Packages{testCron: "4"}},
			wantErr:     assert.Error,
		},
		{
			name:        "foreign removal",
			input:       header + strings.Replace(remove, "arm64", "amd64", 1),
			transaction: Transaction{Remove: Packages{testDockerIO: "20"}},
			wantErr:     assert.Error,
		},
		{
			name:        "solver changed version",
			input:       header + install,
			transaction: Transaction{Install: Packages{testDockerCE: "5:30"}},
			wantErr:     assert.Error,
		},
		{name: "legacy protocol", input: "VERSION 2\n\n" + install, wantErr: assert.Error},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			policy := guardPolicy{Transaction: tt.transaction, Architecture: "arm64", Protected: Packages{testCron: "3"}}
			tt.wantErr(t, policy.check(strings.NewReader(tt.input)))
		})
	}
}
