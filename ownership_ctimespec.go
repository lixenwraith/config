//go:build darwin || freebsd || netbsd

package config

import "syscall"

// changeTime is the inode's change time where the system names it Ctimespec
func changeTime(stat *syscall.Stat_t) (sec, nsec int64) { return stat.Ctimespec.Unix() }
