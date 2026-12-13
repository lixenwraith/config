//go:build unix

package config

import (
	"os"
	"syscall"
)

const openNonBlock = syscall.O_NONBLOCK

// Discovery searches the system directories: here /etc is one
const systemDirs = true

func checkFileOwner(info os.FileInfo) error {
	uid, ok := owner(info)
	// Root's file is as trusted as the user's own: root can rewrite either
	if !ok || uid != 0 && uid != uint32(os.Geteuid()) {
		return ErrFileOwner
	}
	// Its group or every user can rewrite it, so it is no more the owner's than theirs
	if info.Mode().Perm()&0o022 != 0 {
		return ErrFileMode
	}
	return nil
}

func owner(info os.FileInfo) (uid uint32, ok bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return stat.Uid, true
}

// keepOwner gives f the owner and group of held, the file it replaces. Another
// user's file the writer cannot leave theirs fails; its own keeps the group as
// far as the writer may.
func keepOwner(f *os.File, held os.FileInfo) error {
	stat, ok := held.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	if err := f.Chown(int(stat.Uid), int(stat.Gid)); err != nil && int(stat.Uid) != os.Geteuid() {
		return errOwnerLost
	}
	return nil
}

// dirWritable asks the system whether the user may make a file in dir
func dirWritable(dir string) error {
	const write, search = 2, 1
	return syscall.Access(dir, write|search)
}
