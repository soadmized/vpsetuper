package zsh

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/soadmized/vpsetuper/internal/account"
	"github.com/soadmized/vpsetuper/internal/command"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBashrcWithGoPath(t *testing.T) {
	t.Parallel()

	const export = "export PATH=\"$PATH:$HOME/go/bin\"\n"

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "empty", want: export},
		{name: "existing config", input: "alias ll='ls -l'\n", want: "alias ll='ls -l'\n\n" + export},
		{name: "no final newline", input: "# custom", want: "# custom\n\n" + export},
		{name: "already configured", input: export + "# custom\n", want: export + "# custom\n"},
		{name: "commented export", input: "# " + export, want: "# " + export + "\n" + export},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, bashrcWithGoPath(tt.input))
		})
	}
}

func TestInstallOhMyZsh(t *testing.T) {
	t.Parallel()

	const (
		fetch    = "fetch"
		revParse = "rev-parse"
	)

	tests := []struct {
		name     string
		revision string
		want     []string
		wantErr  assert.ErrorAssertionFunc
	}{
		{name: "pinned checkout", revision: ohMyZshCommit, want: []string{"init", fetch, revParse, "checkout"}, wantErr: assert.NoError},
		{name: "unexpected revision", revision: "unexpected", want: []string{"init", fetch, revParse}, wantErr: assert.Error},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			target := filepath.Join(t.TempDir(), ".oh-my-zsh")

			var calls []string

			run := func(_ context.Context, spec command.Spec) (string, error) {
				require.Equal(t, "git", spec.Name)

				const commandIndex = 6

				calls = append(calls, spec.Args[commandIndex])

				switch spec.Args[commandIndex] {
				case fetch:
					assert.Equal(t, ohMyZshCommit, spec.Args[len(spec.Args)-1])
				case revParse:
					return tt.revision + "\n", nil
				case "checkout":
					for _, name := range []string{ohMyZshScript, ohMyZshTheme, zshrcTemplate} {
						path := filepath.Join(spec.Args[1], name)
						require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
						require.NoError(t, os.WriteFile(path, nil, 0600))
					}
				}

				return "", nil
			}
			err := installOhMyZsh(t.Context(), run, account.EffectiveUID(), target)
			tt.wantErr(t, err)
			assert.Equal(t, tt.want, calls)

			if err == nil {
				assert.FileExists(t, filepath.Join(target, ohMyZshScript))
			} else {
				assert.NoDirExists(t, target)
			}
		})
	}
}
