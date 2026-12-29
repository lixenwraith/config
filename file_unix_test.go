//go:build unix

package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lixenwraith/toml"
)

// The open cannot block: a FIFO swapped in after the Stat fails at once
func TestOpenConfigNeverBlocks(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "config.toml")
	mkfifo(t, fifo)
	done := make(chan struct{})
	go func() {
		if f, err := openConfig(fifo); err == nil {
			f.Close()
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("open blocked on a FIFO without a writer")
	}
}

// mkfifo makes a FIFO with the system's tool, which every Unix has: Go has the
// call on some alone
func mkfifo(t *testing.T, path string) {
	t.Helper()
	if err := exec.Command("mkfifo", "-m", "600", path).Run(); err != nil {
		t.Skip(err)
	}
}

type ownedBy struct {
	os.FileInfo
	uid, gid uint32
}

func (o ownedBy) Sys() any { return &syscall.Stat_t{Uid: o.uid, Gid: o.gid} }

// Another user's file is ErrFileOwner, root's excepted, and an owned one its
// group or every user can write ErrFileMode, each ErrFileAccess too; unless
// EnforceFileOwnership asks, LoadFile and Build read either
func TestOwnershipRefusesOtherOwnersAndWriters(t *testing.T) {
	type C struct {
		Value int64 `toml:"value"`
	}
	path := filepath.Join(t.TempDir(), "c.toml")
	writeTestFile(t, path, []byte("value = 1\n"), 0600)
	mustNoError(t, os.Chmod(path, 0o664))
	if os.Geteuid() == 0 {
		mustNoError(t, os.Chown(path, 12345, 12345))
	}
	c := New()
	mustNoError(t, c.Register("value", int64(0)))
	_, err := NewBuilder().WithTarget(&C{}).WithFile(path).WithArgs(nil).Build()
	if mustNoError(t, err); c.LoadFile(path) != nil || c.Document() == nil {
		t.Fatalf("a file of mode 0664, another user's when root, unless asked: %v", c.LoadFile(path))
	}
	mustNoError(t, os.Chown(path, os.Geteuid(), os.Getegid()))
	c.SetSecurityOptions(SecurityOptions{EnforceFileOwnership: true})
	for _, mode := range []os.FileMode{0o666, 0o664, 0o646} {
		mustNoError(t, os.Chmod(path, mode))
		if err := c.LoadFile(path); !errors.Is(err, ErrFileMode) || !errors.Is(err, ErrFileAccess) || errors.Is(err, ErrFileOwner) {
			t.Fatalf("loaded a file of mode %o: %v", mode, err)
		}
	}
	mustNoError(t, os.Chmod(path, 0o644))
	mustNoError(t, c.LoadFile(path))
	info, err := os.Stat(path)
	mustNoError(t, err)
	if err := checkFileOwner(ownedBy{info, uint32(os.Geteuid()) + 1, 0}, new(writer)); err != ErrFileOwner || !errors.Is(err, ErrFileAccess) {
		t.Fatalf("another user's file: %v", err)
	}
	mustNoError(t, checkFileOwner(ownedBy{info, 0, 0}, new(writer)))
}

// RefusePerm refuses a file holding one of its group's or others' bits, saying who
// may do what, for a read, a store over it and a new file's Mode alike, each
// ErrFileMode; a file without them, and every file when it names none, passes
func TestRefusePermRefusesTheBitsItNames(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "c.toml")
	writeTestFile(t, path, []byte("a = 1\n"), 0600)
	for _, tc := range []struct {
		mode, refuse fs.FileMode
		want         string // "" for a file that passes
	}{
		{0600, 0o077, ""},
		{0640, 0o004, ""},
		{0644, 0, ""},
		{0644, 0o004, "others may read it"},
		{0640, 0o077, "the file's group may read it"},
		{0664, 0o077, "the file's group or others may read or write it"},
		{0701, 0o077, "others may run it"},
	} {
		mustNoError(t, os.Chmod(path, tc.mode))
		f := FileStore{Path: path, Security: SecurityOptions{RefusePerm: tc.refuse}}
		_, loadErr := f.Load()
		for op, err := range map[string]error{"load": loadErr, "writable": f.Writable(), "store": f.Store([]byte("a = 1\n"))} {
			if tc.want == "" && err != nil || tc.want != "" && (!errors.Is(err, ErrFileMode) || !errors.Is(err, ErrFileAccess) || err.Error() != tc.want) {
				t.Errorf("%s of a %o file refusing %o: %v, want %q", op, tc.mode, tc.refuse, err, tc.want)
			}
		}
	}
	made := FileStore{Path: filepath.Join(dir, "new.toml"), Mode: 0644, Security: SecurityOptions{RefusePerm: 0o077}}
	if err := made.Store([]byte("a = 1\n")); !errors.Is(err, ErrFileMode) || listed(t, dir) != " /c.toml" {
		t.Errorf("a new file of a mode refused: %v; the directory%s", err, listed(t, dir))
	}
}

