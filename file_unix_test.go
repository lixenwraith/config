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
	uid uint32
}

func (o ownedBy) Sys() any { return &syscall.Stat_t{Uid: o.uid} }

// Another user's file is ErrFileOwner, root's excepted, and an owned one its
// group or every user can write ErrFileMode, each ErrFileAccess too
func TestOwnershipRefusesOtherOwnersAndWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.toml")
	writeTestFile(t, path, []byte("value = 1\n"), 0600)
	c := New()
	mustNoError(t, c.Register("value", int64(0)))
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
	if err := checkFileOwner(ownedBy{info, uint32(os.Geteuid()) + 1}); err != ErrFileOwner || !errors.Is(err, ErrFileAccess) {
		t.Fatalf("another user's file: %v", err)
	}
	mustNoError(t, checkFileOwner(ownedBy{info, 0}))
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

// A store through a link writes the file the link names and leaves the link,
// through a link to a link too; a link to nothing, or to itself, is refused
func TestStoreWritesTheFileALinkNames(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real", "c.toml")
	mustNoError(t, os.Mkdir(filepath.Dir(real), 0755))
	writeTestFile(t, real, []byte("a = 1\n"), 0640)
	for name, to := range map[string]string{"link": "real/c.toml", "chain": "sub/../link", "nowhere": "real/none.toml", "loop": "loop"} {
		mustNoError(t, os.Symlink(to, filepath.Join(dir, name)))
	}
	mustNoError(t, os.Mkdir(filepath.Join(dir, "sub"), 0755))
	before := listed(t, dir)
	for i, name := range []string{"link", "chain"} {
		text := fmt.Sprintf("a = %d\n", i+2)
		mustNoError(t, FileStore{Path: filepath.Join(dir, name)}.Store([]byte(text)))
		if got, _ := os.ReadFile(real); string(got) != text {
			t.Errorf("a store through %s left the file as %q", name, got)
		}
	}
	for name, text := range map[string]string{"nowhere": "the link names no file", "loop": "too many links"} {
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

// A store follows a link only to a file of the link's owner, each link of a
// chain: a link another user planted makes no writer replace a file of theirs.
// Another user's file is replaced only by a writer that can leave it theirs.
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
		links []uint32
		want  error
	}{
		"own file":                 {FileStore{}, me, nil, nil},
		"own file, own links":      {FileStore{}, me, []uint32{me, me}, nil},
		"another's file":           {FileStore{}, me + 1, nil, theirs},
		"another's link":           {FileStore{}, me, []uint32{me + 1}, ErrFileOwner},
		"another's link in chain":  {FileStore{}, me, []uint32{me, me + 1, me}, ErrFileOwner},
		"their file by their link": {FileStore{}, me + 1, []uint32{me + 1}, theirs},
		"a file others may write":  {FileStore{Security: SecurityOptions{EnforceFileOwnership: true}}, me, nil, ErrFileMode},
	} {
		var links []fs.FileInfo
		for _, uid := range tc.links {
			links = append(links, ownedBy{info, uid})
		}
		if err := tc.store.refuses(ownedBy{info, tc.file}, links); !errors.Is(err, tc.want) || err == nil != (tc.want == nil) {
			t.Errorf("%s: refused as %v, want %v", name, err, tc.want)
		}
	}
	if me != 0 {
		return // the rest needs files of two users
	}
	link := path + ".link"
	mustNoError(t, os.Symlink(path, link))
	mustNoError(t, os.Chown(path, 12345, 23456))
	if err := (FileStore{Path: link}).Store([]byte("a = 2\n")); !errors.Is(err, ErrFileOwner) || !errors.Is(err, ErrFileAccess) {
		t.Errorf("a store through root's link to another user's file: %v", err)
	}
	mustNoError(t, os.Lchown(link, 12345, 0))
	mustNoError(t, FileStore{Path: link}.Store([]byte("a = 3\n")))
	if got, want := standing(t, path), `"a = 3\n" -rw-rw-r-- 12345:23456`; got != want {
		t.Errorf("a store through their own link: %s, want %s", got, want)
	}
}

// A store writes only over the file it checked: one moved in after the checks,
// or gone since, is checked again and never written through unseen
func TestStoreWritesOnlyOverTheFileItChecked(t *testing.T) {
	dir := t.TempDir()
	checked, moved := filepath.Join(dir, "checked.toml"), filepath.Join(dir, "moved.toml")
	writeTestFile(t, checked, []byte("a = 1\n"), 0600)
	writeTestFile(t, moved, []byte("a = 2\n"), 0600)
	held, err := os.Lstat(checked)
	mustNoError(t, err)
	before := listed(t, dir)
	for name, tc := range map[string]struct {
		name string
		held fs.FileInfo
	}{"another file": {"moved.toml", held}, "a file where none was": {"moved.toml", nil}, "none where a file was": {"gone.toml", held}} {
		if err := (FileStore{}).replace(dir, tc.name, tc.held, []byte("a = 3\n")); err != errMoved || !errors.Is(err, ErrFileAccess) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got, _ := os.ReadFile(moved); string(got) != "a = 2\n" || listed(t, dir) != before {
		t.Errorf("the file moved in holds %q; the directory%s", got, listed(t, dir))
	}
	mustNoError(t, FileStore{}.replace(dir, "checked.toml", held, []byte("a = 3\n")))
}

// Writable refuses what Store refuses before it writes, in the same words, and
// neither writes anything: a path climbing out, what is no regular file, a file
// no one may write, and a directory that is none or that the writer may not write
func TestWritableRefusesWhatStoreWould(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, name := range []string{"sub", "isdir.toml", "closed"} {
		mustNoError(t, os.Mkdir(name, 0755))
	}
	writeTestFile(t, "readonly.toml", []byte("a = 1\n"), 0444)
	writeTestFile(t, "file", nil, 0600)
	mkfifo(t, "fifo.toml")
	mustNoError(t, os.Chmod("closed", 0555))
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
		{FileStore{Path: "file/c.toml"}, "lstat file/c.toml: not a directory"},
		{FileStore{Path: "file/new/c.toml"}, "lstat file/new/c.toml: not a directory"},
		{FileStore{Path: "closed/c.toml"}, "write closed: permission denied"},
		{FileStore{Path: "closed/new/c.toml"}, "write closed: permission denied"},
	} {
		if os.Geteuid() == 0 && strings.HasPrefix(tc.store.Path, "closed") {
			continue // root writes a directory whatever its mode
		}
		stored, writable := tc.store.Store([]byte("a = 2\n")), tc.store.Writable()
		if !errors.Is(stored, ErrFileAccess) || fmt.Sprint(stored) != tc.text || fmt.Sprint(writable) != tc.text {
			t.Errorf("%s: Store %v, Writable %v, want %q", tc.store.Path, stored, writable, tc.text)
		}
	}
	// What Store would write, Writable passes, and makes none of it
	for _, path := range []string{"c.toml", "sub/new/dir/c.toml", "file"} {
		mustNoError(t, FileStore{Path: path, Security: climbs}.Writable())
	}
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

func TestDiscoverySearchesNoRelativeDirectory(t *testing.T) {
	isolateDiscovery(t)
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
