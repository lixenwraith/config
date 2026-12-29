package config

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"io/fs"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lixenwraith/toml"
)

// Store holds one TOML document. Load of a store that holds nothing returns an
// error matching ErrConfigNotFound. A store may also offer
// Lock() (unlock func(), err error), which Update holds across its read and write.
type Store interface {
	Load() ([]byte, error)
	Store(data []byte) error
}

// Memory is a Store in memory, for a test or a host with no file system. It holds
// nothing, as a file not there yet, while its document is empty; the zero value
// is ready, and it is safe for concurrent use.
type Memory struct {
	mu  sync.Mutex
	doc []byte
}

func (m *Memory) Load() ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.doc) == 0 {
		return nil, wrapError(ErrConfigNotFound, errors.New("nothing stored"))
	}
	return slices.Clone(m.doc), nil
}

func (m *Memory) Store(data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.doc = slices.Clone(data)
	return nil
}

// updating makes Update one read and write at a time in this process: not every
// host locks across processes
var updating sync.Mutex

// Update replaces s's document with edit's result: under s's lock when it offers
// one, it loads (old, nil when s holds nothing) and stores only a result that
// differs, a FileStore's only over the file it loaded; one that changed meanwhile
// is read and edited again, twice, then ErrStoreChanged. One runs at a time in the
// process: an Update or a save called from within one waits for good.
func Update(s Store, edit func(old []byte) ([]byte, error)) error {
	// Before the process's turn: another process's hold delays no other store's update
	if locker, ok := s.(interface{ Lock() (func(), error) }); ok {
		unlock, err := locker.Lock()
		if err != nil {
			return err
		}
		defer unlock()
	}
	updating.Lock()
	defer updating.Unlock()
	for try := 0; ; try++ {
		if err := update(s, edit); try == 2 || !errors.Is(err, ErrStoreChanged) {
			return err
		}
	}
}

// update is one read, edit and write of s's document, its locks held
func update(s Store, edit func(old []byte) ([]byte, error)) error {
	load, store := s.Load, s.Store
	if f, ok := fileOf(s); ok {
		// A link re-pointed between the load and the store would carry one file's text,
		// edited, into another
		var loaded fs.FileInfo
		load = func() (data []byte, err error) {
			data, loaded, err = f.load(context.Background())
			return data, err
		}
		store = func(data []byte) error { return f.store(data, &loaded) }
	}
	old, err := load()
	if errors.Is(err, ErrConfigNotFound) {
		old, err = nil, nil
	}
	if err != nil {
		return err
	}
	data, err := edit(old)
	if err != nil || old == nil && data == nil || old != nil && bytes.Equal(old, data) {
		return err
	}
	return store(data)
}

// FileStore is the TOML file at Path, read and written under Security's checks.
// A file Store makes gets Mode, 0600 when zero, and a directory DirMode,
// DirPermissions when zero; Lock waits LockWait for another writer, a second
// when zero.
type FileStore struct {
	Path     string
	Security SecurityOptions
	Mode     fs.FileMode
	DirMode  fs.FileMode
	LockWait time.Duration
}

type fileSnapshot struct {
	data   []byte
	info   os.FileInfo
	digest digest
}

// digest tells one document's bytes from another's within this process: keyed
// anew at each start, so it is never stored, and no text is written to match
type digest [2]uint64

var digestKeys struct {
	once sync.Once
	a, b maphash.Seed
}

func digestOf(data []byte) digest {
	digestKeys.once.Do(func() { digestKeys.a, digestKeys.b = maphash.MakeSeed(), maphash.MakeSeed() })
	return digest{maphash.Bytes(digestKeys.a, data), maphash.Bytes(digestKeys.b, data)}
}

// limit is the most bytes a file holds, read or stored
func (o SecurityOptions) limit() int64 {
	if o.MaxFileSize > 0 {
		return o.MaxFileSize
	}
	return DefaultMaxFileSize
}

var errRegular = errors.New("must be a regular file")

// climbs refuses, when asked, a relative path that leaves the working directory
func (f FileStore) climbs() error {
	clean := filepath.Clean(f.Path)
	if f.Security.PreventPathTraversal && (clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator))) {
		return wrapError(ErrFileAccess, errors.New("path traversal above the working directory"))
	}
	return nil
}

// Load reads the file whole. Its errors hold the os error; a file that is not
// there, or a host without a file system, is ErrConfigNotFound.
func (f FileStore) Load() ([]byte, error) {
	data, _, err := f.load(context.Background())
	return data, err
}

// read is Load with what a watcher needs beside the text
func (f FileStore) read(ctx context.Context) (*fileSnapshot, error) {
	data, info, err := f.load(ctx)
	if err != nil {
		return nil, err
	}
	return &fileSnapshot{data, info, digestOf(data)}, nil
}

// load reads a regular file, checked on the opened descriptor, not just the
// pathname, and gives what stood there once it was read
func (f FileStore) load(ctx context.Context) ([]byte, os.FileInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if err := f.climbs(); err != nil {
		return nil, nil, err
	}
	info, err := os.Stat(f.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, errors.ErrUnsupported) {
			return nil, nil, wrapError(ErrConfigNotFound, err)
		}
		return nil, nil, wrapError(ErrFileAccess, err)
	}
	if !info.Mode().IsRegular() {
		return nil, nil, wrapError(ErrFileAccess, errRegular)
	}
	file, err := openConfig(f.Path)
	if err != nil {
		return nil, nil, wrapError(ErrFileAccess, err)
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return nil, nil, wrapError(ErrFileAccess, err)
	}
	if !info.Mode().IsRegular() {
		return nil, nil, wrapError(ErrFileAccess, errRegular)
	}
	if f.Security.EnforceFileOwnership {
		if err := checkFileOwner(info, new(writer)); err != nil {
			return nil, nil, err
		}
	}
	if err := checkPerm(info.Mode(), f.Security.RefusePerm); err != nil {
		return nil, nil, err
	}
	limit := f.Security.limit()
	if info.Size() > limit {
		return nil, nil, wrapError(ErrFileAccess, fmt.Errorf("exceeds maximum size %d", limit))
	}
	left := int64(math.MaxInt64) // the bytes still read: one past the limit tells a file over it
	if limit < math.MaxInt64 {
		left = limit + 1
	}
	// Room for the file as it stands and a byte more, so the read after it finds
	// its end; one that tells no size, or a large one, grows as it is read
	data := make([]byte, 0, max(512, min(info.Size(), DefaultMaxFileSize)+1))
	for left > 0 {
		if err := ctx.Err(); err != nil {
			return nil, nil, wrapError(ErrFileAccess, err)
		}
		n, err := file.Read(data[len(data) : len(data)+int(min(int64(cap(data)-len(data)), left))])
		data, left = data[:len(data)+n], left-int64(n)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, wrapError(ErrFileAccess, err)
		}
		if len(data) == cap(data) {
			data = append(data, 0)[:len(data)]
		}
	}
	if int64(len(data)) > limit {
		return nil, nil, wrapError(ErrFileAccess, fmt.Errorf("exceeds maximum size %d", limit))
	}
	after, err := file.Stat()
	if err != nil {
		return nil, nil, wrapError(ErrFileAccess, err)
	}
	if info.Size() != after.Size() || !info.ModTime().Equal(after.ModTime()) {
		return nil, nil, wrapError(ErrStoreChanged, errors.New("changed during read"))
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	return data, after, nil
}

// openConfig opens without blocking: a FIFO swapped in after the Stat cannot
// hang open(2), and a regular-looking file whose reads block (/proc/kmsg)
// fails its read instead
func openConfig(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|openNonBlock, 0)
}

// maxLinks bounds the links a store follows on Path, on the way and to its file,
// as Linux bounds a path's
const maxLinks = 40

// The wrapped ones are written out: a call would make them before main
var (
	errLinkOwner         = errors.New("a link and what it names belong to different users")
	errLinkPlaced        = errors.New("a link in a directory another user may change")
	errLinkNowhere error = &failure{kind: ErrFileAccess, err: errors.New("the link names no file")}
)

func linkError(path string, why error) error {
	return wrapError(ErrFileOwner, &fs.PathError{Op: "follow", Path: path, Err: why})
}

// writer is the user a store call runs as: the first of its checks to need the
// user asks the system, and the first to need the group, and the call holds
// each answer, so that all of it judges one user. Every call has its own: a
// program may change its user between two.
type writer struct {
	uid, gid          int
	hasUser, hasGroup bool
}

func (w *writer) euid() int {
	if !w.hasUser {
		w.uid, w.hasUser = os.Geteuid(), true
	}
	return w.uid
}

func (w *writer) egid() int {
	if !w.hasGroup {
		w.gid, w.hasGroup = os.Getegid(), true
	}
	return w.gid
}

// trusted is an owner a store takes at its word: root, the writer, or none the
// host tells
func (w *writer) trusted(info fs.FileInfo) bool {
	uid, _, ok := owner(info)
	return !ok || uid == 0 || int(uid) == w.euid()
}

// holds says no user but root and the writer can change what a name in dir
// names, info standing there now (nil for nothing): dir is theirs and no other
// may write it, or it is sticky and the name theirs and no link, which another
// name may share. A group's write is another user's but for a writer, not root,
// whose own group the directory's is: that group is often its alone.
func (w *writer) holds(dir, info fs.FileInfo) bool {
	_, gid, ok := owner(dir)
	if !ok {
		return true
	}
	others := fs.FileMode(0o022)
	if w.euid() != 0 && int(gid) == w.egid() {
		others = 0o002
	}
	switch {
	case !w.trusted(dir):
		return false
	case dir.Mode()&others == 0:
		return true
	}
	return dir.Mode()&fs.ModeSticky != 0 && info != nil && w.trusted(info) && info.Mode()&fs.ModeSymlink == 0
}

// dirAt is a directory a store's walk reached: by its path while each directory
// above holds the name walked, else held open, so that none swapped in after its
// check is used
type dirAt struct {
	root *os.Root // nil while the path is enough
	path string   // as walked
	info fs.FileInfo
}

// onTheWay is what stands at a directory's path on a store's way: the walk reads
// the links itself where the host tells their owners, else the system does
func onTheWay(path string) (fs.FileInfo, error) {
	if walkLinks {
		return os.Lstat(path)
	}
	return os.Stat(path)
}

// begin is the directory at path, where a walk begins or climbs to; a host
// that tells no owner needs nothing of it, and WASI tells nothing of "/"
func begin(path string) (dirAt, error) {
	d := dirAt{path: path}
	info, err := onTheWay(path)
	if err != nil && walkLinks {
		return dirAt{}, d.failed("lstat", "", err)
	}
	d.info = info
	return d, nil
}

// up is the directory above d by its path, which is free of links: the text is
// where the system climbs. Climbing above where the walk began, one another user
// may move d out of is held open at once, and so is any above a directory held,
// whose text goes through what did not hold; one byPath passes is not.
func (d dirAt) up(who *writer) (dirAt, error) {
	up, err := begin(filepath.Join(d.path, ".."))
	if err != nil || filepath.Base(up.path) != ".." || d.root == nil && who.holds(up.info, d.info) {
		return up, err
	}
	held, err := up.at()
	if who.byPath(err) {
		return up, nil
	}
	return held, err
}

// byPath says the walk goes on by the path through a directory it may not open:
// never root's, whose write a swap there could send anywhere
func (w *writer) byPath(err error) bool { return errors.Is(err, fs.ErrPermission) && w.euid() != 0 }

func (d dirAt) join(name string) string { return filepath.Join(d.path, name) }

func (d dirAt) close() {
	if d.root != nil {
		d.root.Close()
	}
}

// lstat is what stands at name in d, on the way as onTheWay reads it
func (d dirAt) lstat(name string, last bool) (fs.FileInfo, error) {
	switch {
	case d.root != nil:
		return d.root.Lstat(name)
	case last:
		return os.Lstat(d.join(name))
	}
	return onTheWay(d.join(name))
}

func (d dirAt) readlink(name string) (string, error) {
	if d.root != nil {
		return d.root.Readlink(name)
	}
	return os.Readlink(d.join(name))
}

