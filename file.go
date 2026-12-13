package config

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"math/rand/v2"
	"net"
	"net/url"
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

// updating makes Update one read and write at a time in this process: not every
// host locks across processes
var updating sync.Mutex

// Update replaces s's document with edit's result: under s's lock when it offers
// one, it loads the document, old being nil when s holds nothing, and stores the
// result only when it differs from old. edit must not call Update.
func Update(s Store, edit func(old []byte) ([]byte, error)) error {
	updating.Lock()
	defer updating.Unlock()
	if locker, ok := s.(interface{ Lock() (func(), error) }); ok {
		unlock, err := locker.Lock()
		if err != nil {
			return err
		}
		defer unlock()
	}
	old, err := s.Load()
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
	return s.Store(data)
}

// FileStore is the TOML file at Path, read and written under Security's checks.
// A file Store makes gets Mode, 0600 when zero; Lock waits LockWait for another
// writer, a second when zero.
type FileStore struct {
	Path     string
	Security SecurityOptions
	Mode     fs.FileMode
	LockWait time.Duration
}

type fileSnapshot struct {
	data   []byte
	info   os.FileInfo
	digest [32]byte
}

// limit is the most bytes a file holds, read or stored
func (o SecurityOptions) limit() int64 {
	if o.MaxFileSize > 0 {
		return o.MaxFileSize
	}
	return DefaultMaxFileSize
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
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
	snapshot, err := f.read(context.Background())
	if err != nil {
		return nil, err
	}
	return snapshot.data, nil
}

// read is Load with what a watcher needs beside the text. It reads a regular
// file and checks the opened descriptor, not just the pathname.
func (f FileStore) read(ctx context.Context) (*fileSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := f.climbs(); err != nil {
		return nil, err
	}
	info, err := os.Stat(f.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, errors.ErrUnsupported) {
			return nil, wrapError(ErrConfigNotFound, err)
		}
		return nil, wrapError(ErrFileAccess, err)
	}
	if !info.Mode().IsRegular() {
		return nil, wrapError(ErrFileAccess, errRegular)
	}
	file, err := openConfig(f.Path)
	if err != nil {
		return nil, wrapError(ErrFileAccess, err)
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return nil, wrapError(ErrFileAccess, err)
	}
	if !info.Mode().IsRegular() {
		return nil, wrapError(ErrFileAccess, errRegular)
	}
	if f.Security.EnforceFileOwnership {
		if err := checkFileOwner(info); err != nil {
			return nil, err
		}
	}
	limit := f.Security.limit()
	if info.Size() > limit {
		return nil, wrapError(ErrFileAccess, fmt.Errorf("exceeds maximum size %d", limit))
	}
	var reader io.Reader = contextReader{ctx, file}
	if limit < math.MaxInt64 {
		reader = io.LimitReader(reader, limit+1)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, wrapError(ErrFileAccess, err)
	}
	if int64(len(data)) > limit {
		return nil, wrapError(ErrFileAccess, fmt.Errorf("exceeds maximum size %d", limit))
	}
	after, err := file.Stat()
	if err != nil {
		return nil, wrapError(ErrFileAccess, err)
	}
	if info.Size() != after.Size() || !info.ModTime().Equal(after.ModTime()) {
		return nil, wrapError(ErrFileAccess, errors.New("changed during read"))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &fileSnapshot{data, after, sha256.Sum256(data)}, nil
}

// openConfig opens without blocking: a FIFO swapped in after the Stat cannot
// hang open(2), and a regular-looking file whose reads block (/proc/kmsg)
// fails its read instead
func openConfig(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|openNonBlock, 0)
}

// maxLinks bounds the links a store follows from Path to its file
const maxLinks = 8