// standing is what stands at path: its text, its mode, its owner and group
func standing(t *testing.T, path string) string {
	t.Helper()
	info, err := os.Lstat(path)
	mustNoError(t, err)
	data, _ := os.ReadFile(path)
	stat := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%q %v %d:%d", data, info.Mode(), stat.Uid, stat.Gid)
}

// listed names everything under dir, so a test sees what a store left there
func listed(t *testing.T, dir string) string {
	t.Helper()
	var names []string
	mustNoError(t, filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
		names = append(names, strings.TrimPrefix(path, dir))
		return err
	}))
	return strings.Join(names, " ")
}

// A store replaces the file by rename and leaves no other file: one there keeps
// its mode, its owner and its group, whatever Mode says; a new one gets Mode,
// 0600 without one, in directories made for it. Another name of the old file
// keeps the old text.
func TestStoreReplacesAFileKeepingWhatItIs(t *testing.T) {
	dir := t.TempDir()
	path, other := filepath.Join(dir, "c.toml"), filepath.Join(dir, "other.toml")
	writeTestFile(t, path, []byte("a = 1\n"), 0600)
	mustNoError(t, os.Chmod(path, 0664))
	mustNoError(t, os.Link(path, other))
	owner := fmt.Sprintf("%d:%d", os.Geteuid(), os.Getegid())
	if os.Geteuid() == 0 {
		owner = "12345:23456"
		mustNoError(t, os.Chown(path, 12345, 23456))
	}
	mustNoError(t, FileStore{Path: path, Mode: 0600}.Store([]byte("a = 2\n")))
	if got, want := standing(t, path), `"a = 2\n" -rw-rw-r-- `+owner; got != want {
		t.Errorf("the file stored over: %s, want %s", got, want)
	}
	if got, want := standing(t, other), `"a = 1\n" -rw-rw-r-- `+owner; got != want {
		t.Errorf("the old file's other name: %s, want %s", got, want)
	}
	for name, mode := range map[string]fs.FileMode{"plain": 0, "shared": 0644} {
		made := filepath.Join(dir, "new", name, "c.toml")
		mustNoError(t, FileStore{Path: made, Mode: mode}.Store([]byte("a = 3\n")))
		want := fmt.Sprintf("%q %v %d:%d", "a = 3\n", max(mode, 0600), os.Geteuid(), os.Getegid())
		if got := standing(t, made); got != want {
			t.Errorf("a new file: %s, want %s", got, want)
		}
	}
	if got, want := listed(t, dir), " /c.toml /new /new/plain /new/plain/c.toml /new/shared /new/shared/c.toml /other.toml"; got != want {
		t.Errorf("the stores left %s, want %s", got, want)
	}
}

// A store makes its missing directories DirMode, DirPermissions without one, and
// leaves one already there as it is
func TestStoreMakesItsDirectoriesDirMode(t *testing.T) {
	there := filepath.Join(t.TempDir(), "there")
	mustNoError(t, os.Mkdir(there, 0700))
	mustNoError(t, os.Chmod(there, 0750))
	as := func(mode fs.FileMode) fs.FileMode { // a directory of mode as the system makes one here
		ref := filepath.Join(t.TempDir(), "ref")
		mustNoError(t, os.Mkdir(ref, mode))
		info, err := os.Stat(ref)
		mustNoError(t, err)
		return info.Mode()
	}
	for _, tc := range []struct{ dirMode, want fs.FileMode }{{0, as(DirPermissions)}, {0700, as(0700)}} {
		deep := filepath.Join(there, fmt.Sprintf("%o", tc.dirMode), "deep")
		mustNoError(t, FileStore{Path: filepath.Join(deep, "c.toml"), DirMode: tc.dirMode}.Store([]byte("a = 1\n")))
		for _, made := range []string{deep, filepath.Dir(deep)} {
			if info, err := os.Stat(made); err != nil || info.Mode() != tc.want {
				t.Errorf("a directory made under DirMode %o is %v, %v; want %v", tc.dirMode, info.Mode(), err, tc.want)
			}
		}
	}
	if info, err := os.Stat(there); err != nil || info.Mode().Perm() != 0750 {
		t.Errorf("the directory already there is %v, %v", info.Mode(), err)
	}
}