func (d dirAt) mkdir(name string, mode fs.FileMode) error {
	if mode = mode.Perm(); mode == 0 {
		mode = DirPermissions
	}
	if d.root != nil {
		return d.root.Mkdir(name, mode)
	}
	return os.Mkdir(d.join(name), mode)
}

// at holds d open where its path leads, the directory seen there: on Unix "/."
// opens neither a FIFO nor a link; elsewhere a "\\?\" path would keep the "."
func (d dirAt) at() (dirAt, error) {
	path := d.path
	if walkLinks {
		path = strings.TrimRight(path, "/") + "/."
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return dirAt{}, d.failed("open", "", err)
	}
	return d.held(root, "", d.info)
}

// open opens the directory d holds at name, which must be the one seen there:
// one gone or swapped since, which os.Root may find escaping it, is ErrStoreChanged
func (d dirAt) open(name string, seen fs.FileInfo) (dirAt, error) {
	root, err := d.root.OpenRoot(name + "/.")
	if err == nil {
		return d.held(root, name, seen)
	}
	if now, e := d.root.Lstat(name); errors.Is(e, fs.ErrNotExist) || e == nil && !os.SameFile(now, seen) {
		return dirAt{}, ErrStoreChanged
	}
	return dirAt{}, d.failed("open", name, err)
}

// held is root, opened at name in d, when it is the directory seen there
func (d dirAt) held(root *os.Root, name string, seen fs.FileInfo) (dirAt, error) {
	info, err := root.Stat(".")
	switch {
	case err != nil:
		err = d.failed("open", name, err)
	case seen != nil && !os.SameFile(info, seen):
		err = ErrStoreChanged
	default:
		return dirAt{root, d.join(name), info}, nil
	}
	root.Close()
	return dirAt{}, err
}

// failed is err, met at name in d, naming the path as walked
func (d dirAt) failed(op, name string, err error) error {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		err = pe.Err
	}
	return wrapError(ErrFileAccess, &fs.PathError{Op: op, Path: d.join(name), Err: err})
}

// place is where a store's file goes: file, in the directory held open, or,
// for Writable, the nearest directory there is, those under it not made yet
type place struct {
	dirAt
	file string
	held fs.FileInfo // what stands at file, nil for nothing yet
}

func (p *place) close() {
	if p != nil {
		p.dirAt.close()
	}
}

// names splits path into the directory it starts from and the names after it;
// one ending in a separator ends in "."
func names(path string) (from string, list []string) {
	separator := func(r rune) bool { return r == '/' || r == filepath.Separator }
	vol := filepath.VolumeName(path)
	path, from = path[len(vol):], vol+"."
	if path != "" && separator(rune(path[0])) {
		from = vol + string(filepath.Separator)
	}
	if list = strings.FieldsFunc(path, separator); path != "" && separator(rune(path[len(path)-1])) {
		list = append(list, ".")
	}
	return from, list
}

// target walks Path a name at a time, as the system resolves one, to where a
// store's file goes: by the path while no other user may change a name walked,
// else holding each directory open in the one before; each link judged where it
// stands and against what it names. Directories it lacks are made when make asks,
// else it stops at the first; on Unix a ".." after one is refused, as the system does.
func (f FileStore) target(make bool, who *writer) (*place, error) {
	if err := f.climbs(); err != nil {
		return nil, err
	}
	path := f.Path
	if !walkLinks {
		// The Clean would drop a final separator, which names a directory
		if _, list := names(path); len(list) == 0 || list[len(list)-1] == "." || list[len(list)-1] == ".." {
			return nil, wrapError(ErrFileAccess, errRegular)
		}
		path = filepath.Clean(path) // as the host reads a "..": by the text
	}
	from, rest := names(path)
	d, err := begin(from)
	if err != nil {
		return nil, err
	}
	walked := []dirAt{d} // the last is where the walk is; one alone while by path
	release := func() {
		for _, d := range walked {
			d.close()
		}
	}
	defer release()
	type link struct {
		path  string
		by    uint32 // the user it is judged as
		why   error  // its refusal where it names what is not by's, nil for none
		until int    // the names left once the walk has read its text
	}
	var pending []link
	named := func(what fs.FileInfo) error { // the links whose text is read, against what they name
		for ; len(pending) > 0 && pending[len(pending)-1].until == len(rest); pending = pending[:len(pending)-1] {
			l := pending[len(pending)-1]
			if what == nil {
				return errLinkNowhere
			} else if uid, _, _ := owner(what); l.why != nil && uid != l.by {
				return linkError(l.path, l.why)
			}
		}
		return nil
	}
	for follows := 0; len(rest) > 0; {
		name, d := rest[0], walked[len(walked)-1]
		rest = rest[1:]
		last := len(rest) == 0
		switch {
		case last && (name == "." || name == ".."):
			return nil, wrapError(ErrFileAccess, errRegular)
		case name == ".":
		case name == ".." && len(walked) > 1:
			d.close()
			walked = walked[:len(walked)-1]
		case name == "..":
			up, err := d.up(who)
			if err != nil {
				return nil, err
			}
			d.close()
			walked[0] = up
		default:
			info, err := d.lstat(name, last)
			if d.root == nil && !who.holds(d.info, info) {
				// Another user may change the name: from here each directory is held open
				if held, err := d.at(); !who.byPath(err) {
					if walked[0] = held; err != nil {
						return nil, err
					}
					rest = append([]string{name}, rest...)
					continue
				}
			}
			if errors.Is(err, fs.ErrNotExist) && !last && len(pending) == 0 {
				switch end := rest[len(rest)-1]; {
				case end == "." || end == "..":
					return nil, wrapError(ErrFileAccess, errRegular)
				case slices.Contains(rest, ".."):
					return nil, d.failed("open", name, err)
				case !make:
					walked = walked[:len(walked)-1]
					return &place{dirAt: d, file: end}, nil
				}
				if err := f.refuses(d.path, nil, who); err != nil {
					return nil, err
				}
				if err := d.mkdir(name, f.DirMode); err != nil && !errors.Is(err, fs.ErrExist) {
					return nil, d.failed("mkdir", name, err)
				}
				if info, err = d.lstat(name, false); errors.Is(err, fs.ErrNotExist) {
					return nil, ErrStoreChanged
				}
			}
			switch {
			case err == nil && info.Mode()&fs.ModeSymlink != 0:
				if follows++; follows > maxLinks {
					return nil, d.failed("follow", name, errors.New("too many links"))
				}
				// Root's and the writer's links stand as they are only where no other user
				// can put one, and as that user's where one other user alone can, who could
				// put the same; another's leads only to what it owns, from a directory held,
				// its own or anyone's: else it may stand for a third user's choice
				by, _, _ := owner(info)
				of, _, _ := owner(d.info)
				var why error
				if !who.trusted(info) {
					why = errLinkOwner
				} else if !who.trusted(d.info) && d.info.Mode()&0o022 == 0 {
					by, why = of, errLinkPlaced
				}
				if !who.holds(d.info, info) && (why == nil || !who.trusted(d.info) && by != of) {
					return nil, linkError(d.join(name), errLinkPlaced)
				}
				text, err := d.readlink(name)
				if err != nil {
					return nil, d.failed("readlink", name, err)
				}
				pending = append(pending, link{d.join(name), by, why, len(rest)})
				from, more := names(text)
				if from != "." {
					start, err := begin(from)
					if err != nil {
						return nil, err
					}
					release()
					walked = []dirAt{start}
				}
				rest = append(more, rest...)
			case errors.Is(err, fs.ErrNotExist) && len(pending) > 0:
				return nil, errLinkNowhere
			case last && (err == nil || errors.Is(err, fs.ErrNotExist)):
				if d.root == nil {
					if d, err = d.at(); err != nil {
						return nil, err
					}
					walked[0] = d
				}
				held, err := d.root.Lstat(name)
				if err != nil && !errors.Is(err, fs.ErrNotExist) {
					return nil, d.failed("lstat", name, err)
				}
				if err := named(held); err != nil {
					return nil, err
				}
				walked = walked[:len(walked)-1]
				return &place{dirAt: d, file: name, held: held}, nil
			case err != nil:
				return nil, d.failed("lstat", name, err)
			case !info.IsDir():
				return nil, d.failed("open", name, errors.New("not a directory"))
			case d.root == nil:
				walked[0] = dirAt{path: d.join(name), info: info}
			default:
				sub, err := d.open(name, info)
				if who.byPath(err) {
					release()
					sub, walked = dirAt{path: d.join(name), info: info}, nil
				} else if err != nil {
					return nil, err
				}
				walked = append(walked, sub)
			}
		}
		if err := named(walked[len(walked)-1].info); err != nil {
			return nil, err
		}
	}
	return nil, wrapError(ErrFileAccess, errRegular)
}

var errOwnerLost error = &failure{kind: ErrFileOwner, err: errors.New("the file belongs to another user, and the writer cannot leave it theirs")}

// refuses says why a store may not replace held, or make a file in dir where
// held is nil: what is no regular file, a file no one may write, another user's
// the writer cannot leave theirs, what Load refuses, of the new file Mode makes
// too, and a directory the writer may not write
func (f FileStore) refuses(dir string, held fs.FileInfo, who *writer) error {
	var err error
	mode := f.Mode // what the file has once stored
	if held == nil {
		if f.Security.EnforceFileOwnership {
			err = checkFileMode(f.Mode)
		}
	} else {
		uid, _, owned := owner(held)
		switch mode = held.Mode(); {
		case !held.Mode().IsRegular():
			err = wrapError(ErrFileAccess, errRegular)
		case held.Mode().Perm()&0o222 == 0:
			err = wrapError(ErrFileAccess, errors.New("the file is read-only"))
		case owned && int(uid) != who.euid() && who.euid() != 0:
			err = errOwnerLost
		case f.Security.EnforceFileOwnership:
			err = checkFileOwner(held, who)
		}
	}
	if err == nil {
		err = checkPerm(mode, f.Security.RefusePerm)
	}
	if err == nil {
		if err = dirWritable(dir); err != nil {
			err = wrapError(ErrFileAccess, &fs.PathError{Op: "write", Path: dir, Err: err})
		}
	}
	return err
}

// destination is target under every refusal Store makes before it writes, each
// judged as who
func (f FileStore) destination(make bool, who *writer) (*place, error) {
	p, err := f.target(make, who)
	if err == nil {
		err = f.refuses(p.path, p.held, who)
	}
	if err != nil {
		p.close()
		return nil, err
	}
	return p, nil
}

// Writable reports what Store would refuse before it writes, and writes nothing
func (f FileStore) Writable() error {
	p, err := f.destination(false, new(writer))
	p.close()
	return err
}

// Lock takes the exclusive lock of the directory Store writes in, made first as
// Store makes it, trying every 10 ms up to LockWait, then ErrStoreBusy. Where
// that directory cannot be locked the update goes on unlocked.
func (f FileStore) Lock() (unlock func(), err error) {
	wait := f.LockWait
	if wait <= 0 {
		wait = time.Second
	}
	p, err := f.destination(true, new(writer))
	if err != nil {
		return func() {}, nil // Load and Store say what is wrong with the path
	}
	defer p.close()
	return lockDir(p.root, wait)
}

// Store replaces the file whole by rename, through the links on Path, those
// another user may have put there only to what they own. A file there keeps its
// mode, its owner and, as far as the writer may, its group; a new one gets Mode,
// its missing directories DirPermissions. A file no one may write, another user's
// the writer cannot leave theirs, and what Load refuses, are refused.
func (f FileStore) Store(data []byte) error { return f.store(data, nil) }

// store is Store; given loaded, only over that file, or where none was if it is nil
func (f FileStore) store(data []byte, loaded *fs.FileInfo) error {
	if limit := f.Security.limit(); int64(len(data)) > limit {
		return wrapError(ErrFileAccess, fmt.Errorf("exceeds maximum size %d", limit))
	}
	for try := 0; ; try++ {
		who := new(writer)
		p, err := f.destination(true, who)
		switch {
		case err != nil:
		case loaded != nil && !(p.held == nil && *loaded == nil || os.SameFile(p.held, *loaded)):
			err = ErrStoreChanged
		default:
			err = f.replace(p, data, who)
		}
		p.close()
		// What stands there may move between the check and the write: checked again, twice
		if err != ErrStoreChanged || try == 2 {
			return err
		}
	}
}

