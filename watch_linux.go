package config

import (
	"bytes"
	"os"
	"syscall"
)

// reports is one inotify instance, read through the runtime's poller: a Close
// ends a Read, and no thread waits in the system
type reports struct {
	file *os.File
	fd   int    // the file's own, for the watches added before a wait or a stop
	name []byte // the file's name in its directory, the only one whose events tell
}

// A directory tells of its names (made, removed, renamed, their attributes) and
// of its own move; a file of its content and attributes, by whatever name it was
// written, added to the directory's where a link makes the two one. The end of
// either, removed or unmounted, is told unasked.
const (
	inotifyDir  = syscall.IN_CREATE | syscall.IN_DELETE | syscall.IN_MOVED_FROM | syscall.IN_MOVED_TO | syscall.IN_ATTRIB | syscall.IN_MOVE_SELF
	inotifyFile = syscall.IN_MODIFY | syscall.IN_ATTRIB | syscall.IN_MOVE_SELF | syscall.IN_MASK_ADD
)

func openReports(name string) (*reports, error) {
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC | syscall.IN_NONBLOCK)
	if err != nil {
		return nil, err
	}
	return &reports{file: os.NewFile(uintptr(fd), "inotify"), fd: fd, name: []byte(name)}, nil
}

func (r *reports) add(path string, dir bool) error {
	mask := uint32(inotifyFile)
	if dir {
		mask = inotifyDir
	}
	_, err := syscall.InotifyAddWatch(r.fd, path, mask)
	return err
}

// wait blocks until a report, true, or the stop
func (r *reports) wait() bool {
	var events [4096]byte
	for {
		n, err := r.file.Read(events[:])
		if err != nil || inotifyTells(events[:n], r.name) {
			return err == nil
		}
	}
}

// stop ends the wait and frees the instance: the system takes some 15 ms over
// one that holds a watch, which is why no poll of the watcher waits for a stop
func (r *reports) stop() { r.file.Close() }

// inotifyTells says events, as an inotify instance gives them, hold one that
// names name or names nothing: of a watched thing itself, or of a queue that
// overflowed. Bytes that are no whole event tell.
func inotifyTells(events, name []byte) bool {
	const head = syscall.SizeofInotifyEvent
	for len(events) >= head {
		// The name's length is the last four bytes of the head, in the host's order:
		// under 64 KiB, it reads the same from either end
		size := int(events[12]) | int(events[13])<<8 | int(events[14])<<8 | int(events[15])
		if size > len(events)-head {
			break
		}
		named := events[head : head+size]
		if end := bytes.IndexByte(named, 0); end >= 0 {
			named = named[:end]
		}
		if size == 0 || sameName(named, name) {
			return true
		}
		events = events[head+size:]
	}
	return len(events) != 0
}

// sameName says a is b, an ASCII letter in either case: a directory that folds
// case tells a name as its maker spelled it
func sameName(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i, c := range a {
		if low := c | 0x20; c != b[i] && (low != b[i]|0x20 || low < 'a' || low > 'z') {
			return false
		}
	}
	return true
}
