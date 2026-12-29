//go:build unix

package config

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"syscall"
	"time"
)

const openNonBlock = syscall.O_NONBLOCK

// Discovery searches the system directories: here /etc is one
const systemDirs = true

// A store's walk reads each link on its way itself, to judge who may have chosen it
const walkLinks = true

func checkFileOwner(info os.FileInfo, who *writer) error {
	uid, _, ok := owner(info)
	// Root's file is as trusted as the user's own: root can rewrite either
	if !ok || uid != 0 && int(uid) != who.euid() {
		return ErrFileOwner
	}
	return checkFileMode(info.Mode())
}

// checkFileMode refuses a file its group or every user can rewrite: it is no
// more the owner's than theirs
func checkFileMode(mode fs.FileMode) error {
	if mode.Perm()&0o022 != 0 {
		return ErrFileMode
	}
	return nil
}

// checkPerm refuses a mode holding a permission bit of refuse, saying who may do
// what with the file
func checkPerm(mode, refuse fs.FileMode) error {
	bad := mode.Perm() & refuse & 0o077
	if bad == 0 {
		return nil
	}
	who := "the file's group or others"
	switch {
	case bad&0o070 == 0:
		who = "others"
	case bad&0o007 == 0:
		who = "the file's group"
	}
	var may []string
	for i, verb := range []string{"read", "write", "run"} {
		if bad&(0o044>>i) != 0 {
			may = append(may, verb)
		}
	}
	return wrapError(ErrFileMode, errors.New(who+" may "+strings.Join(may, " or ")+" it"))
}

func owner(info os.FileInfo) (uid, gid uint32, ok bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return stat.Uid, stat.Gid, true
}

// changedAt is when the system last changed the file's inode: no writer sets
// that time, so one that puts the modification time back still moves it
func changedAt(info os.FileInfo) time.Time {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return time.Time{}
	}
	return time.Unix(changeTime(stat))
}

// keepOwner gives f, which who made, the owner and group of held, the file it
// replaces. Another user's file the writer cannot leave theirs fails; its own
// keeps the group as far as the writer may.
func keepOwner(f *os.File, held os.FileInfo, who *writer) error {
	uid, gid, ok := owner(held)
	if !ok {
		return nil
	}
	if err := f.Chown(int(uid), int(gid)); err != nil && int(uid) != who.euid() {
		return errOwnerLost
	}
	return nil
}

// dirWritable asks the system whether the user may make a file in dir
func dirWritable(dir string) error {
	const write, search = 2, 1
	return syscall.Access(dir, write|search)
}
