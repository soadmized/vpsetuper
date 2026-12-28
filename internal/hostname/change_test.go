package hostname

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/soadmized/vpsetuper/internal/account"
	"github.com/soadmized/vpsetuper/internal/command"
	"github.com/soadmized/vpsetuper/internal/fileutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHostnameChangeResumes(t *testing.T) {
	t.Parallel()

	const (
		staged = "127.0.1.1\tvps.example vps old.example old keep\n"
		final  = "127.0.1.1\tvps.example vps keep\n"
	)

	tests := []struct {
		name        string
		retryStatic string
		retryKernel string
		want        int
	}{
		{name: "before switch", retryStatic: testOldHostname, retryKernel: testOldHostname, want: 1},
		{name: "after static switch", retryStatic: testHostname, retryKernel: testOldHostname, want: 1},
		{name: "after full switch", retryStatic: testHostname, retryKernel: testHostname},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			hosts := filepath.Join(dir, "hosts")
			journal := filepath.Join(dir, "pending.json")

			require.NoError(t, os.WriteFile(hosts, []byte("127.0.1.1 old.example old keep\n"), 0600))

			change := newTestHostnameChange(t, hosts, journal, testOldHostname, testOldHostname)
			failure := errors.New("hostnamectl interrupted")
			run := func(_ context.Context, call command.Spec) (string, error) {
				assert.Equal(t, "hostnamectl", call.Name)
				assert.Equal(t, testHostname, call.Args[len(call.Args)-1])
				assert.Equal(t, staged, readTestHosts(t, hosts))

				return "", failure
			}
			verify := func(target string) error {
				assert.Equal(t, testHostname, target)

				return nil
			}
			require.Error(t, change.apply(t.Context(), run, verify))
			require.FileExists(t, journal)
			assert.Equal(t, staged, readTestHosts(t, hosts))

			change = newTestHostnameChange(t, hosts, journal, tt.retryStatic, tt.retryKernel)
			calls := 0
			finish := func(ctx context.Context, call command.Spec) (string, error) {
				calls++
				failure = nil

				return run(ctx, call)
			}
			require.NoError(t, change.apply(t.Context(), finish, verify))
			assert.Equal(t, tt.want, calls)
			assert.Equal(t, final, readTestHosts(t, hosts))
			assert.NoFileExists(t, journal)
		})
	}
}

func newTestHostnameChange(t *testing.T, hosts, journal, static, current string) Change {
	t.Helper()

	snapshot, err := fileutil.Read(hosts, account.EffectiveUID())
	require.NoError(t, err)

	record, plan, err := readHostnamePlan(journal, hostnamePlan{
		Target: testHostname, PreviousStatic: static, PreviousCurrent: current,
	})
	require.NoError(t, err)

	mappings, err := updateHosts(snapshot.Text(), plan.PreviousStatic, plan.PreviousCurrent, testHostname)
	require.NoError(t, err)

	return Change{journal: record, plan: plan, static: static, current: current, hosts: snapshot, mappings: mappings}
}

func readTestHosts(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	return string(data)
}