// target follows the links at Path to the file a store replaces: the directory
// that holds it, its name there, what stands there, nil for nothing yet, and
// the links passed on the way. A link to nothing is refused.
func (f FileStore) target() (dir, name string, held fs.FileInfo, links []fs.FileInfo, err error) {
	if err := f.climbs(); err != nil {
		return "", "", nil, nil, err
	}
	for path := f.Path; ; {
		// No path is cleaned by its text: ".." after a linked directory is the system's to read
		dir, name = filepath.Split(path)
		if name == "" || name == "." || name == ".." {
			return "", "", nil, nil, wrapError(ErrFileAccess, errRegular)
		}
		held, err = os.Lstat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist) && len(links) > 0:
			return "", "", nil, nil, wrapError(ErrFileAccess, errors.New("the link names no file"))
		case errors.Is(err, fs.ErrNotExist):
			held, err = nil, nil
		case err == nil && held.Mode()&fs.ModeSymlink != 0 && len(links) == maxLinks:
			err = errors.New("too many links")
		case err == nil && held.Mode()&fs.ModeSymlink != 0:
			links = append(links, held)
			next, err := os.Readlink(path)
			if err != nil {
				return "", "", nil, nil, wrapError(ErrFileAccess, err)
			}
			if path = next; !filepath.IsAbs(next) {
				path = dir + next
			}
			continue
		}
		if err != nil {
			return "", "", nil, nil, wrapError(ErrFileAccess, err)
		}
		if dir == "" {
			dir = "."
		}
		return dir, name, held, links, nil
	}
}

var errOwnerLost = wrapError(ErrFileOwner, errors.New("the file belongs to another user, and the writer cannot leave it theirs"))

// refuses says why a store may not replace held, the file its links lead to: a
// link of another user than the file's, what is no regular file, a file no one
// may write, another user's the writer cannot leave theirs, and what Load refuses
func (f FileStore) refuses(held fs.FileInfo, links []fs.FileInfo) error {
	if held == nil {
		return nil
	}
	uid, owned := owner(held)
	for _, link := range links {
		if by, _ := owner(link); owned && by != uid {
			return wrapError(ErrFileOwner, errors.New("a link and the file it names belong to different users"))
		}
	}
	switch {
	case !held.Mode().IsRegular():
		return wrapError(ErrFileAccess, errRegular)
	case held.Mode().Perm()&0o222 == 0:
		return wrapError(ErrFileAccess, errors.New("the file is read-only"))
	case owned && int(uid) != os.Geteuid() && os.Geteuid() != 0:
		return errOwnerLost
	case f.Security.EnforceFileOwnership:
		return checkFileOwner(held)
	}
	return nil
}

// destination is target under every refusal Store makes before it writes: what
// refuses names, and a directory, the nearest there is, the writer may not write
func (f FileStore) destination() (dir, name string, held fs.FileInfo, err error) {
	dir, name, held, links, err := f.target()
	if err == nil {
		err = f.refuses(held, links)
	}
	if err != nil {
		return "", "", nil, err
	}
	at := dir
	info, err := os.Stat(at)
	for errors.Is(err, fs.ErrNotExist) && filepath.Dir(at) != at {
		at = filepath.Dir(at)
		info, err = os.Stat(at)
	}
	if err == nil && !info.IsDir() {
		err = fmt.Errorf("%s is not a directory", filepath.Clean(at))
	}
	if err == nil {
		if err = dirWritable(at); err != nil {
			err = &fs.PathError{Op: "write", Path: filepath.Clean(at), Err: err}
		}
	}
	if err != nil {
		return "", "", nil, wrapError(ErrFileAccess, err)
	}
	return dir, name, held, nil
}

// Writable reports what Store would refuse before it writes, and writes nothing
func (f FileStore) Writable() error {
	_, _, _, err := f.destination()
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
	dir, _, _, _, err := f.target()
	if err != nil {
		return func() {}, nil // Load and Store say what is wrong with the path
	}
	_ = os.MkdirAll(dir, DirPermissions)
	return lockDir(dir, wait)
}

// Store replaces the file whole by rename, through a link to the file it names
// when both are one user's. A file there keeps its mode, its owner and, as far
// as the writer may, its group; a new one gets Mode, its missing directories
// DirPermissions. A file no one may write, another user's the writer cannot
// leave theirs, and what Load refuses, are refused.
func (f FileStore) Store(data []byte) error {
	if limit := f.Security.limit(); int64(len(data)) > limit {
		return wrapError(ErrFileAccess, fmt.Errorf("exceeds maximum size %d", limit))
	}
	for try := 0; ; try++ {
		dir, name, held, err := f.destination()
		if err != nil {
			return err
		}
		if err := os.MkdirAll(dir, DirPermissions); err != nil {
			return wrapError(ErrFileAccess, err)
		}
		// What stands there may move between the check and the write: checked again, twice
		if err = f.replace(dir, name, held, data); err != errMoved || try == 2 {
			return err
		}
	}
}