// A store through a link writes the file the link names and leaves the link,
// through 40 links in a row too, and ".." after a directory's link climbs from
// the directory it names; a link to nothing, past 40 or to itself is refused
func TestStoreWritesTheFileALinkNames(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir()) // the walk names the path as walked
	mustNoError(t, err)
	real := filepath.Join(dir, "real", "c.toml")
	mustNoError(t, os.MkdirAll(filepath.Join(dir, "real", "deep"), 0755))
	writeTestFile(t, real, []byte("a = 1\n"), 0640)
	for name, to := range map[string]string{"link": "real/c.toml", "chain": "sub/../link", "into": "real/deep", "nowhere": "real/none.toml", "loop": "loop", "l40": "real/c.toml"} {
		mustNoError(t, os.Symlink(to, filepath.Join(dir, name)))
	}
	for i := range 40 { // l1 is 40 links from the file, l0 41
		mustNoError(t, os.Symlink(fmt.Sprintf("l%d", i+1), filepath.Join(dir, fmt.Sprintf("l%d", i))))
	}
	mustNoError(t, os.Mkdir(filepath.Join(dir, "sub"), 0755))
	before := listed(t, dir)
	for i, name := range []string{"link", "chain", "into/../c.toml", "l1"} {
		text := fmt.Sprintf("a = %d\n", i+2)
		mustNoError(t, FileStore{Path: dir + "/" + name}.Store([]byte(text))) // not joined: Join reads ".." as text
		if got, _ := os.ReadFile(real); string(got) != text {
			t.Errorf("a store through %s left the file as %q", name, got)
		}
	}
	for name, text := range map[string]string{"nowhere": "the link names no file", "loop": "follow " + filepath.Join(dir, "loop") + ": too many links", "l0": "follow " + filepath.Join(dir, "l40") + ": too many links"} {
		f := FileStore{Path: filepath.Join(dir, name)}
		if err := f.Store([]byte("a = 9\n")); !errors.Is(err, ErrFileAccess) || fmt.Sprint(err) != text || fmt.Sprint(f.Writable()) != text {
			t.Errorf("a store through %s: %v, and Writable %v, want %q", name, err, f.Writable(), text)
		}
	}
	if after := listed(t, dir); after != before {
		t.Errorf("the stores left %s, want %s", after, before)
	}
	if info, _ := os.Lstat(real); info.Mode() != 0640 {
		t.Errorf("the file's mode is %v", info.Mode())
	}
}

