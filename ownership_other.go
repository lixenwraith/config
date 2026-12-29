//go:build !unix

package config

import (
	"errors"
	"io/fs"
	"os"
	"time"
)

const (
	openNonBlock = 0
	systemDirs   = false
	walkLinks    = false // the system resolves the links on a store's way, junctions too
)

var errNoOwners = wrapError(ErrFileAccess, errors.New("file ownership cannot be checked on this platform"))

func checkFileOwner(os.FileInfo, *writer) error { return errNoOwners }
func checkFileMode(fs.FileMode) error           { return errNoOwners }

// checkPerm fails where asked: a mode here says nothing of other users
func checkPerm(_, refuse fs.FileMode) error {
	if refuse != 0 {
		return errNoOwners
	}
	return nil
}

// A host that tells no owner keeps none, tells no time an inode changed, and
// says what it refuses when written to
func owner(os.FileInfo) (uid, gid uint32, ok bool)   { return 0, 0, false }
func changedAt(os.FileInfo) time.Time                { return time.Time{} }
func keepOwner(*os.File, os.FileInfo, *writer) error { return nil }
func dirWritable(string) error                       { return nil }
