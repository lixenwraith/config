package config

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// An inotify event tells when it names the file, its letters in any case, or
// nothing: the file or the directory itself, or a queue that overflowed. Another
// name tells nothing, in either byte order; a cut event tells.
func TestInotifyTellsTheFilesEventsAlone(t *testing.T) {
	type event struct {
		mask uint32
		name string
	}
	for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		raw := func(events ...event) (out []byte) {
			for _, e := range events {
				name := make([]byte, (len(e.name)+16)/16*16) // padded with NULs, one at least
				if copy(name, e.name); e.name == "" {
					name = nil
				}
				head := make([]byte, syscall.SizeofInotifyEvent)
				order.PutUint32(head[0:], 7)
				order.PutUint32(head[4:], e.mask)
				order.PutUint32(head[12:], uint32(len(name)))
				out = append(append(out, head...), name...)
			}
			return out
		}
		other := event{syscall.IN_CREATE, "config.toml.tmp"}
		for name, tc := range map[string]struct {
			events []byte
			tells  bool
		}{
			"nothing read":             {nil, false},
			"the file's name":          {raw(event{syscall.IN_MOVED_TO, "config.toml"}), true},
			"its name in another case": {raw(event{syscall.IN_CREATE, "Config.TOML"}), true},
			"another name":             {raw(other), false},
			"a sign in another case":   {raw(event{syscall.IN_CREATE, "config\x0etoml"}), false},
			"a directory of its name":  {raw(event{syscall.IN_CREATE | syscall.IN_ISDIR, "config.toml"}), true},
			"a longer name":            {raw(event{syscall.IN_DELETE, "config.toml.d-and-then-some-more"}), false},
			"the file itself":          {raw(event{syscall.IN_MODIFY, ""}), true},
			"the directory itself":     {raw(event{syscall.IN_MOVE_SELF, ""}), true},
			"the end of a watch":       {raw(event{syscall.IN_IGNORED, ""}), true},
			"an overflow":              {raw(event{syscall.IN_Q_OVERFLOW, ""}), true},
			"its name after others":    {raw(other, other, event{syscall.IN_ATTRIB, "config.toml"}), true},
			"others alone":             {raw(other, other), false},
			"an event cut short":       {raw(other, other)[:40], true},
			"a name cut short":         {raw(other, other)[:52], true},
		} {
			if inotifyTells(tc.events, []byte("config.toml")) != tc.tells {
				t.Errorf("%v, %s: tells %v", order, name, !tc.tells)
			}
		}
	}
}

// Other names made, written, renamed and removed in the file's directory wake
// no poll: their events are read and dropped
func TestOtherNamesInTheDirectoryWakeNoPoll(t *testing.T) {
	systemReports(t)
	c, path := watcherFixture(t)
	_, polls := notifiedWatcher(t, c, path, nil)
	rested(t, polls)
	before := polls.Load()
	for i := range 20 {
		other := filepath.Join(filepath.Dir(path), "other.toml")
		writeTestFile(t, other, []byte{byte(i)}, 0600)
		mustNoError(t, os.Rename(other, other+".moved"))
		mustNoError(t, os.Remove(other+".moved"))
	}
	if rested(t, polls); polls.Load() != before {
		t.Fatalf("other names cost %d polls", polls.Load()-before)
	}
}