// A store follows root's and the writer's links where no other user may change
// them (a group of the writer's own counts as none, unless the writer is root),
// and as that user's where one other alone may; where another may, only that
// user's, and anywhere a link of another user only to what they own. Another
// user's file is replaced only by a writer that can leave it theirs.
func TestStoreKeepsToOneOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.toml")
	writeTestFile(t, path, []byte("a = 1\n"), 0600)
	mustNoError(t, os.Chmod(path, 0664))
	info, err := os.Lstat(path)
	mustNoError(t, err)
	me := uint32(os.Geteuid())
	var theirs error // root leaves a file its owner's; another writer could not
	if me != 0 {
		theirs = errOwnerLost
	}
	for name, tc := range map[string]struct {
		store FileStore
		file  uint32
		want  error
	}{
		"own file":                {FileStore{}, me, nil},
		"another's file":          {FileStore{}, me + 1, theirs},
		"a file others may write": {FileStore{Security: SecurityOptions{EnforceFileOwnership: true}}, me, ErrFileMode},
	} {
		if err := tc.store.refuses(filepath.Dir(path), ownedBy{info, tc.file, 0}, new(writer)); !errors.Is(err, tc.want) || err == nil != (tc.want == nil) {
			t.Errorf("%s: refused as %v, want %v", name, err, tc.want)
		}
	}
	// info, mode 0664, stands for a directory: a writer is judged as the user it holds, whoever runs the test
	for _, tc := range []struct {
		uid, gid int
		group    uint32
		want     bool
	}{{1000, 100, 100, true}, {1000, 100, 101, false}, {0, 0, 0, false}} {
		who := &writer{uid: tc.uid, gid: tc.gid, hasUser: true, hasGroup: true}
		if who.holds(ownedBy{info, uint32(tc.uid), tc.group}, nil) != tc.want {
			t.Errorf("the directory of writer %d its group %d may write held: %v", tc.uid, tc.group, !tc.want)
		}
	}
	dir, err := filepath.EvalSymlinks(t.TempDir()) // the walk names the path as walked
	mustNoError(t, err)
	at := func(name string) string { return filepath.Join(dir, name) }
	// The writer's own link where another user may put one is refused, whoever writes
	for name, mode := range map[string]fs.FileMode{"to": 0755, "open": 0777, "sticky": 0777 | fs.ModeSticky} {
		mustNoError(t, os.Mkdir(at(name), 0700))
		mustNoError(t, os.Chmod(at(name), mode))
	}
	for _, name := range []string{"open/l", "sticky/l"} {
		mustNoError(t, os.Symlink("../to", at(name)))
		if err := (FileStore{Path: at(name + "/n.toml")}).Store([]byte("a = 2\n")); !errors.Is(err, ErrFileOwner) || listed(t, at("to")) != "" {
			t.Errorf("a store through the writer's %s: %v; the directory it names%s", name, err, listed(t, at("to")))
		}
	}
	if me != 0 {
		return // the rest needs the directories and links of three users: run as root
	}
	const x, y = 65534, 12345
	for _, d := range []struct {
		name string
		uid  int
		mode fs.FileMode
	}{{"etc", 0, 0755}, {"etc/app", 0, 0755}, {"x", x, 0755}, {"x/mine", x, 0755}, {"y", y, 0700}, {"group", 0, 0775}, {"xg", x, 0775}, {"xo", x, 0757}} {
		mustNoError(t, os.Mkdir(at(d.name), 0700))
		mustNoError(t, os.Chmod(at(d.name), d.mode))
		mustNoError(t, os.Chown(at(d.name), d.uid, d.uid))
	}
	writeTestFile(t, at("etc/root.toml"), []byte("r = 1\n"), 0644)
	writeTestFile(t, at("y/y.toml"), []byte("y = 1\n"), 0600)
	mustNoError(t, os.Chown(at("y/y.toml"), y, y))
	for _, l := range []struct {
		name, to string
		uid      int
	}{
		{"x/a.toml", "../y/y.toml", x}, {"x/b", "../y", x}, {"x/c", "../etc/app", x}, {"x/d", "../etc", x},
		{"x/own", "mine", x}, {"y/l.toml", "y.toml", y}, {"x/theirs", "../y", y}, {"x/rooted", "../etc", 0}, {"x/ours", "mine", 0},
		{"group/l", "../etc", 0}, {"etc/svc", "../x", 0}, {"etc/yours", "../y/y.toml", 0}, {"etc/tmp", "../sticky", 0}, {"xg/l", "../x", 0}, {"xo/l", "../x", 0},
	} {
		mustNoError(t, os.Symlink(l.to, at(l.name)))
		mustNoError(t, os.Lchown(at(l.name), l.uid, l.uid))
	}
	before := listed(t, dir)
	for _, name := range []string{"x/a.toml", "x/b/y.toml", "x/c/app.toml", "x/d/root.toml", "x/theirs/n.toml", "x/rooted/n.toml", "group/l/n.toml", "xg/l/n.toml", "xo/l/n.toml"} {
		if err := (FileStore{Path: at(name)}).Store([]byte("a = 2\n")); !errors.Is(err, ErrFileOwner) || !errors.Is(err, ErrFileAccess) || listed(t, dir) != before {
			t.Errorf("a store of %s: %v; the directory%s", name, err, listed(t, dir))
		}
	}
	err = Update(FileStore{Path: at("x/c/made/by/c.toml")}, func([]byte) ([]byte, error) { return []byte("a = 2\n"), nil })
	if want := "follow " + at("x/c") + ": a link and what it names belong to different users"; fmt.Sprint(err) != want || listed(t, dir) != before {
		t.Errorf("an update through another user's link to root's directory: %v, want %s; the directory%s", err, want, listed(t, dir))
	}
	for _, tc := range []struct{ name, lands, want string }{
		{"x/own/o.toml", "x/mine/o.toml", "0:0"},
		{"x/ours/r.toml", "x/mine/r.toml", "0:0"},
		{"y/l.toml", "y/y.toml", "12345:12345"},
		{"etc/svc/s.toml", "x/s.toml", "0:0"},
		{"etc/yours", "y/y.toml", "12345:12345"},
		{"etc/tmp/t.toml", "sticky/t.toml", "0:0"},
	} {
		mustNoError(t, FileStore{Path: at(tc.name)}.Store([]byte("a = 3\n")))
		if got, want := standing(t, at(tc.lands)), `"a = 3\n" -rw------- `+tc.want; got != want {
			t.Errorf("a store of %s: %s %s, want %s", tc.name, tc.lands, got, want)
		}
	}
}