// replace writes data beside p's file and renames it over p.held, which must
// still be what stands there, all in the directory the walk checked and opened,
// as who, the user the walk judged it as
func (f FileStore) replace(p *place, data []byte, who *writer) error {
	dir, name, held := p.root, p.file, p.held
	now, err := dir.Lstat(name)
	mode := f.Mode.Perm()
	switch {
	case errors.Is(err, fs.ErrNotExist) && held == nil:
		if mode == 0 {
			mode = 0o600
		}
	case err == nil && held != nil && os.SameFile(held, now):
		mode = held.Mode().Perm()
	case err == nil || errors.Is(err, fs.ErrNotExist):
		return ErrStoreChanged
	default:
		return wrapError(ErrFileAccess, err)
	}
	// The temporary file's errors name its random name: the reason alone is kept
	unnamed := func(err error) error {
		if reason := errors.Unwrap(err); reason != nil {
			err = reason
		}
		return wrapError(ErrFileAccess, err)
	}
	var tmp *os.File
	temp := ""
	for tries := 0; tmp == nil; tries++ {
		temp = name + "." + strconv.FormatUint(rand.Uint64(), 36) + ".tmp"
		tmp, err = dir.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil && (tries == 9 || !errors.Is(err, fs.ErrExist)) {
			return unnamed(err)
		}
	}
	defer func() {
		if temp != "" {
			dir.Remove(temp)
		}
	}()
	_, err = tmp.Write(data)
	if err == nil && held != nil {
		err = keepOwner(tmp, held, who)
	}
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = dir.Rename(temp, name)
	}
	if err == errOwnerLost {
		return err
	}
	if err != nil {
		return unnamed(err)
	}
	temp = ""
	// Best effort: the rename stands, and not every host flushes a directory
	if d, err := dir.Open("."); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

// fileOf is s as the file it stores in, when it is one
func fileOf(s Store) (FileStore, bool) {
	switch f := s.(type) {
	case FileStore:
		return f, true
	case *FileStore:
		if f != nil {
			return *f, true
		}
	}
	return FileStore{}, false
}

// tomlName refuses a file whose name says another format
func tomlName(path string) error {
	if ext := strings.ToLower(filepath.Ext(path)); ext == ".json" || ext == ".yaml" || ext == ".yml" {
		return ErrFileFormat
	}
	return nil
}

// pathText makes a quoted path read as the user wrote it, a Windows separator
// and a quote included, taking the backslash off each: only what hides stays escaped
func pathText(s string) string {
	i := strings.IndexByte(s, '\\')
	if i < 0 {
		return s
	}
	b := make([]byte, 0, len(s))
	for ; i >= 0; i = strings.IndexByte(s, '\\') {
		if b = append(b, s[:i]...); i+1 < len(s) && (s[i+1] == '\\' || s[i+1] == '"') {
			i++ // the escaped byte stands for itself
		}
		b, s = append(b, s[i]), s[i+1:]
	}
	return string(append(b, s...))
}

// fileError starts a failed load's or save's text with the file as the caller
// named it
func fileError(path string, err error) error {
	where := `config file "` + nameText(path) + `"`
	if errors.Is(err, ErrConfigNotFound) {
		return &failure{text: where + " not found", err: err}
	}
	if pe, ok := errors.AsType[*os.PathError](err); ok {
		// The os error names the file again, unquoted: its reason alone is worded, but
		// a directory or another name that failed is kept, escaped as the file is
		text := pe.Err.Error()
		if pe.Path != path {
			text = pe.Op + " " + nameText(pe.Path) + ": " + text
		}
		return &failure{text: where + ": " + text, err: err}
	}
	return placed(where, err)
}

// storeError starts a failed load's text with the file s names, when it is one
func storeError(s Store, err error) error {
	if file, ok := fileOf(s); ok && err != nil {
		return fileError(file.Path, err)
	}
	return err
}

// LoadFile is LoadStore of the file at path, under the Config's security options
func (c *Config) LoadFile(path string) error { return c.LoadStore(c.fileStore(path)) }

// fileStore is the file at path as the Config reads and writes one it names
func (c *Config) fileStore(path string) FileStore {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	file := FileStore{Path: path}
	if c.securityOpts != nil {
		file.Security = *c.securityOpts
	}
	return file
}

// LoadStore replaces the file source with the TOML document s holds, which a
// FileStore's name must not call JSON or YAML. Its errors, but for a required
// path's or a validator's refusal, start with the file a FileStore names;
// another store's carry no place.
func (c *Config) LoadStore(s Store) error {
	s, generation := kept(s), c.generation()
	root, data, err := readStore(s)
	if err != nil && data == nil {
		return err
	}
	sum := digestOf(data)
	if err == nil {
		if data == nil || !fresh(s) {
			data = append([]byte{}, data...) // the Config's own, and never nil
		}
		err = c.publish(func(next *candidate) error { return next.apply(root, data, sum, s) })
	}
	if err != nil {
		c.refuse(sum, generation)
	}
	return err
}

// kept is s as the file source keeps it: a FileStore by value, which its caller
// cannot change after
func kept(s Store) Store {
	if file, ok := fileOf(s); ok {
		return file
	}
	return s
}

// fresh reports that s's Load hands out bytes no one else holds, as config's
// own stores do: another may reuse its buffer
func fresh(s Store) bool {
	switch s.(type) {
	case FileStore, *FileStore, *Memory:
		return true
	}
	return false
}

var errNilStore error = &failure{kind: ErrNotConfigured, err: errors.New("nil store")}

// usable refuses no store at all, and a FileStore whose name says another format
func usable(s Store) error {
	if file, ok := s.(*FileStore); s == nil || ok && file == nil {
		return errNilStore
	}
	if file, ok := fileOf(s); ok {
		return storeError(s, tomlName(file.Path))
	}
	return nil
}

// readStore loads and parses s's document before any publication starts, under
// no lock; its errors are worded as LoadStore's
func readStore(s Store) (root map[string]any, data []byte, err error) {
	if err = usable(s); err != nil {
		return nil, nil, err
	}
	if data, err = s.Load(); err == nil {
		root, err = parse(data)
	}
	return root, data, storeError(s, err)
}

func parse(data []byte) (map[string]any, error) {
	root, err := toml.NewParser(data).Parse()
	if err != nil {
		return nil, wrapError(ErrDecode, fmt.Errorf("failed to parse TOML: %w", err))
	}
	return root, nil
}

// applyFile is apply of a copy of data, which a store may hold on to
func (n *candidate) applyFile(root map[string]any, data []byte, sum digest, s Store) error {
	return n.apply(root, append([]byte{}, data...), sum, s)
}

// apply makes root, the tree data parsed to, the file source, and s the store
// it came from, sum being the digest of what s held. data is the Config's own
// from here, and never nil: an empty document was applied too. The keys no
// registration takes are listed, and refused under StrictKeys; a refusal is
// worded as LoadStore's.
func (n *candidate) apply(root map[string]any, data []byte, sum digest, s Store) error {
	// Each value goes from the walk to its admission: no map of them between
	load := admission{n: n, source: SourceFile, accepted: make([]admitted, 0, len(n.items))}
	read := n.readKeys(root, &load)
	err := read.refusal(n.options.StrictKeys)
	if err == nil {
		err = load.replace()
	}
	if err != nil {
		return storeError(s, lined(err, data))
	}
	n.setUnknown(SourceFile, read.unknown)
	n.store, n.document, n.sum, n.fileMoved = s, data, sum, true
	n.withLines = inDocument
	return nil
}

// keyLines is, for each of keys, spelled as UnknownKeys spells one, the line
// the document text writes it on, 0 for none
func keyLines(keys []string, text []byte) []int {
	at := make([]int, len(keys))
	for i, key := range keys {
		if steps, ok := keySteps(key); ok {
			at[i] = toml.Line(text, steps...)
		}
	}
	return at
}

// lined gives err, a load's own refusal of the document text, made for this
// load alone, the line of the key it refuses, or of each
func lined(err error, text []byte) error {
	if f, ok := err.(*failure); ok && text != nil {
		switch e := f.err.(type) {
		case *KeyError:
			e.Line = keyLines([]string{e.Key}, text)[0]
		case *UnknownKeysError:
			e.Lines = keyLines(e.Keys, text)
		}
	}
	return err
}

// inDocument is err, the validators' refusal of the state n's document made,
// with the line that document writes each key they name on
func inDocument(n *candidate, err error) error { return n.located(err, n.document, false) }

// located is err, the validators' refusal of a state the document text made,
// with each KeyError they returned, alone or joined, in a copy that still
// matches it and tells its Key, the Path where it names none, and the line
// text writes that on where the file source supplies its path. A KeyError
// they wrapped otherwise, or gave a line, stays theirs. Where text is a
// store's own, before its upgrade, a renamed key is found by its old name.
func (s *state) located(err error, text []byte, upgraded bool) error {
	f, ok := err.(*failure)
	if !ok || f.kind != ErrValidation || f.text != "" {
		return err
	}
	var place func(err error) error
	place = func(err error) error {
		switch e := err.(type) {
		case *KeyError:
			if e.Line != 0 {
				return err
			}
			told := *e
			if told.in = e; told.Key == "" {
				told.Key = e.Path
			}
			if steps, ok := keySteps(told.Key); ok && s.supplied(steps) {
				if told.Line = toml.Line(text, steps...); told.Line == 0 && upgraded && s.upgrades != nil && s.upgrades.named != nil {
					told.Line = toml.Line(text, s.upgrades.named(s.upgrades.renames, steps)...)
				}
			}
			return &told
		case interface{ Unwrap() []error }:
			// errors.Join's own type, told by name: its text is its parts', a line each
			if t := reflect.TypeOf(e); t.Kind() != reflect.Pointer || t.Elem().PkgPath() != "errors" || t.Elem().Name() != "joinError" {
				return err
			}
			parts, moved := slices.Clone(e.Unwrap()), false
			for i, part := range parts {
				parts[i] = place(part)
				moved = moved || parts[i] != part
			}
			if moved {
				return errors.Join(parts...)
			}
		}
		return err
	}
	if told := place(f.err); told != f.err {
		return &failure{kind: f.kind, origin: f.origin, err: told}
	}
	return err
}

// supplied reports that the file source supplies the registered path the key
// of steps is, or lies in the value of, or that it names no such path
func (s *state) supplied(steps []any) bool {
	path := ""
	for _, step := range steps {
		key, ok := step.(string)
		if !ok {
			break
		}
		if path += key; s.tables[path] {
			path += "."
			continue
		}
		if item, registered := s.items[path]; registered {
			source, _ := s.supplier(item)
			return source == SourceFile
		}
		break
	}
	return true
}

// keySteps is key, spelled as UnknownKeys spells one, as toml's Line takes it:
// each key a string and each index of a list an int; false for another spelling
func keySteps(key string) (steps []any, ok bool) {
	for rest := key; rest != ""; {
		if len(steps) > 0 && rest[0] == '[' {
			end := strings.IndexByte(rest, ']')
			n, err := strconv.Atoi(rest[1:max(end, 1)])
			if err != nil || n < 0 {
				return nil, false
			}
			steps, rest = append(steps, n), rest[end+1:]
			continue
		}
		if len(steps) > 0 {
			if rest[0] != '.' {
				return nil, false
			}
			rest = rest[1:]
		}
		end := 0
		for end < len(rest) && (rest[end] == '_' || rest[end] == '-' || rest[end] >= '0' && rest[end] <= '9' || rest[end]|0x20 >= 'a' && rest[end]|0x20 <= 'z') {
			end++
		}
		name := rest[:end]
		if end == 0 && rest != "" && rest[0] == '"' {
			// To the quote no backslash escapes; toml reads what it holds
			for end = 1; end < len(rest) && rest[end] != '"'; end++ {
				if rest[end] == '\\' {
					end++
				}
			}
			tree, err := toml.NewParser([]byte(rest[:min(end+1, len(rest))] + " = 0")).Parse()
			if end++; err != nil || len(tree) != 1 {
				return nil, false
			}
			for k := range tree {
				name = k
			}
		} else if end == 0 {
			return nil, false
		}
		steps, rest = append(steps, name), rest[end:]
	}
	return steps, len(steps) > 0
}

