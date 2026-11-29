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
	// Its group or every user can rewrite it, so it is no more the owner's than theirs
	if info.Mode().Perm()&0o022 != 0 {
		return wrapError(ErrFileAccess, fmt.Errorf("config file is writable by its group or every user"))
	}
	return nil
}
