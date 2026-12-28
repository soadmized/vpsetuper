package docker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/soadmized/vpsetuper/internal/command"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLocalDockerSocket(t *testing.T) {
	t.Parallel()

	const customSocket = "/run/custom/docker.sock"

	const socketActivation = "-H fd://"

	tests := []struct {
		name      string
		hostFlags string
		config    string
		socket    string
		want      string
		wantErr   assert.ErrorAssertionFunc
	}{
		{
			name: "default activation", hostFlags: socketActivation, socket: "Listen=/run/docker.sock (Stream)",
			want: "/run/docker.sock", wantErr: assert.NoError,
		},
		{
			name: "custom activation", hostFlags: "-Hfd://",
			socket: "Listen=127.0.0.1:2376 (Stream)\nListen=" + customSocket + " (Stream)",
			want:   customSocket, wantErr: assert.NoError,
		},
		{
			name: "explicit unix", hostFlags: "--host=unix://" + customSocket,
			want: customSocket, wantErr: assert.NoError,
		},
		{
			name: "daemon file", config: `{"hosts":["unix://` + customSocket + `"]}`,
			want: customSocket, wantErr: assert.NoError,
		},
		{name: "implicit default", want: defaultDockerSocket, wantErr: assert.NoError},
		{name: "tcp only", hostFlags: "--host tcp://127.0.0.1:2376", wantErr: assert.Error},
		{name: "missing activation", hostFlags: socketActivation, socket: "LoadState=" + unitNotFound, wantErr: assert.Error},
		{
			name: "duplicate configuration", hostFlags: socketActivation, config: `{"hosts":["unix://` + customSocket + `"]}`,
			wantErr: assert.Error,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			config := filepath.Join(t.TempDir(), "daemon.json")
			if tt.config != "" {
				require.NoError(t, os.WriteFile(config, []byte(tt.config), 0600))
			}

			run := func(_ context.Context, spec command.Spec) (string, error) {
				switch spec.Args[len(spec.Args)-1] {
				case dockerService:
					return fmt.Sprintf(
						"LoadState=loaded\nExecStart={ path=/usr/bin/dockerd ; argv[]=/usr/bin/dockerd --config-file %s %s ; }\n",
						config, tt.hostFlags,
					), nil
				case dockerSocketUnit:
					if strings.HasPrefix(tt.socket, "LoadState=") {
						return tt.socket + "\n", nil
					}

					return "LoadState=loaded\n" + tt.socket + "\n", nil
				default:
					t.Fatalf("unexpected command %s %v", spec.Name, spec.Args)

					return "", nil
				}
			}

			installer := Installer{run: run}
			got, err := installer.localDockerSocket(t.Context())
			tt.wantErr(t, err)
			assert.Equal(t, tt.want, got)

			if err == nil {
				assert.Contains(t, dockerCommand("/tmp/docker-config", got, "version").Args, "unix://"+got)
			}
		})
	}
}