// keysRead is a document's tree read beside the registered paths
type keysRead struct {
	values  map[string]any // by path, the value the document holds for it; nil where an admission took them
	unknown []string       // the keys no registration takes, table by table, named as a document writes them
	strays  []toml.Key     // each of those as Delete takes it, a list's index left out
	scalars []string       // the keys holding a value where registered paths need a table
}

// errTable is what a key holding a value is told where registered paths need a table
func errTable() error { return takes(reflect.TypeFor[map[string]any]()) }

// refusal is what a load makes of the keys before a value is typed: a value
// where a table belongs, at its key, then, when strict, the keys no path takes
func (r keysRead) refusal(strict bool) error {
	switch {
	case len(r.scalars) > 0:
		return refused(r.scalars[0], errTable())
	case strict && len(r.unknown) > 0:
		return wrapError(ErrValidation, &UnknownKeysError{Source: SourceFile, Keys: r.unknown})
	}
	return nil
}

// fileKeys reads root beside the registered paths in one pass; what it lists
// comes table by table, in the tables' key order
func (s *state) fileKeys(root map[string]any) keysRead { return s.readKeys(root, nil) }

// readKeys is fileKeys, each registered path's value handed to load when there
// is one, and listed by path otherwise
func (s *state) readKeys(root map[string]any, load *admission) keysRead {
	var room struct { // the walk's buffers in one block, each growing past it
		path  [64]byte
		trail [8]step
		due   [16]string
	}
	var read keysRead
	if load == nil {
		read.values = make(map[string]any, len(s.items))
	}
	w := keyWalk{keysRead: &read, load: load, items: s.items, open: s.open, tables: s.tables, path: room.path[:0], trail: room.trail[:0], due: room.due[:0]}
	w.table(root)
	return read
}

// keyWalk is one reading of a document beside the registered paths. Only a key
// that may add to a list is read in its table's key order, and named when it does.
type keyWalk struct {
	*keysRead
	load   *admission // takes each registered path's value, in place of values
	items  map[string]configItem
	open   map[string]keyNames
	tables map[string]bool // every table a registered path lies in
	path   []byte          // the table read, as a path with its dot, none at the root
	trail  []step          // the keys and indexes from the root to the value read
	due    []string        // the keys still to read in order, the tables above's first
	placed placing         // where load converted the value before to
}

// step is a key on the way to a value, or the nth element of a list from 1
type step struct {
	key string
	nth int
}

// table reads a table no registered path holds
func (w *keyWalk) table(table map[string]any) {
	base, first := len(w.path), len(w.due)
	for k, v := range table {
		w.path = append(w.path[:base], k...)
		item, registered := w.items[string(w.path)]
		if !registered || strings.Contains(k, ".") || w.opens(v) || strays(reflect.TypeOf(item.defaultValue)) {
			w.due = append(w.due, k)
			continue
		}
		w.take(item, v)
	}
	slices.Sort(w.due[first:])
	for i := first; i < len(w.due); i++ {
		k := w.due[i]
		w.path, w.trail = append(w.path[:base], k...), append(w.trail, step{key: k})
		item, registered := w.items[string(w.path)]
		sub, isTable := table[k].(map[string]any)
		switch {
		case strings.Contains(k, "."), !registered && !w.tables[string(w.path)]: // no registered segment holds a dot
			w.stray()
		case registered:
			value := w.taken(table[k], w.open[item.path])
			w.take(item, value)
			w.untaken(value, reflect.TypeOf(item.defaultValue), 0)
		case isTable:
			w.path = append(w.path, '.')
			w.table(sub)
		default:
			w.scalars = append(w.scalars, string(w.path))
		}
		w.trail = w.trail[:len(w.trail)-1]
	}
	w.due = w.due[:first]
}

// take keeps v as the value the document holds for item's path
func (w *keyWalk) take(item configItem, v any) {
	if w.load != nil {
		w.load.take(item, v, &w.placed)
	} else {
		w.values[item.path] = v
	}
}

// opens reports that v, the value at the path read, is an open table's, whose
// key function may refuse a key
func (w *keyWalk) opens(v any) bool {
	if len(w.open) == 0 || w.open[string(w.path)] == nil {
		return false
	}
	_, isTable := v.(map[string]any)
	return isTable
}

// stray adds the key the trail leads to to those no registration takes: named
// as a document writes it, a list's element by its index, which Delete leaves out
func (w *keyWalk) stray() {
	name, key := "", make(toml.Key, 0, len(w.trail))
	for _, s := range w.trail {
		if name = s.after(name); s.nth == 0 {
			key = append(key, s.key)
		}
	}
	w.unknown, w.strays = append(w.unknown, name), append(w.strays, key)
}

// taken is v, the value read, less the keys keyOf refuses where it is an open
// table's, each of which it adds to the unknown keys
func (w *keyWalk) taken(v any, keyOf keyNames) any {
	table, ok := v.(map[string]any)
	if keyOf == nil || !ok {
		return v
	}
	kept := make(map[string]any, len(table))
	for _, k := range slices.Sorted(maps.Keys(table)) {
		if _, takes := keyOf(k); takes {
			kept[k] = table[k]
		} else {
			w.trail = append(w.trail, step{key: k})
			w.stray()
			w.trail = w.trail[:len(w.trail)-1]
		}
	}
	return kept
}

// untaken adds the keys of v, the value read, that t does not take: a struct
// takes its fields' keys and a map every key, each key's value read on by its
// type, and a list's elements by theirs
func (w *keyWalk) untaken(v any, t reflect.Type, depth int) {
	if !strays(t) || depth > maxValueDepth {
		return
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Struct, reflect.Map:
		table, ok := v.(map[string]any)
		if !ok {
			return
		}
		first := len(w.due)
		for k := range table {
			if elem := keyType(t, k); elem == nil || strays(elem) {
				w.due = append(w.due, k)
			}
		}
		slices.Sort(w.due[first:])
		for i := first; i < len(w.due); i++ {
			k := w.due[i]
			w.trail = append(w.trail, step{key: k})
			if elem := keyType(t, k); elem != nil {
				w.untaken(table[k], elem, depth+1)
			} else {
				w.stray()
			}
			w.trail = w.trail[:len(w.trail)-1]
		}
		w.due = w.due[:first]
	case reflect.Slice, reflect.Array:
		element := func(i int, v any) {
			w.trail = append(w.trail, step{nth: i + 1})
			w.untaken(v, t.Elem(), depth+1)
			w.trail = w.trail[:len(w.trail)-1]
		}
		switch list := v.(type) {
		case []any:
			for i, v := range list {
				element(i, v)
			}
		case []map[string]any:
			for i, v := range list {
				element(i, v)
			}
		}
	}
}

// strays reports that a value of type t may hold a key t does not take: only a
// struct refuses one, at a depth the walk reaches
func strays(t reflect.Type) bool {
	for depth := 0; depth <= maxValueDepth; depth++ {
		for t != nil && t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t == nil || atomicType(t) {
			return false
		}
		switch t.Kind() {
		case reflect.Struct:
			return true
		case reflect.Map, reflect.Slice, reflect.Array:
			t = t.Elem()
		default:
			return false
		}
	}
	return false
}

// judge is what a Config of base's paths and defaults alone makes of read, the
// keys of the document data: its types' refusal, starting with the file s
// names, else the validators'. Required paths are not judged: another source
// may set them. A refusal tells the line held, what s holds, writes its key on.
func (c *Config) judge(base state, read keysRead, data, held []byte, s Store) error {
	return c.judged(base.alone(), read, data, held, s)
}

// alone is s with its paths and defaults alone, in an items map of its own: no
// source's value, no store, nothing a load left, and Build not run
func (s state) alone() state {
	items := make(map[string]configItem, len(s.items))
	for path, item := range s.items {
		item.values, item.currentValue = nil, item.defaultValue
		items[path] = item
	}
	s.items, s.store, s.unknown, s.args, s.built, s.held = items, nil, nil, nil, false, 0
	return s
}

// judged is judge over alone, a state of defaults alone, whose items map it
// writes; with no text held its refusal tells no line, and is as it was made
func (c *Config) judged(alone state, read keysRead, data, held []byte, s Store) error {
	next := (&candidate{state: alone}).start(c)
	err := read.refusal(false)
	if err == nil {
		err = next.replaceSource(SourceFile, read.values)
	}
	if err != nil {
		return storeError(s, lined(err, held))
	}
	next.setUnknown(SourceFile, read.unknown)
	next.document = data
	if err = c.check(next); err != nil && held != nil {
		err = next.located(err, held, false)
	}
	return err
}

// SetTemplate makes doc, a TOML document the program ships, the template: each
// value becomes its path's default, which it must convert to, and a key no
// registration takes is an error. Upgrade fills a document's missing keys from
// it, comments included, and a file not there yet starts as it. An empty doc
// takes the template away, the defaults staying.
func (c *Config) SetTemplate(doc []byte) error {
	root, err := parse(doc)
	if err != nil {
		return placed("template", err)
	}
	doc = slices.Clone(doc)
	return c.publish(func(next *candidate) error { return next.setTemplate(root, doc) })
}

// setTemplate makes root, the tree doc parsed to, the defaults, and doc, the
// candidate's own from here, the template
func (n *candidate) setTemplate(root map[string]any, doc []byte) error {
	read := n.fileKeys(root)
	err := read.refusal(false)
	if err == nil && len(read.unknown) > 0 {
		err = wrapError(ErrPathNotRegistered, errors.New(unknownText(read.unknown, keyLines(read.unknown, doc))))
	}
	for _, path := range slices.Sorted(maps.Keys(read.values)) {
		if err == nil { // a value keeps its TOML type, as a file's does
			err = n.setDefault(path, n.items[path], read.values[path], true)
		}
	}
	if err != nil {
		return placed("template", lined(err, doc))
	}
	if n.template, n.fills = nil, ""; len(doc) > 0 {
		var fills strings.Builder
		keyPaths(&fills, make([]byte, 0, 64), root)
		n.template, n.fills = doc, strings.Clone(fills.String()) // no more than it holds, at rest
	}
	return nil
}

// ChangeKind is what an Upgrade did at a key
type ChangeKind string

const (
	ChangeDropped ChangeKind = "dropped" // a key no registration takes went, with its comments
	ChangeReset   ChangeKind = "reset"   // a value its type or a validator refuses went, so the default stands
	ChangeAdded   ChangeKind = "added"   // a key the template sets, which the document lacked, came in
	ChangeKept    ChangeKind = "kept"    // a key no registration takes was left where it is
	ChangeRenamed ChangeKind = "renamed" // a key was renamed to the path that took its place
)

// Change is one thing an Upgrade did. Path is the key as UnknownKeys spells
// one; Err is why a value was reset, the reason alone, matching ErrTypeMismatch
// for a type's refusal and ErrValidation for a validator's; From is, for
// ChangeRenamed, the key as the document held it.
type Change struct {
	Kind ChangeKind
	Path string
	Err  error
	From string
}

// UpgradeOptions is what Upgrade, WriteUpgrade and LoadUpgraded do beside
// dropping, resetting and filling; the zero value is none of it
type UpgradeOptions struct {
	// KeepUnknown leaves a key no registration takes where it is, with its
	// comments, and tells it as ChangeKept. StrictKeys beside it is refused.
	KeepUnknown bool

	// Renames maps a key the document may still hold to the registered path
	// that took its place: where the document sets the key and not the path,
	// the key is renamed where it stands, then judged as the path's value
	Renames map[string]string
}

