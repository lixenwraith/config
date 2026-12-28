//go:build aix || dragonfly || linux || openbsd || solaris

package config

import "syscall"

// changeTime is the inode's change time where the system names it Ctim
func changeTime(stat *syscall.Stat_t) (sec, nsec int64) { return stat.Ctim.Unix() }
