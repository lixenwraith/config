//go:build linux || darwin || dragonfly || freebsd || netbsd || openbsd

package config

import (
	"os"
	"syscall"
	"time"
)

// lockDir takes dir's exclusive lock, trying every 10 ms up to wait, then fails
// with ErrStoreBusy; the system frees it when the process ends. A directory that
// cannot be opened, or a file system that locks none, is left unlocked.
func lockDir(dir *os.Root, wait time.Duration) (unlock func(), err error) {
	d, err := dir.Open(".")
	if err != nil {
		return func() {}, nil
	}
	for deadline := time.Now().Add(wait); ; time.Sleep(10 * time.Millisecond) {
		switch err := syscall.Flock(int(d.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); {
		case err == nil:
			return func() { d.Close() }, nil
		case err == syscall.EINTR:
		case err != syscall.EWOULDBLOCK:
			d.Close()
			return func() {}, nil
		case !time.Now().Before(deadline):
			d.Close()
			return nil, ErrStoreBusy
		}
	}
}