// upgrading is UpgradeOptions as a state keeps them, checked. kept and rename
// are the code only KeepUnknown and a rename need, each nil without its option:
// a program that sets none links none of it.
type upgrading struct {
	renames   [][2]string // each a key and the path that took its place, in the paths' order
	kept      func(unknown []string) []Change
	rename    func(*renaming) error
	unrenamed func(run *renaming, changes ...[]Change)     // set with rename
	named     func(renames [][2]string, steps []any) []any // set with rename
}

// renaming is what the renames of one Upgrade work on and leave. What a func
// value is handed is the heap's, so only an Upgrade that has renames makes one.
type renaming struct {
	state   state
	doc     *toml.Document
	left    budget
	read    keysRead         // the document's keys as the renames left it
	renamed []Change         // every key renamed so far, by path
	reset   []Change         // each value where a table belongs, which went first
	back    []toml.Key       // and its key
	refused map[string]error // by each key toml would not rename, its reason
}

// errKeptStrict is made when refused: a package's variable would be set before main
func errKeptStrict() error {
	return wrapError(ErrNotConfigured, errors.New("StrictKeys with KeepUnknown: a key no path takes is refused or kept, not both"))
}

// SetUpgradeOptions replaces what an Upgrade keeps and renames. A rename's path
// must be registered, its key a path that is none, overlaps none and is renamed
// to no other; KeepUnknown beside StrictKeys contradicts it. All is set or none.
func (c *Config) SetUpgradeOptions(opts UpgradeOptions) error {
	return c.publish(func(next *candidate) error { return next.setUpgradeOptions(opts) })
}

func (n *candidate) setUpgradeOptions(opts UpgradeOptions) error {
	if opts.KeepUnknown && n.options.StrictKeys {
		return errKeptStrict()
	}
	next := new(upgrading)
	if opts.KeepUnknown {
		next.kept = keptKeys
	}
	for _, from := range slices.Sorted(maps.Keys(opts.Renames)) { // of several refusals the first in key order stands
		to := opts.Renames[from]
		refuse := func(kind error, format string, a ...any) error {
			return wrapError(kind, fmt.Errorf("rename %q to %q: "+format, append([]any{from, to}, a...)...))
		}
		if err := validatePath(from); err != nil {
			return refuse(ErrInvalidPath, "%w", errors.Unwrap(err))
		}
		if _, registered := n.items[to]; !registered {
			return refuse(ErrPathNotRegistered, "path %q is not registered", to)
		}
		if _, registered := n.items[from]; registered {
			return refuse(ErrInvalidPath, "path %q is registered", from)
		}
		if err := n.overlap(from, n.holder(from)); err != nil {
			return refuse(ErrInvalidPath, "%w", errors.Unwrap(err))
		}
		next.renames, next.rename, next.unrenamed, next.named = append(next.renames, [2]string{from, to}), renameKeys, unrenamed, oldName
	}
	slices.SortFunc(next.renames, func(a, b [2]string) int { return cmp.Or(strings.Compare(a[1], b[1]), strings.Compare(a[0], b[0])) })
	for i := 1; i < len(next.renames); i++ {
		if a, b := next.renames[i-1], next.renames[i]; a[1] == b[1] {
			return wrapError(ErrInvalidPath, fmt.Errorf("rename %q to %q: %q is renamed to it too", b[0], b[1], a[0]))
		}
	}
	if n.upgrades = next; next.kept == nil && next.rename == nil {
		n.upgrades = nil
	}
	return nil
}

// renameKeys is what an Upgrade under renames does before it judges, and again
// once a path was reset: a value where a table belongs goes first, since a
// renamed key may be that table's, then each key the document holds goes to its
// path where the document sets none there, unless toml refuses the rename
func renameKeys(run *renaming) error {
	doc, s := run.doc, &run.state
	run.read, run.reset, run.back = s.fileKeys(doc.Tree()), nil, nil // the caller appends to those it took
	for _, path := range run.read.scalars {
		run.reset, run.back = append(run.reset, Change{Kind: ChangeReset, Path: path, Err: wrapError(ErrTypeMismatch, errTable())}), append(run.back, strings.Split(path, "."))
	}
	if err := remove(doc, run.back, &run.left); err != nil {
		return err
	}
	edited := len(run.back) > 0
	for _, r := range s.upgrades.renames {
		_, set := heldAt(doc.Tree(), r[0])
		if _, taken := heldAt(doc.Tree(), r[1]); !set || taken {
			continue
		}
		// Charged as the text stands, before toml is asked, then by what the rename added to it
		size := int64(len(doc.Bytes()))
		if err := run.left.spend(renameCost * size); err != nil {
			return err
		}
		made, err := doc.Rename(strings.Split(r[0], "."), strings.Split(r[1], "."))
		if err := run.left.spend(renameCost * max(0, int64(len(doc.Bytes()))-size)); err != nil {
			return err
		}
		switch {
		case made:
			run.renamed, edited = append(run.renamed, Change{Kind: ChangeRenamed, Path: r[1], From: r[0]}), true
			delete(run.refused, r[0])
		case err != nil:
			if run.refused == nil {
				run.refused = make(map[string]error)
			}
			run.refused[r[0]] = wrapError(ErrFileFormat, err)
		}
	}
	if edited {
		run.read = s.fileKeys(doc.Tree())
	}
	slices.SortFunc(run.renamed, func(a, b Change) int { return strings.Compare(a.Path, b.Path) })
	return nil
}

// oldName is steps with the path a rename gave its key put back to that key,
// steps as they are where none did: a store's own text still writes the key
func oldName(renames [][2]string, steps []any) []any {
	for _, r := range renames {
		from, _ := keySteps(r[0])
		to, ok := keySteps(r[1])
		if ok && len(to) <= len(steps) && slices.Equal(steps[:len(to)], to) {
			return slices.Concat(from, steps[len(to):])
		}
	}
	return steps
}

// unrenamed gives the change that tells what became of each key toml would not
// rename, the key's own or that of the table it went or stayed with, dropped
// or kept, toml's reason: of several keys, that of the first in the paths' order
func unrenamed(run *renaming, changes ...[]Change) {
	for _, r := range run.state.upgrades.renames {
		why := run.refused[r[0]]
		for _, list := range changes {
			for i := range list {
				if c := &list[i]; why != nil && c.Err == nil && (c.Kind == ChangeDropped || c.Kind == ChangeKept) && (c.Path == r[0] || below(r[0], c.Path)) {
					c.Err = why
				}
			}
		}
	}
}

// keptKeys tells each of unknown, the keys no registration takes, as kept
func keptKeys(unknown []string) []Change {
	kept := make([]Change, len(unknown))
	for i, name := range unknown {
		kept[i] = Change{Kind: ChangeKept, Path: name}
	}
	return kept
}

// editBudget is the bytes an Upgrade, a Persist or a Save may make toml parse
// again, which it does whole at every edit
const editBudget = 64 << 20

// renameCost is what a rename is charged, in parses of the text. toml parses
// what it writes once, whatever moves, and its passes beside take up to five
// parses' time more by measure: the most where an inline table is written
// again, token by token, which costs several times what reading it does.
const renameCost = 7

type budget int64

// spend charges n bytes of parsing; past what is left it refuses them
func (b *budget) spend(n int64) error {
	if *b -= budget(n); *b < 0 {
		return wrapError(ErrFileFormat, errors.New("the document needs more edits than its size allows"))
	}
	return nil
}

func parseDocument(data []byte) (*toml.Document, error) {
	doc, err := toml.ParseDocument(data)
	if err != nil {
		return nil, wrapError(ErrDecode, fmt.Errorf("failed to parse TOML: %w", err))
	}
	return doc, nil
}

// Upgrade brings doc, a document of this Config's file, up to date, each change
// with its comments: a key no registration takes goes, so register every path
// first, GetTypedWithDefault's too; a value its type or a validator refuses goes,
// the default standing; a key the template sets comes in. It returns the text and
// the changes; a doc that does not parse, or refused with no key named, fails.
func (c *Config) Upgrade(doc []byte) (out []byte, changes []Change, err error) {
	c.mutex.RLock()
	base := c.state
	c.mutex.RUnlock()
	return c.upgrade(base, doc)
}

func (c *Config) upgrade(base state, data []byte) ([]byte, []Change, error) {
	doc, changes, err := c.upgraded(base, data)
	if err != nil {
		return nil, nil, err
	}
	return slices.Clone(doc.Bytes()), changes, nil
}

