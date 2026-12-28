package hostname

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestVerifyCloudHostsTemplate(t *testing.T) {
	t.Parallel()

	const expected = "127.0.0.1 localhost\n127.0.1.1 vps.example vps keep\n192.0.2.3 mirror\n"

	tests := []struct {
		name     string
		rendered string
		wantErr  assert.ErrorAssertionFunc
	}{
		{name: "rendered records", rendered: expected, wantErr: assert.NoError},
		{name: "hostname in comment", rendered: strings.Replace(expected, "127.0.1.1", "# 127.0.1.1", 1), wantErr: assert.Error},
		{name: "wrong ip", rendered: strings.Replace(expected, "127.0.1.1", "127.0.0.2", 1), wantErr: assert.Error},
		{name: "short name missing", rendered: strings.Replace(expected, " vps keep", " keep", 1), wantErr: assert.Error},
		{name: "custom alias missing", rendered: strings.Replace(expected, " keep", "", 1), wantErr: assert.Error},
		{name: "custom record missing", rendered: strings.TrimSuffix(expected, "192.0.2.3 mirror\n"), wantErr: assert.Error},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tt.wantErr(t, verifyCloudHostsTemplate(tt.rendered, expected, "vps.example", "vps"))
		})
	}
}
