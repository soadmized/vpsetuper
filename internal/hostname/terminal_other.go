//go:build !linux

package hostname

import (
	"os"
)

func isTerminal(*os.File) bool { return false }
