//go:build darwin || dragonfly || freebsd || netbsd || openbsd

package config

import (
	"os"
	"runtime"
	"sync"
	"syscall"
)

// reports is one kernel queue, with a descriptor held open for each thing
// watched. Its wait holds a thread in the system, which the write end of a
// pipe, closed, ends: closing a queue under a wait is not sure to.
type reports struct {
	queue int
	pipe  [2]int     // the queue watches the read end
	held  []*os.File // added before a wait or a stop
	mu    sync.Mutex
	ended bool // the pipe's write end is closed
	freed bool // and all the rest
}

// vnodeNotes are what a file or a directory tells of itself: written, extended,
// its attributes or links changed (a directory's names are its content), and
// removed, renamed or revoked
const vnodeNotes = syscall.NOTE_WRITE | syscall.NOTE_EXTEND | syscall.NOTE_ATTRIB | syscall.NOTE_LINK | syscall.NOTE_DELETE | syscall.NOTE_RENAME | syscall.NOTE_REVOKE

func openReports(string) (*reports, error) {
	r := &reports{queue: -1, pipe: [2]int{-1, -1}}
	// No child forked meanwhile inherits the three before they close on exec
	syscall.ForkLock.RLock()
	queue, err := syscall.Kqueue()
	if err == nil {
		r.queue = queue
		syscall.CloseOnExec(queue)
		if err = syscall.Pipe(r.pipe[:]); err == nil {
			syscall.CloseOnExec(r.pipe[0])
			syscall.CloseOnExec(r.pipe[1])
		}
	}
	syscall.ForkLock.RUnlock()
	if err == nil {
		// Level-triggered: the pipe's end stays told, whenever the wait comes
		err = r.register(r.pipe[0], syscall.EVFILT_READ, syscall.EV_ADD, 0)
	}
	if err != nil {
		r.free()
		return nil, err
	}
	return r, nil
}

func (r *reports) register(fd, filter, flags int, notes uint32) error {
	var change [1]syscall.Kevent_t
	syscall.SetKevent(&change[0], fd, filter, flags)
	change[0].Fflags = notes
	for {
		if _, err := syscall.Kevent(r.queue, change[:], nil, nil); err != syscall.EINTR {
			return err
		}
	}
}

// add opens what stands at path, a directory or, for a file, a regular file too,
// and has the queue watch it. Nothing else is opened, as a load opens none: by
// its stat, then without blocking.
func (r *reports) add(path string, dir bool) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() && (dir || !info.Mode().IsRegular()) {
		return errRegular
	}
	// macOS opens for reports alone (O_EVTONLY), which leaves the volume free to
	// be unmounted; the BSDs have no such mode
	mode := os.O_RDONLY
	if runtime.GOOS == "darwin" || runtime.GOOS == "ios" {
		mode = 0x8000
	}
	f, err := os.OpenFile(path, mode|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	r.held = append(r.held, f)
	return r.register(int(f.Fd()), syscall.EVFILT_VNODE, syscall.EV_ADD|syscall.EV_CLEAR, vnodeNotes)
}

// wait blocks until a report, true, or the stop, and frees the queue: the
// stop alone ends the wait
func (r *reports) wait() bool {
	var events [4]syscall.Kevent_t
	n, err := 0, error(syscall.EINTR)
	for err == syscall.EINTR {
		n, err = syscall.Kevent(r.queue, nil, events[:], nil)
	}
	told := err == nil
	for i := 0; i < n; i++ {
		if int(events[i].Ident) == r.pipe[0] && events[i].Filter == syscall.EVFILT_READ {
			told = false
		}
	}
	r.free()
	return told
}

func (r *reports) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.ended && r.pipe[1] >= 0 {
		syscall.Close(r.pipe[1])
	}
	r.ended = true
}

// free closes every descriptor, once: the wait's last act, or a failed open's
func (r *reports) free() {
	r.stop()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.freed {
		return
	}
	r.freed = true
	for _, f := range r.held {
		f.Close()
	}
	for _, fd := range [2]int{r.queue, r.pipe[0]} {
		if fd >= 0 {
			syscall.Close(fd)
		}
	}
}
