package hostname

import (
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

const (
	testHostname         = "vps.example"
	testShortHostname    = "vps"
	testOldHostname      = "old.example"
	testOldShortHostname = "old"
)

func TestReadHostname(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		terminal bool
		want     string
		wantErr  assert.ErrorAssertionFunc
	}{
		{name: "crlf", input: " VpS.Example\r\nnext\n", want: testHostname, wantErr: assert.NoError},
		{name: "eof after value", input: testShortHostname, want: testShortHostname, wantErr: assert.NoError},
		{name: "eof", wantErr: assert.Error},
		{name: "empty", input: "\n", wantErr: assert.Error},
		{name: "invalid label", input: "vps.-node\n", wantErr: assert.Error},
		{name: "empty label", input: "vps..node\n", wantErr: assert.Error},
		{name: "non-ascii", input: "K-node\n", wantErr: assert.Error},
		{name: "long label", input: strings.Repeat("x", 64), wantErr: assert.Error},
		{
			name:    "maximum length",
			input:   strings.Repeat("x", 62) + ".a",
			want:    strings.Repeat("x", 62) + ".a",
			wantErr: assert.NoError,
		},
		{name: "long input", input: strings.Repeat(" ", 500) + "vps\n", wantErr: assert.Error},
		{
			name:     "interactive retry",
			input:    strings.Repeat("x", 700) + "\n-vps\nVPS\n",
			terminal: true,
			want:     testShortHostname,
			wantErr:  assert.NoError,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := readHostname(strings.NewReader(tt.input), io.Discard, tt.terminal)
			tt.wantErr(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestUpdateHosts(t *testing.T) {
	t.Parallel()

	const input = "127.0.0.1 localhost\n127.0.1.1 old.example old keep # note\n::1 localhost ip6-localhost\n"

	const updated = "127.0.0.1 localhost\n127.0.1.1\tvps.example vps keep\t# note\n::1 localhost ip6-localhost\n"

	tests := []struct {
		name       string
		input      string
		oldStatic  string
		oldCurrent string
		want       string
		wantErr    assert.ErrorAssertionFunc
	}{
		{
			name:       "replace hostname",
			input:      input,
			oldStatic:  testOldHostname,
			oldCurrent: testOldShortHostname,
			want:       updated,
			wantErr:    assert.NoError,
		},
		{
			name:       "mixed case previous hostname",
			input:      input,
			oldStatic:  "OLD.Example",
			oldCurrent: "",
			want:       updated,
			wantErr:    assert.NoError,
		},
		{
			name:       "already configured",
			input:      updated,
			oldStatic:  testHostname,
			oldCurrent: testHostname,
			want:       updated,
			wantErr:    assert.NoError,
		},
		{
			name:       "duplicate entry",
			input:      input + "127.0.1.1 old\n",
			oldStatic:  testOldHostname,
			oldCurrent: testOldShortHostname,
			wantErr:    assert.Error,
		},
		{
			name:       "conflicting address",
			input:      input + "192.0.2.1 vps\n",
			oldStatic:  testOldHostname,
			oldCurrent: testOldShortHostname,
			wantErr:    assert.Error,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := updateHosts(tt.input, tt.oldStatic, tt.oldCurrent, testHostname)
			tt.wantErr(t, err)
			assert.Equal(t, tt.want, got.final)
		})
	}
}
