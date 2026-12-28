package zsh

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestEditZshrc(t *testing.T) {
	t.Parallel()

	const input = "  # " + defaultPathExport + "\nplugins=(git)\nsource \"$ZSH/oh-my-zsh.sh\"\nZSH_THEME='old' # note\n"

	const updated = "  " + defaultPathExport + "\nplugins=(git)\nexport ZSH=\"$HOME/.oh-my-zsh\"\n" +
		"ZSH_THEME=\"alanpeabody\" # note\nsource \"$ZSH/oh-my-zsh.sh\"\n"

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
		{name: "early return", input: "return 0\n", wantErr: assert.Error},
		{name: "quoted return", input: "'return' 0\n", wantErr: assert.Error},
		{name: "mixed quotes", input: "re\"turn\" 0\n", wantErr: assert.Error},
		{name: "escaped exit", input: "builtin \\exit 0\n", wantErr: assert.Error},
		{name: "ansi quoted return", input: "$'return' 0\n", wantErr: assert.Error},
		{name: "conditional exit", input: "if true; then exit; fi\n", wantErr: assert.Error},
	}

	layout := zshLayout{
		home: "/home/operator", dotdir: "/home/operator", zshDir: "/home/operator/.oh-my-zsh",
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, _, err := editZshrc(tt.input, layout)
			tt.wantErr(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
