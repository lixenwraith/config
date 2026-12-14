//go:build !(linux || darwin || dragonfly || freebsd || netbsd || openbsd)

package config

import (
	"os"
	"time"
)

// lockDir takes no lock on a host config locks no directory on: an update there
// is held from this process's other updates alone
func lockDir(*os.Root, time.Duration) (unlock func(), err error) { return func() {}, nil }
