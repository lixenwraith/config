//go:build unix

package config

import (
	"fmt"
	"os"
	"syscall"
)

const openNonBlock = syscall.O_NONBLOCK

func checkFileOwner(info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) {
		return wrapError(ErrFileAccess, fmt.Errorf("config file is not owned by current user"))
	}
	// Every user can rewrite it, so it is no more the owner's than another's
	if info.Mode().Perm()&0o002 != 0 {
		return wrapError(ErrFileAccess, fmt.Errorf("config file is writable by every user"))
	}
	return nil
}
