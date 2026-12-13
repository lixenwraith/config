//go:build !unix

package config

import (
	"errors"
	"os"
)

const (
	openNonBlock = 0
	systemDirs   = false
)

func checkFileOwner(os.FileInfo) error {
	return wrapError(ErrFileAccess, errors.New("file ownership cannot be checked on this platform"))
}

// A host that tells no owner keeps none, and says what it refuses when written to
func owner(os.FileInfo) (uid uint32, ok bool) { return 0, false }
func keepOwner(*os.File, os.FileInfo) error   { return nil }
func dirWritable(string) error                { return nil }
