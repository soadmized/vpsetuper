package docker

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestListeningUnixSockets(t *testing.T) {
	t.Parallel()

	const table = `Num       RefCount Protocol Flags    Type St Inode Path
00000001: 00000002 00000000 00010000 0001 01 100 /opt/run/containerd.sock
00000002: 00000002 00000000 00010000 0001 01 101 /run/other.sock
00000003: 00000002 00000000 00000000 0001 03 102 /opt/run/containerd.sock
00000004: 00000002 00000000 00010000 0001 01 103 /opt/with spaces/debug.sock
`

	assert.Equal(t, []string{"/opt/run/containerd.sock", "/opt/with spaces/debug.sock"},
		listeningUnixSockets(table, map[string]bool{"100": true, "102": true, "103": true}))
}