// upgraded is data as Upgrade leaves it, a document that holds the text and the
// tree it parses to, and what Upgrade did
func (c *Config) upgraded(base state, data []byte) (*toml.Document, []Change, error) {
	doc, err := parseDocument(data)
	if err != nil {
		return nil, nil, err
	}
	left := budget(editBudget)
	text := doc.Bytes()
	var (
		renamed, kept, dropped, reset, added []Change
		gone, back                           []toml.Key // the keys to delete next, and every key reset
		read                                 keysRead
		run                                  *renaming // nil for no rename
	)
	// The renames, where there are any, come first and read the document after them
	up := base.upgrades
	if up == nil || up.rename == nil {
		read = base.fileKeys(doc.Tree())
	} else {
		run = &renaming{state: base, doc: doc, left: left}
		if err := up.rename(run); err != nil {
			return nil, nil, err
		}
		read, left, reset, back = run.read, run.left, run.reset, run.back
	}
	keep, tried := up != nil && up.kept != nil, len(back) // a key no registration takes stays; the resets made when the renames last ran
	// Each judgment writes an items map: a copy of the one made once
	alone := base.alone()
	judge := func(read keysRead) error {
		round := alone
		round.items = maps.Clone(alone.items)
		return c.judged(round, read, doc.Bytes(), nil, nil)
	}
	asked := false // a key was to go
	// A reset is per registered path: its key goes whole, so the default stands
	resetPath := func(path string, reason error) {
		key := toml.Key(strings.Split(path, "."))
		reset, gone, back = append(reset, Change{Kind: ChangeReset, Path: path, Err: reason}), append(gone, key), append(back, key)
		delete(read.values, path)
	}
	// An open table's key goes alone; it stands reset if the fill brings the template's back
	var keyed []openReset
	resetKey := func(path, name string, reason error) {
		key := append(toml.Key(strings.Split(path, ".")), name)
		table := maps.Clone(read.values[path].(map[string]any))
		delete(table, name)
		read.values[path], keyed = table, append(keyed, openReset{len(reset), path, name})
		reset, gone = append(reset, Change{Kind: ChangeReset, Path: key.String(), Err: reason}), append(gone, key)
	}
	if keep {
		read.unknown = nil
	}
	seen := make(map[string]bool)
	for i, name := range read.unknown {
		dropped = append(dropped, Change{Kind: ChangeDropped, Path: name})
		if key := read.strays[i]; !seen[key.String()] {
			seen[key.String()], gone = true, append(gone, key)
		}
	}
	for _, path := range read.scalars {
		resetPath(path, wrapError(ErrTypeMismatch, errTable()))
	}
	read.unknown, read.strays, read.scalars = nil, nil, nil
	// Each round resets what a type, then the validators, refuse of what the document still holds; one that resets nothing ends it
	for {
		asked = asked || len(gone) > 0
		if err := remove(doc, gone, &left); err != nil {
			return nil, nil, err
		}
		gone = nil
		refusal := judge(read)
		if refusal == nil {
			if run == nil || len(back) == tried {
				break
			}
			// A key kept beside its path, which was reset since, takes the path's place now, not at the next upgrade
			made := len(run.renamed)
			run.left = left
			if err := up.rename(run); err != nil {
				return nil, nil, err
			}
			read, left, tried = run.read, run.left, len(back)
			read.unknown, read.strays, read.scalars = nil, nil, nil
			if len(run.renamed) == made {
				break
			}
			continue
		}
		kind := ErrValidation // a validator's refusal, unless a type's
		if f, ok := refusal.(*failure); ok && f.kind == ErrTypeMismatch {
			kind = ErrTypeMismatch
		}
		// The first refusal at a path or a key stands; a path reset whole takes its keys' with it
		whole, keys := make(map[string]error), make(map[string]map[string]error)
		for _, named := range keyErrors(refusal, nil) {
			for path, value := range read.values {
				switch name, held, why := base.openKey(path, named, value); {
				case held:
					if keys[path] == nil {
						keys[path] = make(map[string]error)
					}
					if _, said := keys[path][name]; !said {
						keys[path][name] = wrapError(kind, why)
					}
				case related(path, named.Path):
					if _, said := whole[path]; !said {
						whole[path] = wrapError(kind, named.reason())
					}
				}
			}
		}
		for _, path := range slices.Sorted(maps.Keys(read.values)) {
			if reason, ok := whole[path]; ok {
				resetPath(path, reason)
				continue
			}
			for _, name := range slices.Sorted(maps.Keys(keys[path])) {
				resetKey(path, name, keys[path][name])
			}
		}
		if len(gone) == 0 {
			return nil, nil, base.located(refusal, nil, false) // what is refused still is no key the document writes
		}
	}
	var keys []toml.Key // what the fill added
	// A template whose every key the document holds can add none: its cut and the
	// fill are skipped whole, where the budget has what the two could cost
	most := 2*int64(len(base.template)) + int64(len(doc.Bytes()))
	if len(base.template) > 0 && (int64(left) < most || !covered(base.fills, doc.Tree())) {
		src, err := base.fillSource(read, &left)
		if err == nil {
			err = left.spend(int64(len(doc.Bytes())))
		}
		// Where the document holds every key of the source, a fill reads both whole to add none
		if err == nil {
			var sets strings.Builder
			if keyPaths(&sets, make([]byte, 0, 64), src.Tree()); !covered(sets.String(), doc.Tree()) {
				if keys, err = doc.Fill(src); err != nil {
					err = wrapError(ErrFileFormat, err)
				}
			}
		}
		if err != nil {
			return nil, nil, err
		}
	}
	for _, key := range keys {
		whole := slices.ContainsFunc(back, func(r toml.Key) bool { return len(key) >= len(r) && slices.Equal(key[:len(r)], r) })
		if !whole && !slices.ContainsFunc(keyed, func(r openReset) bool { return base.sameKey(r.path, r.name, key) }) {
			added = append(added, Change{Kind: ChangeAdded, Path: key.String()})
		}
	}
	for _, r := range keyed {
		if !slices.ContainsFunc(keys, func(key toml.Key) bool { return base.sameKey(r.path, r.name, key) }) {
			reset[r.at].Kind = ChangeDropped
		}
	}
	// What the edits left must be what they were for: no key to drop, and values
	// that were judged. A text no edit was asked of and none made is as it was read.
	if now := doc.Bytes(); asked || len(now) != len(text) || len(now) > 0 && &now[0] != &text[0] {
		final := base.fileKeys(doc.Tree())
		switch {
		case !keep && len(final.unknown) > 0:
			err = wrapError(ErrFileFormat, fmt.Errorf("the key %s could not be removed", final.unknown[0]))
		case len(final.scalars) > 0:
			err = wrapError(ErrFileFormat, fmt.Errorf("the key %s could not be removed", final.scalars[0]))
		case !reflect.DeepEqual(final.values, read.values):
			err = base.located(judge(final), nil, false)
		}
		if err != nil {
			return nil, nil, err
		}
	}
	if keep {
		// Read last: a key that went with a path reset whole was not kept
		kept = up.kept(base.fileKeys(doc.Tree()).unknown)
	}
	if run != nil {
		if renamed = run.renamed; len(run.refused) > 0 {
			up.unrenamed(run, kept, dropped)
		}
	}
	pathOrder := func(a, b Change) int { return strings.Compare(a.Path, b.Path) }
	slices.SortFunc(reset, pathOrder)
	slices.SortFunc(added, pathOrder)
	lost := slices.DeleteFunc(slices.Clone(reset), func(c Change) bool { return c.Kind != ChangeDropped })
	reset = slices.DeleteFunc(reset, func(c Change) bool { return c.Kind == ChangeDropped })
	return doc, slices.Concat(renamed, kept, dropped, lost, reset, added), nil
}

// openReset is a key of the open table at path that Upgrade reset alone, the
// change at reset[at] saying so
type openReset struct {
	at         int
	path, name string
}

// openKey is the key of value, the document's table at path, that named means
// when path is an open table: the key a type refused there, or the one named
// below path as UnknownKeys spells it. held says the table holds it; why is the
// reason alone.
func (s *state) openKey(path string, named *KeyError, value any) (name string, held bool, why error) {
	table, ok := value.(map[string]any)
	if _, open := s.open[path]; !open || !ok {
		return "", false, nil
	}
	if r, ok := named.in.(*inside); ok && named.Path == path && r.nth == 0 {
		_, held = table[r.key]
		return r.key, held, r.err
	}
	name, below := strings.CutPrefix(named.Path, path+".")
	if _, held = table[name]; below && !held {
		name, below = keyNamed(name)
		_, held = table[name]
	}
	return name, below && held, named.Err
}

// keyNamed is the first segment of rest where rest is a key as toml.Key spells one
func keyNamed(rest string) (string, bool) {
	steps, _ := keySteps(rest)
	key := make(toml.Key, len(steps))
	for i, step := range steps {
		if key[i], _ = step.(string); step != key[i] {
			return "", false
		}
	}
	if len(key) == 0 || key.String() != rest {
		return "", false
	}
	return key[0], true
}

// sameKey reports that key, which a fill added, is name of the open table at
// path in a spelling its key function takes as the same
func (s *state) sameKey(path, name string, key toml.Key) bool {
	at := strings.Split(path, ".")
	return len(key) == len(at)+1 && slices.Equal(key[:len(at)], at) && s.keyID(path, key[len(at)]) == s.keyID(path, name)
}

// keyID is the key k, a key the open table at path takes, stands for
func (s *state) keyID(path, k string) string {
	if keyOf := s.open[path]; keyOf != nil {
		k, _ = keyOf(k)
	}
	return k
}

// remove deletes keys from doc, each with the comments that are its own: one
// edit, which toml parses for once, and once more where a key leaves an inline value
func remove(doc *toml.Document, keys []toml.Key, left *budget) error {
	if len(keys) == 0 {
		return nil
	}
	if err := left.spend(2 * int64(len(doc.Bytes()))); err != nil {
		return err
	}
	if _, err := doc.Delete(keys...); err != nil {
		return wrapError(ErrFileFormat, err)
	}
	return nil
}

// fillSource is the template as Upgrade fills a document from it: less each key
// the registration no longer takes, each table the document holds a table for
// at a registered path, whose value is the document's whole, but an open
// table's, and each key of one the document holds in another spelling
func (s *state) fillSource(held keysRead, left *budget) (*toml.Document, error) {
	src, err := parseDocument(s.template)
	if err != nil {
		return nil, err
	}
	shipped := s.fileKeys(src.Tree())
	cut := slices.Clone(shipped.strays)
	for _, path := range shipped.scalars {
		cut = append(cut, strings.Split(path, "."))
	}
	for _, path := range slices.Sorted(maps.Keys(shipped.values)) {
		table, isTable := shipped.values[path].(map[string]any)
		mine, both := held.values[path].(map[string]any)
		_, open := s.open[path]
		switch _, err := s.admitValue(path, s.items[path], SourceFile, shipped.values[path], false); {
		case err != nil, isTable && both && !open:
			cut = append(cut, strings.Split(path, "."))
		case isTable && both:
			ids := make(map[string]bool, len(mine))
			for k := range mine {
				ids[s.keyID(path, k)] = true
			}
			for _, k := range slices.Sorted(maps.Keys(table)) {
				if _, as := mine[k]; !as && ids[s.keyID(path, k)] {
					cut = append(cut, append(strings.Split(path, "."), k))
				}
			}
		}
	}
	return src, remove(src, cut, left)
}

// keyPaths writes to out the keys table sets, a table of its own by those under
// it: each a path from at, its keys parted by 0xff and ended by 0xfe, which no
// key holds. The order is the maps'.
func keyPaths(out *strings.Builder, at []byte, table map[string]any) {
	for k, v := range table {
		path := append(at, k...)
		if sub, ok := v.(map[string]any); ok && len(sub) > 0 {
			keyPaths(out, append(path, 0xff), sub)
		} else {
			out.Write(path)
			out.WriteByte(0xfe)
		}
	}
}

// covered reports that held has a value at every key of paths, keyPaths' list,
// or over it, down the tables it holds: toml's Fill then finds no key or table
// to add
func covered(paths string, held map[string]any) bool {
	for len(paths) > 0 {
		var path string
		path, paths, _ = strings.Cut(paths, "\xfe")
		for table, more := held, true; more; {
			var k string
			k, path, more = strings.Cut(path, "\xff")
			v, ok := table[k]
			if !ok {
				return false
			}
			if table, ok = v.(map[string]any); !ok {
				break
			}
		}
	}
	return true
}

// related reports that a validator naming refused means the registered path:
// the path itself, one under it, or one it lies in, an element of it too
func related(path, refused string) bool {
	return path == refused || strings.HasPrefix(path, refused+".") ||
		strings.HasPrefix(refused, path+".") || strings.HasPrefix(refused, path+"[")
}

// keyErrors adds every KeyError err holds, down each error of a joined one
func keyErrors(err error, found []*KeyError) []*KeyError {
	switch e := err.(type) {
	case *KeyError:
		return append(found, e)
	case interface{ Unwrap() []error }:
		for _, each := range e.Unwrap() {
			found = keyErrors(each, found)
		}
	case interface{ Unwrap() error }:
		return keyErrors(e.Unwrap(), found)
	}
	return found
}

// documentError starts err, a refusal of the document s holds, with the file s
// names, unless the validators worded it
func documentError(s Store, err error) error {
	if errors.Is(err, ErrValidation) {
		return err
	}
	return storeError(s, err)
}

// amend is Update of s. An error of s starts with the file a FileStore names;
// edit's own comes back as edit worded it.
func amend(s Store, edit func(old []byte) ([]byte, error)) error {
	var own error
	err := Update(s, func(old []byte) (data []byte, err error) {
		data, own = edit(old)
		return data, own
	})
	if own != nil {
		return own
	}
	return storeError(s, err)
}

// LoadUpgraded is LoadStore of s's document as Upgrade leaves it, and returns
// what Upgrade did. s is not written: WriteUpgrade does that. A watcher takes
// the bytes s holds as loaded, and reloads later ones as they are, never upgraded.
func (c *Config) LoadUpgraded(s Store) ([]Change, error) {
	s, generation := kept(s), c.generation()
	if err := usable(s); err != nil {
		return nil, err
	}
	data, err := s.Load()
	if err != nil {
		return nil, storeError(s, err)
	}
	sum := digestOf(data)
	c.mutex.RLock()
	base := c.state
	c.mutex.RUnlock()
	doc, changes, err := c.upgraded(base, data)
	if err = documentError(s, err); err == nil {
		// The text is the document's own, or, with nothing changed, the bytes s gave
		out := doc.Bytes()
		if out == nil || !fresh(s) {
			out = append([]byte{}, out...)
		}
		// The validators' refusal tells the lines of what s holds, not of the text applied
		var applied *candidate
		err = c.publish(func(next *candidate) error {
			applied = next
			err := next.apply(doc.Tree(), out, sum, s)
			next.withLines = nil
			return err
		})
		if err != nil && applied != nil {
			err = applied.located(err, data, true)
		}
	}
	if err != nil {
		c.refuse(sum, generation)
		return nil, err
	}
	return changes, nil
}

// WriteUpgrade stores s's document as Upgrade leaves it, by Update, and returns
// what Upgrade did. With nothing to do, and in a store that holds nothing,
// nothing is stored, though a FileStore's directory is made for its lock. No
// source changes: LoadUpgraded loads.
func (c *Config) WriteUpgrade(s Store) (changes []Change, err error) {
	if err := usable(s); err != nil {
		return nil, err
	}
	err = amend(s, func(old []byte) ([]byte, error) {
		if old == nil {
			return nil, nil
		}
		out, made, err := c.Upgrade(old)
		changes = made
		return out, documentError(s, err)
	})
	if err != nil {
		return nil, err
	}
	return changes, nil
}

