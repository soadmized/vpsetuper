package setup

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cockroachdb/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadHostname(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		terminal bool
		want     string
		wantErr  assert.ErrorAssertionFunc
	}{
		{name: "crlf", input: " VpS.Example\r\nnext\n", want: "vps.example", wantErr: assert.NoError},
		{name: "eof after value", input: "vps", want: "vps", wantErr: assert.NoError},
		{name: "eof", wantErr: assert.Error},
		{name: "empty", input: "\n", wantErr: assert.Error},
		{name: "invalid label", input: "vps.-node\n", wantErr: assert.Error},
		{name: "empty label", input: "vps..node\n", wantErr: assert.Error},
		{name: "non-ascii", input: "K-node\n", wantErr: assert.Error},
		{name: "long label", input: strings.Repeat("x", 64), wantErr: assert.Error},
		{name: "maximum length", input: strings.Repeat("x", 62) + ".a", want: strings.Repeat("x", 62) + ".a", wantErr: assert.NoError},
		{name: "long input", input: strings.Repeat(" ", 500) + "vps\n", wantErr: assert.Error},
		{name: "interactive retry", input: strings.Repeat("x", 700) + "\n-vps\nVPS\n", terminal: true, want: "vps", wantErr: assert.NoError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := readHostname(strings.NewReader(tt.input), io.Discard, tt.terminal)
			tt.wantErr(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestUpdateHosts(t *testing.T) {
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
			oldStatic:  "old.example",
			oldCurrent: "old",
			want:       updated,
			wantErr:    assert.NoError,
		},
		{
			name:       "already configured",
			input:      updated,
			oldStatic:  "vps.example",
			oldCurrent: "vps.example",
			want:       updated,
			wantErr:    assert.NoError,
		},
		{
			name:       "duplicate entry",
			input:      input + "127.0.1.1 old\n",
			oldStatic:  "old.example",
			oldCurrent: "old",
			wantErr:    assert.Error,
		},
		{
			name:       "conflicting address",
			input:      input + "192.0.2.1 vps\n",
			oldStatic:  "old.example",
			oldCurrent: "old",
			wantErr:    assert.Error,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := updateHosts(tt.input, tt.oldStatic, tt.oldCurrent, "vps.example")
			tt.wantErr(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestParseOSRelease(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    distribution
		wantErr assert.ErrorAssertionFunc
	}{
		{
			name:    "quoted ubuntu version",
			input:   "ID=ubuntu\nVERSION_ID=\"24.04\"\nVERSION_CODENAME=noble\n",
			want:    distribution{id: "ubuntu", codename: "noble"},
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
			got, err := parseOSRelease(tt.input)
			tt.wantErr(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestSnapshot(t *testing.T) {
	tests := []struct {
		name    string
		symlink bool
		wantErr assert.ErrorAssertionFunc
	}{
		{name: "regular file", wantErr: assert.NoError},
		{name: "symlink", symlink: true, wantErr: assert.Error},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config")
			require.NoError(t, os.WriteFile(path, []byte("value\n"), 0640))
			if tt.symlink {
				link := filepath.Join(dir, "link")
				require.NoError(t, os.Symlink(path, link))
				path = link
			}
			_, err := snapshot(path, uint32(os.Geteuid()))
			tt.wantErr(t, err)
		})
	}
}

func TestFileValidationAndBackup(t *testing.T) {
	const original = "previous value\n"
	const replacement = "valid replacement\n"
	validationFailed := errors.New("validation failed")
	tests := []struct {
		name          string
		replacement   string
		validationErr error
		want          string
		wantBackups   []string
		wantErr       assert.ErrorAssertionFunc
	}{
		{
			name:          "invalid replacement",
			replacement:   "invalid",
			validationErr: validationFailed,
			want:          original,
			wantErr:       errorIs(validationFailed),
		},
		{
			name:        "valid replacement",
			replacement: replacement,
			want:        replacement,
			wantBackups: []string{original},
			wantErr:     assert.NoError,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config")
			require.NoError(t, os.WriteFile(path, []byte(original), 0640))
			file, err := snapshot(path, uint32(os.Geteuid()))
			require.NoError(t, err)

			err = file.write([]byte(tt.replacement), 0600, true, func(string) error {
				return tt.validationErr
			})
			tt.wantErr(t, err)

			got, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(got))

			info, err := os.Stat(path)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0640), info.Mode().Perm())

			copies, err := filepath.Glob(path + ".vpsetuper-backup.*")
			require.NoError(t, err)
			require.Len(t, copies, len(tt.wantBackups))
			for i, copy := range copies {
				data, err := os.ReadFile(copy)
				require.NoError(t, err)
				assert.Equal(t, tt.wantBackups[i], string(data))
			}
		})
	}
}

func TestEditZshrc(t *testing.T) {
	const input = "  # " + defaultPathExport + "\nplugins=(git)\nsource \"$ZSH/oh-my-zsh.sh\"\nZSH_THEME='old' # note\n"
	const updated = "  " + defaultPathExport + "\nplugins=(git)\nexport ZSH=\"$HOME/.oh-my-zsh\"\nZSH_THEME=\"alanpeabody\" # note\nsource \"$ZSH/oh-my-zsh.sh\"\n"
	const customPath = "export PATH=/opt/bin:$PATH\n"

	tests := []struct {
		name    string
		input   string
		want    string
		wantErr assert.ErrorAssertionFunc
	}{
		{name: "path and theme", input: input, want: updated, wantErr: assert.NoError},
		{name: "already configured", input: updated, want: updated, wantErr: assert.NoError},
		{
			name:    "custom path",
			input:   customPath,
			want:    customPath + "export ZSH=\"$HOME/.oh-my-zsh\"\nZSH_THEME=\"alanpeabody\"\nsource \"$ZSH/oh-my-zsh.sh\"\n",
			wantErr: assert.NoError,
		},
		{name: "duplicate theme", input: "ZSH_THEME=a\nZSH_THEME=b\n", wantErr: assert.Error},
		{name: "ambiguous source", input: "echo hello; source \"$ZSH/oh-my-zsh.sh\"\n", wantErr: assert.Error},
	}
	layout := zshLayout{home: "/home/operator", dotdir: "/home/operator", zshDir: "/home/operator/.oh-my-zsh"}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _, err := editZshrc(tt.input, layout)
			tt.wantErr(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestDockerSources(t *testing.T) {
	const uri = "https://download.docker.com/linux/debian"
	const key = "/etc/apt/keyrings/docker.asc"
	const deb822 = "Types: deb\nURIs: " + uri + "\nSuites: bookworm\nComponents:\n stable\nArchitectures: arm64\nSigned-By: " + key + "\n"
	const list = "deb [arch=arm64 signed-by=" + key + "] " + uri + "/ bookworm stable"
	tests := []struct {
		name  string
		input string
		parse func(string, string) []aptSource
	}{
		{name: "deb822", input: deb822 + "\n" + deb822 + "Enabled: no\n", parse: parseDeb822},
		{name: "one line", input: list, parse: parseSourceList},
	}
	want := []aptSource{{
		path:       "test",
		uri:        uri,
		key:        key,
		suites:     []string{"bookworm"},
		components: []string{"stable"},
		arches:     []string{"arm64"},
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, want, tt.parse("test", tt.input))
		})
	}
}