// Where the owner cannot be kept, a file is the writer's own, and its store
// goes on, by the user the store call runs as: the process is not asked again
func TestKeepOwnerJudgesByTheCallsUser(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.toml")
	writeTestFile(t, path, nil, 0600)
	info, err := os.Lstat(path)
	mustNoError(t, err)
	closed, err := os.Open(path)
	mustNoError(t, err)
	mustNoError(t, closed.Close()) // no chown of it succeeds, whoever runs the test
	call := uint32(os.Geteuid()) + 7
	who := &writer{uid: int(call), hasUser: true}
	for name, tc := range map[string]struct {
		file uint32
		want error
	}{"the call's user's file": {call, nil}, "the process's user's file": {call - 7, errOwnerLost}} {
		if err := keepOwner(closed, ownedBy{info, tc.file, 0}, who); err != tc.want {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
}

// A store writes only in the directories it checked and over the file it
// checked: a directory or a FIFO swapped in for one, and a file moved in after
// the checks, or gone since, are found, and no open of them blocks. A climb from
// a directory held holds the one above; Update writes only over the file it
// loaded, or where none was, reading and editing again one replaced meanwhile.
func TestStoreWritesOnlyOverTheFileItChecked(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir) // a climb from "." is the cwd's, which another user may move
	checked, moved := filepath.Join(dir, "checked.toml"), filepath.Join(dir, "moved.toml")
	writeTestFile(t, checked, []byte("a = 1\n"), 0600)
	writeTestFile(t, moved, []byte("a = 2\n"), 0600)
	mustNoError(t, os.Mkdir(filepath.Join(dir, "sub"), 0755))
	mkfifo(t, filepath.Join(dir, "fifo"))
	held, err := os.Lstat(checked)
	mustNoError(t, err)
	start, err := begin(".")
	mustNoError(t, err)
	at, err := start.at()
	mustNoError(t, err)
	defer at.close()
	before := listed(t, dir)
	for _, name := range []string{"sub", "fifo"} {
		done := make(chan error, 1)
		go func() {
			d, err := at.open(name, start.info)
			d.close()
			done <- err
		}()
		select {
		case err := <-done:
			if err != ErrStoreChanged {
				t.Errorf("%s opened where another directory was seen: %v", name, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("the open of %s blocked", name)
		}
	}
	for name, tc := range map[string]place{
		"another file":          {dirAt: at, file: "moved.toml", held: held},
		"a file where none was": {dirAt: at, file: "moved.toml"},
		"none where a file was": {dirAt: at, file: "gone.toml", held: held},
	} {
		if err := (FileStore{}).replace(&tc, []byte("a = 3\n"), new(writer)); err != ErrStoreChanged || !errors.Is(err, ErrFileAccess) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got, _ := os.ReadFile(moved); string(got) != "a = 2\n" || listed(t, dir) != before {
		t.Errorf("the file moved in holds %q; the directory%s", got, listed(t, dir))
	}
	mustNoError(t, FileStore{}.replace(&place{dirAt: at, file: "checked.toml", held: held}, []byte("a = 3\n"), new(writer)))
	if up, err := at.up(new(writer)); err != nil || up.root == nil {
		t.Errorf("a climb from a directory held went by its path: %v", err)
	} else {
		up.close()
	}
	// Its link re-pointed under it, an update reads the file named now and edits that
	mustNoError(t, os.Symlink("checked.toml", "link.toml"))
	var read []string
	err = Update(FileStore{Path: "link.toml"}, func(old []byte) ([]byte, error) {
		if read = append(read, string(old)); len(read) == 1 {
			mustNoError(t, os.Remove("link.toml"))
			mustNoError(t, os.Symlink("moved.toml", "link.toml"))
		}
		return append(old, "b = 4\n"...), nil
	})
	was, _ := os.ReadFile(checked)
	if got, _ := os.ReadFile(moved); err != nil || string(got) != "a = 2\nb = 4\n" || string(was) != "a = 3\n" || len(read) != 2 {
		t.Errorf("an update its link was re-pointed under: %v after reading %q; the files hold %q and %q", err, read, was, got)
	}
	// Replaced by rename, or removed and made in turn, under each try: given up, nothing stored
	for name, renamed := range map[string]bool{"made.toml": true, "checked.toml": false} {
		edits := 0
		err = Update(FileStore{Path: name}, func(old []byte) ([]byte, error) {
			switch edits++; {
			case renamed:
				mustNoError(t, os.WriteFile("next", fmt.Appendf(nil, "a = %d\n", edits), 0600))
				mustNoError(t, os.Rename("next", name))
			case old != nil:
				mustNoError(t, os.Remove(name))
			default:
				mustNoError(t, os.WriteFile(name, []byte("a = 5\n"), 0600))
			}
			return []byte("a = 6\n"), nil
		})
		got, _ := os.ReadFile(name)
		if want := map[bool]string{true: "a = 3\n"}[renamed]; err != ErrStoreChanged || edits != 3 || string(got) != want {
			t.Errorf("an update its file was replaced under, %s: %v after %d edits; the file holds %q", name, err, edits, got)
		}
	}
}

// Writable refuses what Store refuses before it writes, in the same words, and
// neither writes anything: a path climbing out, what is no regular file, a file
// no one may write or a new one its load would refuse, a directory that is none,
// that the writer may not write or climbed out of before it is made, ".." after
// a link read as the system does
func TestWritableRefusesWhatStoreWould(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, name := range []string{"sub", "isdir.toml", "closed", "closed/inner", "open", "open/search", "open/search/sub"} {
		mustNoError(t, os.Mkdir(name, 0755))
	}
	mustNoError(t, os.Chmod("open", 0777))
	mustNoError(t, os.Symlink("closed/inner", "into"))
	writeTestFile(t, "readonly.toml", []byte("a = 1\n"), 0444)
	writeTestFile(t, "file", nil, 0600)
	mkfifo(t, "fifo.toml")
	mustNoError(t, os.Chmod("closed", 0555))
	t.Cleanup(func() { os.Chmod(filepath.Join(dir, "closed"), 0755) })
	before := listed(t, dir)
	climbs := SecurityOptions{PreventPathTraversal: true}
	for _, tc := range []struct {
		store FileStore
		text  string
	}{
		{FileStore{Path: "sub/../../c.toml", Security: climbs}, "path traversal above the working directory"},
		{FileStore{Path: "isdir.toml"}, "must be a regular file"},
		{FileStore{Path: "sub/"}, "must be a regular file"},
		{FileStore{Path: "fifo.toml"}, "must be a regular file"},
		{FileStore{Path: "readonly.toml"}, "the file is read-only"},
		{FileStore{Path: "new.toml", Mode: 0664, Security: SecurityOptions{EnforceFileOwnership: true}}, "the file's group or others may write it"},
		{FileStore{Path: "file/c.toml"}, "open file: not a directory"},
		{FileStore{Path: "file/new/c.toml"}, "open file: not a directory"},
		{FileStore{Path: "gone/../../c.toml"}, "open gone: no such file or directory"},
		{FileStore{Path: "closed/c.toml"}, "write closed: permission denied"},
		{FileStore{Path: "closed/new/c.toml"}, "write closed: permission denied"},
		{FileStore{Path: "into/../new/c.toml"}, "write closed: permission denied"},
	} {
		if os.Geteuid() == 0 && strings.HasSuffix(tc.text, "permission denied") {
			continue // root writes a directory whatever its mode
		}
		stored, writable := tc.store.Store([]byte("a = 2\n")), tc.store.Writable()
		if !errors.Is(stored, ErrFileAccess) || fmt.Sprint(stored) != tc.text || fmt.Sprint(writable) != tc.text {
			t.Errorf("%s: Store %v, Writable %v, want %q", tc.store.Path, stored, writable, tc.text)
		}
	}
	// A save's words start with the file, then name the directory that refused it
	c := New()
	mustNoError(t, c.Register("a", 1))
	if os.Geteuid() != 0 {
		if err := c.Save("closed/c.toml"); fmt.Sprint(err) != `config file "closed/c.toml": write closed: permission denied` {
			t.Errorf("a save into a closed directory: %v", err)
		}
	}
	// What Store would write, Writable passes, and makes none of it, through a
	// directory others may change that the writer may not read too
	mustNoError(t, os.Chmod("open/search", 0333))
	for _, path := range []string{"c.toml", "sub/new/dir/c.toml", "file", "open/search/sub/c.toml"} {
		mustNoError(t, FileStore{Path: path, Security: climbs}.Writable())
	}
	mustNoError(t, os.Chmod("open/search", 0755))
	if after := listed(t, dir); after != before {
		t.Errorf("the refusals left %s, want %s", after, before)
	}
	if err := (FileStore{Path: "c.toml", Security: SecurityOptions{MaxFileSize: 4}}).Store([]byte("a = 2\n")); !errors.Is(err, ErrFileAccess) || listed(t, dir) != before {
		t.Errorf("a store past the size limit: %v", err)
	}
}

// Update loses no write between two processes: each counts its own key of one
// file up, under the directory's lock, and every count is there at the end with
// no torn file and no temporary one
func TestUpdateLosesNoWriteBetweenProcesses(t *testing.T) {
	const updates = 100
	path, key := os.Getenv("CONFIG_TEST_UPDATE"), os.Getenv("CONFIG_TEST_KEY")
	if path != "" {
		for range updates {
			mustNoError(t, Update(FileStore{Path: path, LockWait: time.Minute}, func(old []byte) ([]byte, error) {
				counts, err := toml.NewParser(old).Parse()
				if err != nil {
					return nil, fmt.Errorf("the file reads %q: %w", old, err)
				}
				counts[key] = counts[key].(int64) + 1
				return fmt.Appendf(nil, "a = %d\nb = %d\n", counts["a"], counts["b"]), nil
			}))
		}
		return
	}
	dir := t.TempDir()
	path = filepath.Join(dir, "c.toml")
	writeTestFile(t, path, []byte("a = 0\nb = 0\n"), 0600)
	if !dirLocks(t, dir) {
		t.Skip("this host locks no directory")
	}
	exe, err := os.Executable()
	mustNoError(t, err)
	var children []*exec.Cmd
	for _, key := range []string{"a", "b"} {
		child := exec.Command(exe, "-test.run=^TestUpdateLosesNoWriteBetweenProcesses$")
		child.Env = append(os.Environ(), "CONFIG_TEST_UPDATE="+path, "CONFIG_TEST_KEY="+key)
		child.Stderr = os.Stderr
		mustNoError(t, child.Start())
		children = append(children, child)
	}
	for _, child := range children {
		mustNoError(t, child.Wait())
	}
	want := fmt.Sprintf("a = %d\nb = %d\n", updates, updates)
	if got, _ := os.ReadFile(path); string(got) != want || listed(t, dir) != " /c.toml" {
		t.Fatalf("the file holds %q, want %q; the directory%s", got, want, listed(t, dir))
	}
}

// Persist keeps what another process wrote: two processes set and persist each
// its own key of one file, time after time, and the file ends with the last
// value of both, every comment and no temporary file
func TestPersistKeepsWhatAnotherProcessWrote(t *testing.T) {
	const rounds = 60
	path, key := os.Getenv("CONFIG_TEST_PERSIST"), os.Getenv("CONFIG_TEST_KEY")
	if path != "" {
		c := documentConfig(t)
		for n := 1; n <= rounds; n++ {
			mustNoError(t, c.Set(key, n))
			mustNoError(t, c.Persist(FileStore{Path: path, LockWait: time.Minute}))
		}
		return
	}
	dir := t.TempDir()
	path = filepath.Join(dir, "c.toml")
	writeTestFile(t, path, []byte("# settings\ncell = 0 # zoom\n\n[audio]\n# ms\nbuffer_ms = 50\n"), 0600)
	if !dirLocks(t, dir) {
		t.Skip("this host locks no directory")
	}
	exe, err := os.Executable()
	mustNoError(t, err)
	var children []*exec.Cmd
	for _, key := range []string{"cell", "audio.buffer_ms"} {
		child := exec.Command(exe, "-test.run=^TestPersistKeepsWhatAnotherProcessWrote$")
		child.Env = append(os.Environ(), "CONFIG_TEST_PERSIST="+path, "CONFIG_TEST_KEY="+key)
		child.Stderr = os.Stderr
		mustNoError(t, child.Start())
		children = append(children, child)
	}
	for _, child := range children {
		mustNoError(t, child.Wait())
	}
	want := fmt.Sprintf("# settings\ncell = %d.0 # zoom\n\n[audio]\n# ms\nbuffer_ms = %d\n", rounds, rounds)
	if got, _ := os.ReadFile(path); string(got) != want || listed(t, dir) != " /c.toml" {
		t.Fatalf("the file holds %q, want %q; the directory%s", got, want, listed(t, dir))
	}
}

// dirLocks reports whether a second lock of dir is refused while the first is
// held, as it must be on Linux
func dirLocks(t *testing.T, dir string) bool {
	t.Helper()
	f := FileStore{Path: filepath.Join(dir, "c.toml"), LockWait: 30 * time.Millisecond}
	unlock, err := f.Lock()
	mustNoError(t, err)
	defer unlock()
	_, err = f.Lock()
	if err == nil && runtime.GOOS == "linux" {
		t.Fatal("a held directory was locked a second time")
	}
	return err != nil
}

// A lock that stays held ends an update as ErrStoreBusy after LockWait, with
// nothing read or stored; freed, the update goes through. The lock is the
// directory's of the file a link names, made first when it is not there.
func TestUpdateGivesUpOnAHeldLock(t *testing.T) {
	dir := t.TempDir()
	f := FileStore{Path: filepath.Join(dir, "made", "c.toml"), LockWait: 30 * time.Millisecond}
	link := FileStore{Path: filepath.Join(dir, "link.toml")}
	if !dirLocks(t, dir) {
		t.Skip("this host locks no directory")
	}
	mustNoError(t, os.Symlink(f.Path, link.Path))
	edits := 0
	edit := func([]byte) ([]byte, error) { edits++; return fmt.Appendf(nil, "a = %d\n", edits), nil }
	for _, holder := range []FileStore{f, link} {
		unlock, err := holder.Lock()
		mustNoError(t, err)
		before, start := edits, time.Now()
		if err := Update(f, edit); err != ErrStoreBusy || !errors.Is(err, ErrFileAccess) || edits != before || time.Since(start) < f.LockWait {
			t.Fatalf("an update under a held lock: %v after %v, %d edits", err, time.Since(start), edits-before)
		}
		unlock()
		mustNoError(t, Update(f, edit))
	}
	if got := listed(t, dir); edits != 2 || got != " /link.toml /made /made/c.toml" {
		t.Fatalf("after the locks were freed: %d edits, the directory%s", edits, got)
	}
}

// A load takes no lock and writes nothing: it goes through while another writer
// holds the directory's lock, by LoadFile, Build and the watcher alike, and
// leaves the directory as it was
func TestLoadNeverLocksOrWrites(t *testing.T) {
	type C struct {
		Value int64 `toml:"value"`
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "c.toml")
	writeTestFile(t, path, []byte("value = 1\n"), 0600)
	unlock, err := FileStore{Path: path}.Lock()
	mustNoError(t, err)
	defer unlock()
	mustNoError(t, os.Chmod(dir, 0555))
	defer os.Chmod(dir, 0755)
	before, err := os.Stat(dir)
	mustNoError(t, err)
	c, err := NewBuilder().WithTarget(&C{}).WithFile(path).WithEnvPrefix("QQ_").WithArgs(nil).Build()
	mustNoError(t, err)
	mustNoError(t, c.LoadFile(path))
	w := manualWatcher(t, c, path)
	w.checkAndReload(c)
	if after, _ := os.Stat(dir); !after.ModTime().Equal(before.ModTime()) || listed(t, dir) != " /c.toml" || w.handled == "" {
		t.Fatalf("the loads changed the directory:%s", listed(t, dir))
	}
}

// isolateDiscovery points every root discovery reads at empty directories under
// a temporary working directory, which it returns
func isolateDiscovery(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	t.Chdir(dir)
	t.Setenv("HOME", filepath.Join(dir, "home"))
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_CONFIG_DIRS", "")
	system := XDGSystemPaths
	XDGSystemPaths = []string{filepath.Join(dir, "local"), filepath.Join(dir, "etc")}
	t.Cleanup(func() { XDGSystemPaths = system })
	return dir
}

// A relative directory the environment names is never searched; in place of a
// relative XDG_CONFIG_HOME, XDG's default $HOME/.config is, but on macOS
func TestDiscoverySearchesNoRelativeDirectory(t *testing.T) {
	dir := isolateDiscovery(t)
	opts := DefaultDiscoveryOptions("zzdisc")
	opts.EnvVar = ""
	planted(t, "cwd", "zzdisc.toml")
	planted(t, "dirs", "rel", "zzdisc", "zzdisc.toml")
	planted(t, "dot", "zzdisc", "zzdisc.toml")
	for _, env := range [][3]string{{"rel", "", "rel"}, {"", "rel", "rel:.:"}} {
		t.Setenv("XDG_CONFIG_HOME", env[0])
		t.Setenv("HOME", env[1])
		t.Setenv("XDG_CONFIG_DIRS", env[2])
		if dir, err := os.UserConfigDir(); err == nil {
			planted(t, "user", dir, "zzdisc", "zzdisc.toml")
		}
		cfg, err := discoveryBuilder().WithFileDiscovery(opts).Build()
		if name := loadedName(t, cfg, err); name != "default" {
			t.Errorf("XDG_CONFIG_HOME=%q HOME=%q XDG_CONFIG_DIRS=%q: read the planted %s file", env[0], env[1], env[2], name)
		}
	}
	t.Setenv("XDG_CONFIG_HOME", "rel")
	t.Setenv("HOME", filepath.Join(dir, "home"))
	planted(t, "home", dir, "home", ".config", "zzdisc", "zzdisc.toml")
	want := "home"
	if runtime.GOOS == "darwin" || runtime.GOOS == "ios" {
		want = "default"
	}
	cfg, err := discoveryBuilder().WithFileDiscovery(opts).Build()
	checkEqual(t, loadedName(t, cfg, err), want)
}

func TestDiscoverySearchOrder(t *testing.T) {
	dir := isolateDiscovery(t)
	xdg := filepath.Join(dir, "xdg")
	t.Setenv("XDG_CONFIG_DIRS", "rel:"+xdg)
	user, err := os.UserConfigDir()
	mustNoError(t, err)
	opts := DefaultDiscoveryOptions("zzdisc")
	opts.Paths = []string{filepath.Join(dir, "own")}
	files := []string{
		planted(t, "own", dir, "own", "zzdisc.conf"),
		planted(t, "user", user, "zzdisc", "zzdisc.toml"),
		planted(t, "xdg", xdg, "zzdisc", "zzdisc.toml"),
		planted(t, "local", dir, "local", "zzdisc", "zzdisc.config"),
		planted(t, "etc", dir, "etc", "zzdisc", "zzdisc.toml"),
	}
	// What is no regular file is passed over, and never opened
	mustNoError(t, os.Mkdir(filepath.Join(dir, "own", "zzdisc.toml"), 0755))
	mkfifo(t, filepath.Join(user, "zzdisc", "zzdisc.conf"))
	mustNoError(t, os.Symlink(filepath.Join(dir, "own", "zzdisc.toml"), filepath.Join(xdg, "zzdisc", "zzdisc.conf")))
	for _, want := range []string{"own", "user", "xdg", "local", "etc", "default"} {
		cfg, err := discoveryBuilder().WithFileDiscovery(opts).Build()
		checkEqual(t, loadedName(t, cfg, err), want)
		if want != "default" {
			mustNoError(t, os.Remove(files[0]))
			files = files[1:]
		}
	}
}