// Persist stores in s what the program changed: the runtime value of each path
// set since a Persist last stored it, by one Update of s's document, a file not
// there yet starting as the template. Nothing else is written, a command-line
// or environment value never. A failure stores nothing and the next call tries
// all of it again. No source changes: a load brings in what others wrote.
func (c *Config) Persist(s Store) error {
	if err := usable(s); err != nil {
		return err
	}
	c.writing.Lock()
	defer c.writing.Unlock()
	c.mutex.RLock()
	base := c.state
	owed := make(map[string]any, len(c.pending)) // by path, the runtime value as held
	for path := range c.pending {
		if value, held := base.items[path].held(SourceRuntime); held {
			owed[path] = value
		}
	}
	c.mutex.RUnlock()
	if len(owed) == 0 {
		return nil
	}
	values := make(map[string]any, len(owed))
	for _, path := range slices.Sorted(maps.Keys(owed)) {
		value, err := base.fileForm(path, owed[path])
		if err != nil {
			return storeError(s, err)
		}
		values[path] = value
	}
	// The document must load as a Config of the defaults alone takes it, or it is not stored
	err := amend(s, func(old []byte) ([]byte, error) {
		data, root, err := base.edit(old, base.template, values, true)
		if err != nil || old != nil && bytes.Equal(old, data) {
			return data, documentError(s, err)
		}
		if root == nil {
			if root, err = parse(data); err != nil {
				return nil, documentError(s, err)
			}
		}
		return data, c.judge(base, base.fileKeys(root), data, old, s)
	})
	if err != nil {
		return err
	}
	c.mutex.Lock()
	defer c.mutex.Unlock()
	// A value set again meanwhile is still owed; one taken away is not
	for path := range c.pending {
		now, held := c.items[path].held(SourceRuntime)
		if value, written := owed[path]; !held || written && reflect.DeepEqual(now, value) {
			delete(c.pending, path)
		}
	}
	return nil
}

// edited is the text Persist, Save and SaveSource store: old, what the store
// holds, else start, else nothing, with each of values, by path, set where the
// text reads otherwise. Keys no path takes stay, but in a held list's table none
// pairs with, and a nil value, one with no TOML form, leaves its key as it is.
func (s *state) edited(old, start []byte, values map[string]any) ([]byte, error) {
	data, _, err := s.edit(old, start, values, false)
	return data, err
}

// edit is edited, with the tree its text parses to where a document was
// edited, nil where the values alone were written. over lays a table marked
// overlay over the document's own keys, as Persist writes what the program set.
func (s *state) edit(old, start []byte, values map[string]any, over bool) ([]byte, map[string]any, error) {
	text := old
	if old == nil {
		text = slices.Clone(start) // a store is never handed the Config's own bytes
	}
	if len(text) == 0 {
		data, err := marshalSaved(values)
		if err != nil {
			return nil, nil, wrapError(ErrFileFormat, err)
		}
		return data, nil, nil
	}
	doc, err := parseDocument(text)
	if err != nil {
		return nil, nil, err
	}
	var (
		differ    []string
		write     []any
		costliest string // the path whose edits cost the most, which a refusal names
		most      int64
	)
	cost := work{size: int64(len(text))}
	for _, path := range slices.Sorted(maps.Keys(values)) {
		have, held := heldAt(doc.Tree(), path)
		want := values[path]
		if over && overlaid(s.marks, path) {
			want = laidOver(have, want, s.open[path])
		}
		if want == nil || held && s.reads(s.items[path], have, want) {
			continue
		}
		value := keeping(want, have, reflect.TypeOf(s.items[path].defaultValue), 0)
		if single(s.marks, path) {
			value = s.asWritten(s.items[path], have, value)
		}
		differ, write = append(differ, path), append(write, value)
		// Set finds the key twice, and parses a table's text again before it starts
		was := cost.spent
		switch cost.charge(0, 2); have.(type) {
		case map[string]any, []map[string]any:
			cost.charge(1, 0)
		}
		if cost.set(path[strings.LastIndexByte(path, '.')+1:], have, value); cost.spent-was > most {
			costliest, most = path, cost.spent-was
		}
	}
	left := budget(editBudget)
	if err := left.spend(cost.spent); err != nil {
		return nil, nil, placed(costliest, err)
	}
	for i, path := range differ {
		if err := doc.Set(strings.Split(path, "."), write[i]); err != nil {
			return nil, nil, wrapError(ErrFileFormat, err)
		}
	}
	return doc.Bytes(), doc.Tree(), nil
}

// work is what toml does to a text, in bytes: a parse of it whole after each
// edit, and finds, walks of its statements to a key, each a sixteenth of a parse
// as measured. size is the text's, grown by what each edit adds.
type work struct{ size, spent int64 }

func (w *work) charge(parses, finds int) { w.spent += int64(16*parses+finds) * w.size / 16 }

// write charges toml's write of want at key over have, nil if not held: the text
// grows by what the spelling of want adds to that of have, then is parsed
func (w *work) write(key string, have, want any) {
	spelled := func(v any) int64 {
		text, _ := toml.Marshal(map[string]any{key: v})
		return int64(len(text))
	}
	if w.spent <= editBudget { // past it the refusal is due whatever the size
		w.size += max(0, spelled(want)-spelled(have))
	}
	w.charge(1, 0)
}

// set adds what toml's set does to make have, nil if not held, read as want at
// key: a write for each key it writes or adds, a parse for each it drops, a nil
// one among them, a find for each it looks up, in toml's order. A table written
// inline costs one write.
func (w *work) set(key string, have, want any) {
	switch was := have.(type) {
	case nil:
		w.write(key, nil, want)
	case map[string]any:
		now, _ := want.(map[string]any)
		for k := range was {
			if now[k] == nil {
				w.charge(1, 1)
			}
		}
		keys := slices.Sorted(maps.Keys(now))
		if _, ok := now["macro"]; ok { // toml writes a macro invocation's macro, then its each, first
			lead := map[string]int{"macro": 2, "each": 1}
			slices.SortStableFunc(keys, func(a, b string) int { return lead[b] - lead[a] })
		}
		for _, k := range keys {
			if now[k] != nil {
				w.charge(0, 1)
				w.set(k, was[k], now[k])
			}
		}
	case []map[string]any:
		w.tables(key, was, want)
	default:
		if !alike(was, want) {
			w.write(key, was, want)
		}
	}
}

// tables adds what toml's setTables does: a parse for each table dropped, a set
// for each pair that reads otherwise, and one write of those added
func (w *work) tables(key string, was []map[string]any, want any) {
	now, _ := want.([]any)
	var added []any
	for _, st := range align(was, now, alignLimit) {
		switch {
		case st[1] < 0:
			w.charge(1, 1)
		case st[0] < 0:
			added = append(added, now[st[1]])
		case !alike(was[st[0]], now[st[1]]):
			w.charge(0, 1)
			w.set(key, was[st[0]], now[st[1]])
		}
	}
	if added != nil {
		w.charge(0, 1)
		w.write(key, nil, added)
	}
}

// alignLimit is toml's own: past that many pairs in a middle, align compares no
// table with each other one
const alignLimit = 1 << 12

// align pairs was's tables with now's as toml's own align does, -1 for one only
// the other has: those that read alike, then between them the kin, each by the
// longest run of them where a middle holds at most limit pairs, and what is left
// by its place
func align(was []map[string]any, now []any, limit int) [][2]int {
	steps := make([][2]int, 0, max(len(was), len(now)))
	var pair func(i, a, j, b int, levels []func(x, y any) bool)
	pair = func(i, a, j, b int, levels []func(x, y any) bool) {
		if len(levels) == 0 {
			for ; i < a && j < b; i, j = i+1, j+1 {
				steps = append(steps, [2]int{i, j})
			}
			for ; i < a; i++ {
				steps = append(steps, [2]int{i, -1})
			}
			for ; j < b; j++ {
				steps = append(steps, [2]int{-1, j})
			}
			return
		}
		is := levels[0]
		for ; i < a && j < b && is(was[i], now[j]); i, j = i+1, j+1 {
			steps = append(steps, [2]int{i, j})
		}
		end := 0 // the pairs alike that close the run
		for a-end > i && b-end > j && is(was[a-end-1], now[b-end-1]) {
			end++
		}
		if x, y := was[i:a-end], now[j:b-end]; len(x) > 0 && len(y) > 0 && len(x) <= limit/len(y) {
			r := len(y) + 1
			run := make([]int, (len(x)+1)*r) // the most pairs alike from each pair on
			for p := len(x) - 1; p >= 0; p-- {
				for q := len(y) - 1; q >= 0; q-- {
					if run[p*r+q] = max(run[(p+1)*r+q], run[p*r+q+1]); is(x[p], y[q]) {
						run[p*r+q] = run[(p+1)*r+q+1] + 1
					}
				}
			}
			for p, q, i0, j0 := 0, 0, i, j; p < len(x) && q < len(y); {
				switch {
				case is(x[p], y[q]):
					pair(i, i0+p, j, j0+q, levels[1:])
					steps = append(steps, [2]int{i0 + p, j0 + q})
					i, j, p, q = i0+p+1, j0+q+1, p+1, q+1
				case run[(p+1)*r+q] >= run[p*r+q+1]:
					p++
				default:
					q++
				}
			}
		}
		pair(i, a-end, j, b-end, levels[1:])
		for ; end > 0; end-- {
			steps = append(steps, [2]int{a - end, b - end})
		}
	}
	pair(0, len(was), 0, len(now), []func(x, y any) bool{alike, kin})
	return steps
}

// kin is toml's: two tables half the keys of the larger of which, or more, read
// alike in both
func kin(have, want any) bool {
	x, ok := have.(map[string]any)
	y, other := want.(map[string]any)
	if !ok || !other {
		return false
	}
	n := 0
	if len(x) <= len(y) { // the smaller side: a large held table meets each wanted one
		for k, v := range x {
			if alike(v, y[k]) {
				n++
			}
		}
	} else {
		for k, w := range y {
			if alike(x[k], w) {
				n++
			}
		}
	}
	return n > 0 && written(x, 2*n) <= 2*n && written(y, 2*n) <= 2*n
}

// written counts the keys of a table toml writes, a nil one it omits, up to one
// past limit: the callers ask only whether it is past
func written(m map[string]any, limit int) (n int) {
	for _, v := range m {
		if v != nil {
			if n++; n > limit {
				break
			}
		}
	}
	return n
}

// alike reports that toml reads want, as Set writes it, the same as have, a
// value it parsed, and so writes nothing there
func alike(have, want any) bool {
	if now, ok := want.(map[string]any); ok {
		was, ok := have.(map[string]any)
		if !ok || written(now, len(was)) != len(was) {
			return false
		}
		for k, v := range now {
			if old, held := was[k]; v != nil && (!held || !alike(old, v)) {
				return false
			}
		}
		return true
	}
	v, h := reflect.ValueOf(want), reflect.ValueOf(have)
	switch v.Kind() {
	case reflect.Slice, reflect.Array:
		if h.Kind() != reflect.Slice || h.Len() != v.Len() {
			return false
		}
		for i := range v.Len() {
			if !alike(h.Index(i).Interface(), v.Index(i).Interface()) {
				return false
			}
		}
		return true
	case reflect.Bool:
		return have == v.Bool()
	case reflect.String:
		return have == v.String()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return have == v.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return v.Uint() <= math.MaxInt64 && have == int64(v.Uint())
	case reflect.Float32, reflect.Float64:
		f, err := strconv.ParseFloat(strconv.FormatFloat(v.Float(), 'g', -1, v.Type().Bits()), 64)
		old, ok := have.(float64)
		return err == nil && ok && math.Float64bits(old) == math.Float64bits(f)
	}
	return v.IsValid() && v.Comparable() && have == want
}