var errMoved = wrapError(ErrFileAccess, errors.New("the file was replaced while it was checked"))

// replace writes data beside name and renames it over held, which must still be
// what stands there. The directory is opened once, so one swapped in after the
// checks never takes the write.
func (f FileStore) replace(dirPath, name string, held fs.FileInfo, data []byte) error {
	dir, err := os.OpenRoot(dirPath)
	if err != nil {
		return wrapError(ErrFileAccess, err)
	}
	defer dir.Close()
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
		return errMoved
	default:
		return wrapError(ErrFileAccess, err)
	}
	var tmp *os.File
	temp := ""
	for tries := 0; tmp == nil; tries++ {
		temp = name + "." + strconv.FormatUint(rand.Uint64(), 36) + ".tmp"
		tmp, err = dir.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil && (tries == 9 || !errors.Is(err, fs.ErrExist)) {
			return wrapError(ErrFileAccess, err)
		}
	}
	defer func() {
		if temp != "" {
			dir.Remove(temp)
		}
	}()
	_, err = tmp.Write(data)
	if err == nil && held != nil {
		err = keepOwner(tmp, held)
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
		return wrapError(ErrFileAccess, err)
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

// A path reads as the user wrote it, a Windows separator and a quote included:
// only what hides stays escaped
var pathText = strings.NewReplacer(`\\`, `\`, `\"`, `"`)

// fileError starts a failed load's text with the file as the caller named it
func fileError(path string, err error) error {
	where := `config file "` + pathText.Replace(debugText(path)) + `"`
	if errors.Is(err, ErrConfigNotFound) {
		return &failure{text: where + " not found", err: err}
	}
	if pe, ok := errors.AsType[*os.PathError](err); ok {
		// The os error names the file again, unquoted: its reason alone is worded
		return &failure{text: where + ": " + pe.Err.Error(), err: err}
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
	root, data, err := readStore(s)
	if err != nil && data == nil {
		return err
	}
	sum := sha256.Sum256(data)
	if err == nil {
		err = c.publish(func(next *candidate) error { return next.applyFile(root, data, sum, s) })
	}
	if err != nil {
		c.refuse(sum)
	}
	return err
}

// usable refuses no store at all, and a FileStore whose name says another format
func usable(s Store) error {
	if s == nil {
		return wrapError(ErrNotConfigured, errors.New("nil store"))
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

// applyFile makes root, the tree data parsed to, the file source, and s the
// store it came from, sum being the digest of what s held. The keys no
// registration takes are listed, and refused under StrictKeys; a refusal is
// worded as LoadStore's.
func (n *candidate) applyFile(root map[string]any, data []byte, sum [32]byte, s Store) error {
	read := n.fileKeys(root)
	err := read.refusal(n.options.StrictKeys)
	if err == nil {
		err = n.replaceSource(SourceFile, read.values)
	}
	if err != nil {
		return storeError(s, err)
	}
	n.setUnknown(SourceFile, read.unknown)
	// A copy of its own, never nil: an empty document was applied too
	n.store, n.document, n.sum, n.fileMoved = s, append([]byte{}, data...), sum, true
	return nil
}

// keysRead is a document's tree read beside the registered paths
type keysRead struct {
	values  map[string]any // by path, the value the document holds for it
	unknown []string       // the keys no registration takes, table by table, named as a document writes them
	strays  []toml.Key     // each of those as Delete takes it, a list's index left out
	scalars []string       // the keys holding a value where registered paths need a table
}

var errTable = errors.New("not a table")

// refusal is what a load makes of the keys before a value is typed: a value
// where a table belongs, at its key, then, when strict, the keys no path takes
func (r keysRead) refusal(strict bool) error {
	switch {
	case len(r.scalars) > 0:
		return refused(r.scalars[0], errTable)
	case strict && len(r.unknown) > 0:
		return wrapError(ErrValidation, &UnknownKeysError{Source: SourceFile, Keys: r.unknown})
	}
	return nil
}

// fileKeys reads root beside the registered paths in one pass, in the tables' key order
func (s *state) fileKeys(root map[string]any) keysRead {
	above := make(map[string]bool) // the tables a registered path lies in
	for path := range s.items {
		for i := strings.LastIndexByte(path, '.'); i > 0; i = strings.LastIndexByte(path[:i], '.') {
			above[path[:i]] = true
		}
	}
	read := keysRead{values: make(map[string]any)}
	var walk func(table map[string]any, at toml.Key)
	walk = func(table map[string]any, at toml.Key) {
		for _, k := range slices.Sorted(maps.Keys(table)) {
			key := append(slices.Clip(at), k)
			path := strings.Join(key, ".")
			item, registered := s.items[path]
			sub, isTable := table[k].(map[string]any)
			switch {
			case strings.Contains(k, "."), !registered && !above[path]: // no registered segment holds a dot
				read.unknown, read.strays = append(read.unknown, key.String()), append(read.strays, key)
			case registered:
				read.values[path] = table[k]
				read.untaken(table[k], reflect.TypeOf(item.defaultValue), key.String(), key, 0)
			case isTable:
				walk(sub, key)
			default:
				read.scalars = append(read.scalars, path)
			}
		}
	}
	walk(root, nil)
	return read
}

// untaken adds the keys of v, the value at name, that t does not take: a struct
// takes its fields' keys and a map every key, each key's value read on by its
// type, and a list's elements by theirs, named name[i]
func (r *keysRead) untaken(v any, t reflect.Type, name string, at toml.Key, depth int) {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || atomicType(t) || depth > maxValueDepth {
		return
	}
	switch t.Kind() {
	case reflect.Struct, reflect.Map:
		table, ok := v.(map[string]any)
		if !ok {
			return
		}
		for _, k := range slices.Sorted(maps.Keys(table)) {
			key, name := append(slices.Clip(at), k), name+"."+toml.Key{k}.String()
			if elem := keyType(t, k); elem != nil {
				r.untaken(table[k], elem, name, key, depth+1)
			} else {
				r.unknown, r.strays = append(r.unknown, name), append(r.strays, key)
			}
		}
	case reflect.Slice, reflect.Array:
		switch list := v.(type) {
		case []any:
			for i, element := range list {
				r.untaken(element, t.Elem(), name+"["+strconv.Itoa(i)+"]", at, depth+1)
			}
		case []map[string]any:
			for i, element := range list {
				r.untaken(element, t.Elem(), name+"["+strconv.Itoa(i)+"]", at, depth+1)
			}
		}
	}
}

// keyType is the type of the value t, a struct or a map, takes at key, nil when
// it takes none there
func keyType(t reflect.Type, key string) reflect.Type {
	if t.Kind() == reflect.Map {
		return t.Elem()
	}
	for i := 0; i < t.NumField(); i++ {
		if f := t.Field(i); f.IsExported() && fieldKey(f) == key && key != "-" {
			return f.Type
		}
	}
	return nil
}

// judge is what a Config of base's paths and defaults alone makes of read, the
// keys of the document data: its types' refusal, starting with the file s
// names, else the validators'. Required paths are not judged: another source
// may set them.
func (c *Config) judge(base state, read keysRead, data []byte, s Store) error {
	next := &candidate{state: base, owned: make(map[string]bool), all: true}
	next.items = make(map[string]configItem, len(base.items))
	for path, item := range base.items {
		item.values = nil
		next.items[path] = item
	}
	next.store, next.unknown, next.args, next.built = nil, nil, nil, false
	err := read.refusal(false)
	if err == nil {
		err = next.replaceSource(SourceFile, read.values)
	}
	if err != nil {
		return storeError(s, err)
	}
	next.setUnknown(SourceFile, read.unknown)
	next.document = data
	return c.check(next)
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
	return c.publish(func(next *candidate) error { return next.setTemplate(root, doc) })
}

// setTemplate makes root, the tree doc parsed to, the defaults, and doc the template
func (n *candidate) setTemplate(root map[string]any, doc []byte) error {
	read := n.fileKeys(root)
	err := read.refusal(false)
	if err == nil && len(read.unknown) > 0 {
		err = wrapError(ErrPathNotRegistered, errors.New(unknownText(read.unknown)))
	}
	for _, path := range slices.Sorted(maps.Keys(read.values)) {
		if err == nil {
			err = n.set(SourceDefault, path, read.values[path])
		}
	}
	if err != nil {
		return placed("template", err)
	}
	if n.template = nil; len(doc) > 0 {
		n.template = slices.Clone(doc)
	}
	return nil
}

// ChangeKind is what an Upgrade did at a key
type ChangeKind string

const (
	ChangeDropped ChangeKind = "dropped" // a key no registration takes went, with its comments
	ChangeReset   ChangeKind = "reset"   // a value its type or a validator refuses went, so the default stands
	ChangeAdded   ChangeKind = "added"   // a key the template sets, which the document lacked, came in
)

// Change is one thing an Upgrade did. Path is the key as UnknownKeys spells
// one; Err is why a value was reset, the reason alone.
type Change struct {
	Kind ChangeKind
	Path string
	Err  error
}

// editBudget is the bytes an Upgrade, a Persist or a Save may make toml parse
// again, which it does whole at every edit
const editBudget = 64 << 20

type budget int64

// spend charges edits edits of doc, and refuses them when they cost more than is left
func (b *budget) spend(doc *toml.Document, edits int) error {
	if *b -= budget(edits) * budget(len(doc.Bytes())); *b < 0 {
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

// Upgrade brings doc, a document of this Config's file, up to date: a key no
// registration takes goes, a value its type or a validator refuses goes so the
// default stands, and a key the template sets that doc lacks comes in, each
// with its comments. It returns the text and what it did, in that order and by
// path. A doc that does not parse, or refused with no key of its own named, fails.
func (c *Config) Upgrade(doc []byte) (out []byte, changes []Change, err error) {
	c.mutex.RLock()
	base := c.state
	c.mutex.RUnlock()
	return c.upgrade(base, doc)
}

func (c *Config) upgrade(base state, data []byte) ([]byte, []Change, error) {
	doc, err := parseDocument(data)
	if err != nil {
		return nil, nil, err
	}
	left := budget(editBudget)
	read := base.fileKeys(doc.Tree())
	var (
		dropped, reset, added []Change
		gone, back            []toml.Key // the keys to delete next, and every key reset
	)
	seen := make(map[string]bool)
	for i, name := range read.unknown {
		dropped = append(dropped, Change{Kind: ChangeDropped, Path: name})
		if key := read.strays[i]; !seen[key.String()] {
			seen[key.String()], gone = true, append(gone, key)
		}
	}
	// A reset is per registered path: its key goes whole, so the default stands
	resetPath := func(path string, reason error) {
		key := toml.Key(strings.Split(path, "."))
		reset, gone, back = append(reset, Change{Kind: ChangeReset, Path: path, Err: reason}), append(gone, key), append(back, key)
		delete(read.values, path)
	}
	for _, path := range read.scalars {
		resetPath(path, errTable)
	}
	read.unknown, read.strays, read.scalars = nil, nil, nil
	// Each round resets what a type, then the validators, refuse of what the document still holds; one that resets nothing ends it
	for {
		if err := remove(doc, gone, &left); err != nil {
			return nil, nil, err
		}
		gone = nil
		refusal := c.judge(base, read, doc.Bytes(), nil)
		if refusal == nil {
			break
		}
		held := slices.Sorted(maps.Keys(read.values))
		for _, named := range keyErrors(refusal, nil) {
			for _, path := range held {
				if _, still := read.values[path]; still && related(path, named.Path) {
					resetPath(path, named.Err)
				}
			}
		}
		if len(gone) == 0 {
			return nil, nil, refusal
		}
	}
	if len(base.template) > 0 {
		src, err := base.fillSource(read, &left)
		if err == nil {
			err = left.spend(doc, 1)
		}
		var keys []toml.Key
		if err == nil {
			if keys, err = doc.Fill(src); err != nil {
				err = wrapError(ErrFileFormat, err)
			}
		}
		if err != nil {
			return nil, nil, err
		}
		for _, key := range keys {
			if !slices.ContainsFunc(back, func(r toml.Key) bool { return len(key) >= len(r) && slices.Equal(key[:len(r)], r) }) {
				added = append(added, Change{Kind: ChangeAdded, Path: key.String()})
			}
		}
	}
	// What the edits left must be what they were for: no key to drop, and values that were judged
	final := base.fileKeys(doc.Tree())
	switch {
	case len(final.unknown) > 0:
		err = wrapError(ErrFileFormat, fmt.Errorf("the key %s could not be removed", final.unknown[0]))
	case len(final.scalars) > 0:
		err = wrapError(ErrFileFormat, fmt.Errorf("the key %s could not be removed", final.scalars[0]))
	case !reflect.DeepEqual(final.values, read.values):
		err = c.judge(base, final, doc.Bytes(), nil)
	}
	if err != nil {
		return nil, nil, err
	}
	byPath := func(a, b Change) int { return strings.Compare(a.Path, b.Path) }
	slices.SortFunc(reset, byPath)
	slices.SortFunc(added, byPath)
	return slices.Clone(doc.Bytes()), slices.Concat(dropped, reset, added), nil
}

// remove deletes keys from doc, each with the comments that are its own
func remove(doc *toml.Document, keys []toml.Key, left *budget) error {
	err := left.spend(doc, len(keys))
	for _, key := range keys {
		if err == nil {
			if _, err = doc.Delete(key); err != nil {
				err = wrapError(ErrFileFormat, err)
			}
		}
	}
	return err
}

// fillSource is the template as Upgrade fills a document from it: less each key
// the registration no longer takes, and less each table the document holds a
// table for at a registered path, whose value is the document's whole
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
		_, table := shipped.values[path].(map[string]any)
		_, both := held.values[path].(map[string]any)
		if _, err := admitValue(path, s.items[path], SourceFile, shipped.values[path]); err != nil || table && both {
			cut = append(cut, strings.Split(path, "."))
		}
	}
	return src, remove(src, cut, left)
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
	if err := usable(s); err != nil {
		return nil, err
	}
	data, err := s.Load()
	if err != nil {
		return nil, storeError(s, err)
	}
	sum := sha256.Sum256(data)
	out, changes, err := c.Upgrade(data)
	var root map[string]any
	if err == nil {
		root, err = parse(out)
	}
	if err = documentError(s, err); err == nil {
		err = c.publish(func(next *candidate) error { return next.applyFile(root, out, sum, s) })
	}
	if err != nil {
		c.refuse(sum)
		return nil, err
	}
	return changes, nil
}

// WriteUpgrade stores s's document as Upgrade leaves it, by Update, and returns
// what Upgrade did. With nothing to do, and in a store that holds nothing,
// nothing is stored. No source changes: LoadUpgraded loads.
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
		if value, held := base.items[path].values[SourceRuntime]; held {
			owed[path] = value
		}
	}
	c.mutex.RUnlock()
	if len(owed) == 0 {
		return nil
	}
	values := make(map[string]any, len(owed))
	for _, path := range slices.Sorted(maps.Keys(owed)) {
		value, err := fileForm(path, base.items[path], owed[path])
		if err != nil {
			return err
		}
		values[path] = value
	}
	// The document must load as a Config of the defaults alone takes it, or it is not stored
	err := amend(s, func(old []byte) ([]byte, error) {
		data, err := base.edited(old, base.template, values)
		if err != nil || old != nil && bytes.Equal(old, data) {
			return data, documentError(s, err)
		}
		root, err := parse(data)
		if err != nil {
			return nil, documentError(s, err)
		}
		return data, c.judge(base, base.fileKeys(root), data, s)
	})
	if err != nil {
		return err
	}
	c.mutex.Lock()
	defer c.mutex.Unlock()
	// A value set again meanwhile is still owed; one taken away is not
	for path := range c.pending {
		now, held := c.items[path].values[SourceRuntime]
		if value, written := owed[path]; !held || written && reflect.DeepEqual(now, value) {
			delete(c.pending, path)
		}
	}
	return nil
}

// edited is the text Persist, Save and SaveSource store: old, what the store
// holds, else start, else nothing, with each of values, by path, set where the
// text reads otherwise. No key goes, and a nil value, one with no TOML form,
// leaves its key as it is.
func (s *state) edited(old, start []byte, values map[string]any) ([]byte, error) {
	text := old
	if old == nil {
		text = slices.Clone(start) // a store is never handed the Config's own bytes
	}
	if len(text) == 0 {
		data, err := marshalSaved(values)
		if err != nil {
			return nil, wrapError(ErrFileFormat, err)
		}
		return data, nil
	}
	doc, err := parseDocument(text)
	if err != nil {
		return nil, err
	}
	var differ []string
	for _, path := range slices.Sorted(maps.Keys(values)) {
		if have, held := heldAt(doc.Tree(), path); values[path] != nil && !(held && reads(s.items[path], have, values[path])) {
			differ = append(differ, path)
		}
	}
	left := budget(editBudget)
	if err := left.spend(doc, len(differ)); err != nil {
		return nil, err
	}
	for _, path := range differ {
		have, _ := heldAt(doc.Tree(), path)
		value := keeping(values[path], have, reflect.TypeOf(s.items[path].defaultValue), 0)
		if err := doc.Set(strings.Split(path, "."), value); err != nil {
			return nil, wrapError(ErrFileFormat, err)
		}
	}
	return doc.Bytes(), nil
}

// keeping is want, the value to write where a document holds have, with the
// keys of have that t does not take, as untaken finds them, so that writing it
// removes none. A list's tables keep theirs by place while its length stays.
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
		if !ok || !from.IsValid() || from.Kind() != reflect.Slice || from.Len() != len(to) {
			return want
		}
		out := slices.Clone(to)
		for i := range out {
			out[i] = keeping(to[i], from.Index(i).Interface(), t.Elem(), depth+1)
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
func reads(item configItem, have, want any) bool {
	a, err := typedValue(item, have)
	if err != nil {
		return false
	}
	b, err := typedValue(item, want)
	return err == nil && reflect.DeepEqual(a, b)
}

// Save sets each registered path's effective value, in its default's type, in
// the TOML file at path. It edits the text the file holds now: comments, layout,
// keys no path takes and values that read the same stay as written. A file not
// there starts as the template, else holds the values alone. A file that does
// not parse, or that its own load would refuse, is never written.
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
		return err
	}
	start := base.template
	if source != "" {
		start = nil
	}
	return amend(file, func(old []byte) ([]byte, error) {
		data, err := base.edited(old, start, saved)
		if err == nil {
			// Format refuses a comment holding a rune that can hide text
			if _, err = toml.Format(data); err != nil {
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
		value, err := fileForm(path, s.items[path], value)
		if err != nil {
			return nil, err
		}
		saved[path] = value
	}
	return saved, nil
}

// fileForm is value as a file holds it, in item's type, so the text "9090"
// saves as 9090; nil for one with no TOML form. A value no file can hold is a
// KeyError at path.
func fileForm(path string, item configItem, value any) (any, error) {
	if value == nil {
		return nil, nil
	}
	value, err := typedValue(item, value)
	if err == nil {
		value, err = fileValue(reflect.ValueOf(value), 0)
	}
	if err != nil {
		return nil, wrapError(ErrFileFormat, &KeyError{Path: path, Err: err})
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
	case ipType:
		ip := v.Interface().(net.IP)
		if len(ip) == 0 {
			return nil, nil
		}
		return ip.String(), nil
	case ipNetType:
		network := v.Interface().(net.IPNet)
		if len(network.IP) == 0 {
			return nil, nil // String's "<nil>" is no CIDR a load takes
		}
		return network.String(), nil
	case urlType:
		u := v.Interface().(url.URL)
		return u.String(), nil
	}
	switch v.Kind() {
	case reflect.Struct:
		out := make(map[string]any)
		for i := 0; i < v.NumField(); i++ {
			f := v.Type().Field(i)
			if !f.IsExported() || fieldKey(f) == "-" {
				continue
			}
			value, err := fileValue(v.Field(i), depth+1)
			if err != nil {
				return nil, err
			}
			key := fieldKey(f)
			if _, exists := out[key]; exists {
				return nil, fmt.Errorf("duplicate TOML field %q", key)
			}
			out[key] = value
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
				return nil, err
			}
			out[it.Key().String()] = value
		}
		return out, nil
	case reflect.Array, reflect.Slice:
		out := make([]any, v.Len())
		for i := range out {
			value, err := fileValue(v.Index(i), depth+1)
			if err != nil {
				return nil, err
			}
			out[i] = value
		}
		return out, nil
	default:
		return v.Interface(), nil
	}
}