// keeping is want, the value to write where a document holds have, with the
// keys of have that t does not take, as untaken finds them, so that writing it
// removes none. A list's table keeps those of the held one whose taken keys read
// the same, the one at its place first, else between two such in order those of
// the one align pairs it with, kin where the counts differ.
func keeping(want, have any, t reflect.Type, depth int) any {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || atomicType(t) || depth > maxValueDepth {
		return want
	}
	switch t.Kind() {
	case reflect.Struct, reflect.Map:
		to, ok := want.(map[string]any)
		from, held := have.(map[string]any)
		if !ok || !held {
			return want
		}
		out := maps.Clone(to)
		for k, v := range from {
			if elem := keyType(t, k); elem == nil {
				out[k] = v
			} else if w, set := to[k]; set {
				out[k] = keeping(w, v, elem, depth+1)
			}
		}
		return out
	case reflect.Slice, reflect.Array:
		to, ok := want.([]any)
		from := reflect.ValueOf(have)
		if !ok || !from.IsValid() || from.Kind() != reflect.Slice {
			return want
		}
		// form is a table's taken keys as a file holds them, nil for one that does not
		// decode; text spells it one way (fmt sorts a map's keys), so tables pair by a lookup
		form := func(v any) (any, string) {
			out := reflect.New(t.Elem()).Elem()
			if decodeInto(v, out, 0, false) != nil {
				return nil, ""
			}
			plain, err := fileValue(out, 0)
			if err != nil {
				return nil, ""
			}
			return plain, fmt.Sprintf("%#v", plain)
		}
		was, wasText, now := make([]any, from.Len()), make([]string, from.Len()), make([]any, len(to))
		waiting := make(map[string][]int) // by text, the held tables, in order
		for j := range was {
			was[j], wasText[j] = form(from.Index(j).Interface())
			waiting[wasText[j]] = append(waiting[wasText[j]], j)
		}
		delete(waiting, "")
		pair, taken := make([]int, len(to)), make([]bool, len(was)) // pair: 1 + the held table's index
		// run is, by length, the last pair of the rising run ending lowest; back, the pair before each
		run, back := []int(nil), make([]int, len(to))
		for i := range to {
			var s string
			now[i], s = form(to[i])
			for len(waiting[s]) > 0 && taken[waiting[s][0]] {
				waiting[s] = waiting[s][1:]
			}
			if len(waiting[s]) == 0 {
				continue
			}
			j := waiting[s][0]
			if i < len(was) && !taken[i] && wasText[i] == s {
				j = i // of tables that read the same, the one at its place
			}
			pair[i], taken[j] = j+1, true
			k, _ := slices.BinarySearchFunc(run, pair[i], func(r, j int) int { return pair[r] - j })
			if back[i] = -1; k > 0 {
				back[i] = run[k-1]
			}
			if k == len(run) {
				run = append(run, i)
			} else {
				run[k] = i
			}
		}
		// toml keeps a table's text where the order holds: between two pairs of the longest
		// run, the tables left pair as its align pairs them by their taken keys, only kin
		// where the counts differ, a place pair there being as likely one gone beside one
		// new. A pair off the run is a table moved, which toml writes anew, its keys its own.
		ends, wanted, held := [][2]int{{len(to), len(was)}}, []int(nil), []int(nil)
		for i := slices.Concat([]int{-1}, run)[len(run)]; i >= 0; i = back[i] {
			ends = append(ends, [2]int{i, pair[i] - 1})
		}
		ends = append(ends, [2]int{-1, -1})
		for k := 1; k < len(ends); k++ {
			wanted, held = wanted[:0], held[:0]
			for i := ends[k][0] + 1; i < ends[k-1][0]; i++ {
				if pair[i] == 0 {
					wanted = append(wanted, i)
				}
			}
			for j := ends[k][1] + 1; j < ends[k-1][1]; j++ {
				if !taken[j] {
					held = append(held, j)
				}
			}
			x, y, keys := make([]map[string]any, len(held)), make([]any, len(wanted)), 0
			for n, j := range held {
				x[n], _ = was[j].(map[string]any)
				keys += len(x[n])
			}
			for n, i := range wanted {
				y[n] = now[i]
				m, _ := y[n].(map[string]any)
				keys += len(m)
			}
			// align's longest run walks each table once per table of the other side: past
			// a bound the gap pairs by the runs at either end and by place alone
			limit := alignLimit
			if keys > alignLimit<<6/max(len(x), len(y), 1) {
				limit = 0
			}
			for _, st := range align(x, y, limit) {
				if st[0] >= 0 && st[1] >= 0 && (len(x) == len(y) || kin(x[st[0]], y[st[1]])) {
					pair[wanted[st[1]]] = held[st[0]] + 1
				}
			}
		}
		out := slices.Clone(to)
		for i, j := range pair {
			if j > 0 {
				out[i] = keeping(to[i], from.Index(j-1).Interface(), t.Elem(), depth+1)
			}
		}
		return out
	}
	return want
}

// heldAt is what tree holds at path, and whether it holds anything there
func heldAt(tree map[string]any, path string) (any, bool) {
	var at any = tree
	for key := range strings.SplitSeq(path, ".") {
		table, ok := at.(map[string]any)
		if !ok {
			return nil, false
		}
		if at, ok = table[key]; !ok {
			return nil, false
		}
	}
	return at, true
}

// reads reports that have, a value a document holds, reads as want in item's
// type: 0 on a float path reads as 0.0, and is not written again
func (s *state) reads(item configItem, have, want any) bool {
	a, err := s.typedValue(item, have, false)
	if err != nil {
		return false
	}
	b, err := s.typedValue(item, want, false)
	return err == nil && reflect.DeepEqual(a, b)
}

// laidOver is want, a table to write, over the keys of have, the table a
// document holds: a key want lacks, or holds no value for, stays the document's.
// Under keyOf, an open table's, the document's other spellings of a name want
// sets go, so the document reads the name as want holds it.
func laidOver(have, want any, keyOf keyNames) any {
	was, held := have.(map[string]any)
	now, table := want.(map[string]any)
	if !held || !table {
		return want
	}
	out := maps.Clone(was)
	var set map[string]bool // the names want sets
	for k, v := range now {
		if v == nil {
			continue
		}
		if out[k] = v; keyOf != nil {
			if name, takes := keyOf(k); takes {
				if set == nil {
					set = make(map[string]bool)
				}
				set[name] = true
			}
		}
	}
	for k := range was {
		if len(set) > 0 && now[k] == nil {
			if name, takes := keyOf(k); takes && set[name] {
				delete(out, k)
			}
		}
	}
	return out
}

// asWritten is want, a table to write at item's path, marked single, with each
// key's value as have, the table a document holds, wrote it where that reads
// the same: one value is not written again as a list
func (s *state) asWritten(item configItem, have, want any) any {
	was, held := have.(map[string]any)
	now, table := want.(map[string]any)
	if !held || !table {
		return want
	}
	out := maps.Clone(now)
	for k, v := range was {
		if w, set := now[k]; set && s.reads(item, map[string]any{k: v}, map[string]any{k: w}) {
			out[k] = v
		}
	}
	return out
}

// Save sets each registered path's effective value, in its default's type, in
// the TOML file at path. It edits the text the file holds now: comments, layout,
// values that read the same and keys no path takes, but in a list's table none
// pairs with, stay as written. A file not there starts as the template, else holds
// the values alone. What does not parse, or what the store refuses, is never written.
func (c *Config) Save(path string) error { return c.save(path, "") }

// SaveSource is Save of the values source holds, into a file that never starts
// as the template
func (c *Config) SaveSource(path string, source Source) error {
	if !validSource(source) {
		return wrapError(ErrTypeMismatch, fmt.Errorf("invalid source %q", source))
	}
	return c.save(path, source)
}

func (c *Config) save(path string, source Source) error {
	file := c.fileStore(path)
	if err := usable(file); err != nil {
		return err
	}
	c.writing.Lock()
	defer c.writing.Unlock()
	c.mutex.RLock()
	base := c.state
	c.mutex.RUnlock()
	saved, err := base.saved(source)
	if err != nil {
		return storeError(file, err)
	}
	start := base.template
	if source != "" {
		start = nil
	}
	return amend(file, func(old []byte) ([]byte, error) {
		data, err := base.edited(old, start, saved)
		if err == nil {
			// A comment holding a rune that can hide text has no escape to be written as
			if err = toml.CheckComments(data); err != nil {
				err = wrapError(ErrFileFormat, err)
			}
		}
		return data, documentError(file, err)
	})
}

// saved gives each registered path the value source holds, "" naming the
// effective one, as a file holds it; nil for none
func (s *state) saved(source Source) (map[string]any, error) {
	saved := make(map[string]any, len(s.items))
	for _, path := range slices.Sorted(maps.Keys(s.items)) {
		value, _ := sourceValue(s.items[path], source)
		value, err := s.fileForm(path, value)
		if err != nil {
			return nil, err
		}
		saved[path] = value
	}
	return saved, nil
}

// fileForm is value as a file holds it, in the type of path's item, so the text
// "9090" saves as 9090; nil for one with no TOML form. A value no file can hold
// is a KeyError at path.
func (s *state) fileForm(path string, value any) (any, error) {
	if value == nil {
		return nil, nil
	}
	value, err := s.typedValue(s.items[path], value, false)
	if err == nil {
		value, err = fileValue(reflect.ValueOf(value), 0)
	}
	if err != nil {
		return nil, wrapError(ErrFileFormat, keyError(path, err))
	}
	return value, nil
}

func marshalSaved(saved map[string]any) ([]byte, error) {
	nested := make(map[string]any)
	for path, value := range saved {
		if value != nil {
			setNestedValue(nested, path, value)
		}
	}
	return toml.Marshal(nested)
}

func fileValue(v reflect.Value, depth int) (any, error) {
	if depth > maxValueDepth {
		return nil, fmt.Errorf("file value nesting exceeds %d", maxValueDepth)
	}
	for v.IsValid() && (v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface) {
		if v.IsNil() {
			return nil, nil
		}
		v = v.Elem()
		depth++
		if depth > maxValueDepth {
			return nil, fmt.Errorf("cyclic pointer")
		}
	}
	if !v.IsValid() {
		return nil, nil
	}
	switch v.Type() {
	case durationType:
		return time.Duration(v.Int()).String(), nil
	case timeType:
		return v.Interface().(time.Time).Format(time.RFC3339Nano), nil
	}
	if t := v.Type(); atomicType(t) {
		// No address has no TOML form: String's "<nil>" is none a load takes
		if v.Kind() == reflect.Slice && v.Len() == 0 || netNamed(t, "IPNet") && v.Field(0).Len() == 0 {
			return nil, nil
		}
		u := reflect.New(t) // a URL's and a network's String is the pointer's
		u.Elem().Set(v)
		return u.Interface().(fmt.Stringer).String(), nil
	}
	switch v.Kind() {
	case reflect.Struct:
		s := shapeOf(v.Type())
		out := make(map[string]any, len(s.fields))
		for i := range s.fields {
			f := &s.fields[i]
			value, err := fileValue(v.Field(f.index), depth+1)
			if err != nil {
				return nil, &inside{step{key: f.key}, err}
			}
			if i == s.distinct {
				return nil, s.repeated()
			}
			out[f.key] = value
		}
		return out, nil
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String {
			return nil, fmt.Errorf("map keys must be strings")
		}
		out := make(map[string]any, v.Len())
		it := v.MapRange()
		for it.Next() {
			value, err := fileValue(it.Value(), depth+1)
			if err != nil {
				return nil, &inside{step{key: it.Key().String()}, err}
			}
			out[it.Key().String()] = value
		}
		return out, nil
	case reflect.Array, reflect.Slice:
		out := make([]any, v.Len())
		for i := range out {
			value, err := fileValue(v.Index(i), depth+1)
			if err != nil {
				return nil, &inside{step{nth: i + 1}, err}
			}
			out[i] = value
		}
		return out, nil
	case reflect.Uint, reflect.Uint64, reflect.Uintptr:
		if v.Uint() > math.MaxInt64 {
			return nil, errors.New("exceeds the TOML integer range")
		}
	}
	return v.Interface(), nil
}
