// Package config provides thread-safe configuration management for Go applications
// with support for multiple sources: TOML files, environment variables, command-line
// arguments, and default values with configurable precedence.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
)

type configItem struct {
	path         string // as registered: what a load keys its value by
	defaultValue any
	values       *[len(slots)]any // what each of slots holds, nil for none; never written once made
	currentValue any              // the first value in precedence order
}

// mark is what few paths have, so no item holds it
type mark struct {
	required bool   // a source must set the path
	single   bool   // one value is the list of that one, where the path's type takes a list
	overlay  bool   // each source's table lies over the default's, key by key
	env      string // the variable LoadEnv reads, in place of the transform's name
}

// single and overlaid report path's marks of that name; most Configs have none
func single(marks map[string]mark, path string) bool   { return len(marks) > 0 && marks[path].single }
func overlaid(marks map[string]mark, path string) bool { return len(marks) > 0 && marks[path].overlay }

// slots are the sources that hold values of their own, by their place in an item
var slots = [...]Source{SourceFile, SourceEnv, SourceCLI, SourceRuntime}

// held is the value source holds for the item, and whether it holds one
func (item configItem) held(source Source) (any, bool) {
	if item.values == nil {
		return nil, false
	}
	if i := slices.Index(slots[:], source); i >= 0 && item.values[i] != nil {
		return item.values[i], true
	}
	return nil, false
}

// structCache holds AsStruct's last decode while version matches the Config's
type structCache struct {
	targetType reflect.Type
	snapshot   any // never handed out: AsStruct returns copies
	prefix     string
	version    int64
	populated  bool
	mu         sync.RWMutex
}

// SecurityOptions are the checks a FileStore applies to the file it reads and
// writes; none is on unless set
type SecurityOptions struct {
	PreventPathTraversal bool        // refuse a relative path climbing above the working directory
	EnforceFileOwnership bool        // Unix only: refuse a file of another user but root, or one writable by its group or all
	RefusePerm           fs.FileMode // Unix only: refuse a file holding any of these permission bits, as 0o077 for its owner's alone
	MaxFileSize          int64       // bytes; zero for DefaultMaxFileSize
}

// state is what a publication replaces whole. Once published, its maps and each
// item's values are never written again: a candidate clones what it changes.
type state struct {
	items    map[string]configItem
	options  LoadOptions
	store    Store               // where the file source loads from; a watcher follows a FileStore
	document []byte              // the file source's text as applied, nil while it holds none
	template []byte              // the document the defaults came from, which Upgrade fills from and a new file starts as
	fills    string              // the keys template sets, as keyPaths lists them: what an Upgrade's fill could add
	upgrades *upgrading          // what an Upgrade keeps and renames, nil for neither (SetUpgradeOptions)
	open     map[string]keyNames // the open tables by path, judged and filled key by key (WithOpenTable)
	tables   map[string]bool     // every table a path lies in; never written once published
	marks    map[string]mark     // by path, what few paths have; never written once published
	sum      digest              // of what the store held when the file source was last applied
	unknown  map[Source][]string // by source, what its last load held that no path takes
	args     []string            // the command line's words that are no flag
	envVar   string              // discovery's variable, which no environment load lists as unknown
	built    bool                // Build ran: every publication checks the required paths
	singles  bool                // a path is, or was, marked single: only then does Get ask how a value was written
	held     uint8               // a bit per slot: clear, no item holds a value of that source, so no pass looks for one

	// A candidate's own, here for the room, and clear in the state it starts from
	ownTables bool  // tables is a map of its own
	ownMarks  bool  // and so is marks
	fileMoved bool  // the file source was replaced: a staged reload is stale
	structs   uint8 // the structs still to fill of it: the typed validators', Build's target
}

// Config manages application configuration, read as a dynamic key-value store,
// Get() and GetTyped[T](), or as typed structs, Scan() and AsStruct(). Every
// change is one publication: readers see it whole, once its types and the
// validators accepted the state it makes, or not at all.
type Config struct {
	state
	pub            sync.Mutex   // one publication at a time; taken before mutex, never under it
	mutex          sync.RWMutex // write-locked for a swap, never across a validator or I/O
	securityOpts   *SecurityOptions
	fileGeneration uint64          // invalidates staged watcher reloads
	refused        digest          // of the document a load last refused, which a watcher reports no second time
	pending        map[string]bool // the paths given a runtime value no Persist has stored; one may hold none by now
	writing        sync.Mutex      // one Persist or Save at a time, from the values it takes to its store
	version        atomic.Int64
	structCache    *structCache
	watcher        *watcher
	validators     []ValidatorFunc // Build installs both, and nothing writes them after
	typed          []reflect.Value
}

func New() *Config {
	return &Config{state: state{items: make(map[string]configItem), options: DefaultLoadOptions()}}
}

// NewWithOptions is New under opts, completed as SetLoadOptions completes them;
// it panics on a source that is none, having no error to return
func NewWithOptions(opts LoadOptions) *Config {
	opts, err := ownOptions(opts)
	if err != nil {
		panic("config: " + err.Error())
	}
	c := New()
	c.options = opts
	return c
}

// candidate is the state one publication would make
type candidate struct {
	state
	before map[string]configItem // the published items it started from
	owed   []string              // the paths given a runtime value, which a Persist owes its store
	guard  func() error          // run under mutex before the swap; an error ends the publication
	// withLines gives the validators' refusal the lines of the document a load applied, which sets it
	withLines func(*candidate, error) error
	target    *structCache   // the type and prefix of the structs to fill of it, nil for none
	judged    *reflect.Value // a struct of that type a load's admission converts into, made at the first value (place)
}

// start readies n, a candidate of a state of c's: its own flags cleared, which
// that state may carry, and where typed validators judge, the file's admission
// converting for their struct
func (n *candidate) start(c *Config) *candidate {
	n.ownTables, n.ownMarks, n.fileMoved, n.structs = false, false, false, 0
	if len(c.typed) > 0 {
		n.target, n.structs = c.structCache, 1
	}
	return n
}

// errDropped ends a publication that has nothing to publish; it is no failure
var errDropped = errors.New("config: publication dropped")

// publish is the one path a change takes: edit assembles a candidate, check
// judges it whole, and it replaces the published state. An error leaves the
// Config as it was. Only pub is held while edit and the validators run, so they
// may read the Config and must not change it.
func (c *Config) publish(edit func(next *candidate) error) error {
	c.pub.Lock()
	defer c.pub.Unlock()
	c.mutex.RLock()
	next := (&candidate{state: c.state, before: c.items}).start(c)
	c.mutex.RUnlock()
	next.items = maps.Clone(next.items)
	if err := edit(next); err != nil {
		return err
	}
	if err := c.check(next); err != nil {
		if next.withLines != nil {
			err = next.withLines(next, err)
		}
		return err
	}
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if next.guard != nil {
		if err := next.guard(); err != nil {
			return err
		}
	}
	if next.fileMoved {
		c.fileGeneration++
		c.refused = digest{}
		// A load of the watched file by the same path keeps the watcher and its subscriptions
		if file, ok := fileOf(next.store); c.watcher != nil && (!ok || file.Path != c.watcher.path) {
			c.watcher.stop()
			c.watcher = nil
		}
	}
	if len(next.owed) > 0 && c.pending == nil {
		c.pending = make(map[string]bool)
	}
	for _, path := range next.owed {
		c.pending[path] = true
	}
	c.state = next.state
	c.version.Add(1)
	return nil
}

// check is what every publication passes, in order: the required paths once
// Build has run, the typed validators on a struct decoded for them, each
// validator on a Config of the candidate alone. A validator's refusal reads as
// the validator worded it.
func (c *Config) check(next *candidate) error {
	if next.built && len(next.marks) > 0 {
		if err := next.missing(); err != nil {
			return err
		}
	}
	if len(c.typed) > 0 {
		// Not AsStruct's snapshot: a validator may write through the pointer
		target := reflect.New(c.structCache.targetType)
		held := next.asTables()
		if err := held.decodeAt(c.structCache.prefix, target.Interface()); err != nil {
			return err
		}
		for _, validator := range c.typed {
			if err, _ := validator.Call([]reflect.Value{target})[0].Interface().(error); err != nil {
				return wrapError(ErrValidation, err)
			}
		}
	}
	judged := next.state
	judged.store = nil // a watcher started on a validator's Config would outlive the call
	for _, validator := range c.validators {
		if err := validator(c.detached(judged)); err != nil {
			return wrapError(ErrValidation, err)
		}
	}
	return nil
}

// detached is a Config of s with its own locks and cache, no watcher and no
// validators: what a validator is given, and where Clone starts
func (c *Config) detached(s state) *Config {
	d := &Config{state: s}
	if c.structCache != nil {
		d.structCache = &structCache{targetType: c.structCache.targetType, prefix: c.structCache.prefix}
	}
	return d
}

// put gives path's item value in source, nil taking it away, and the effective
// value that leaves it: every writer of an item sets that, so no pass does
func (n *candidate) put(path string, source Source, value any) {
	item, slot := n.items[path], slices.Index(slots[:], source)
	values := new([len(slots)]any)
	if item.values != nil {
		*values = *item.values
	}
	values[slot] = value
	item.values = values
	item.currentValue = n.effective(item)
	if n.items[path] = item; value != nil {
		n.held |= 1 << slot
	}
}

// rank gives every item its effective value again, once the precedence moved
func (n *candidate) rank() {
	order, ranked := n.ranked()
	for path, item := range n.items {
		if item.currentValue = item.first(order[:ranked]); len(n.marks) > 0 {
			item.currentValue = n.underMarks(item, order[:ranked], true)
		}
		n.items[path] = item
	}
}

// changed lists, in path order, the paths whose effective value the candidate moved
func (n *candidate) changed() []string { return n.changedUnder(n.options.Sources) }

// changedUnder is changed for a candidate that started under the precedence
// was. A path marked single is told by its value as written, which the items
// do not hold.
func (n *candidate) changedUnder(was []Source) []string {
	before := n.state
	before.items, before.options.Sources = n.before, was
	var paths []string
	for path, item := range n.items {
		old, now := n.before[path].currentValue, item.currentValue
		if n.singles {
			old, now = before.written(n.before[path]), n.written(item)
		}
		if !reflect.DeepEqual(old, now) {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	return paths
}

// SetLoadOptions replaces every load option, the environment prefix included,
// and recomputes every effective value. Its precedence is the default one when it
// names none, and is completed as SetPrecedence completes one.
func (c *Config) SetLoadOptions(opts LoadOptions) error {
	opts, err := ownOptions(opts)
	if err != nil {
		return err
	}
	return c.publish(func(next *candidate) error {
		if opts.StrictKeys && next.upgrades != nil && next.upgrades.kept != nil {
			return errKeptStrict()
		}
		next.options = opts
		next.rank()
		return nil
	})
}

// SetPrecedence orders the sources, first wins: SourceRuntime goes first and
// SourceDefault last when the list lacks them, and a source listed after the
// default never applies. Each path whose effective value changes is notified.
func (c *Config) SetPrecedence(sources ...Source) error {
	sources, err := sourceOrder(sources)
	if err != nil {
		return err
	}
	var done *candidate
	var was []Source
	err = c.publish(func(next *candidate) error {
		if slices.Equal(next.options.Sources, sources) {
			return errDropped
		}
		done, was = next, next.options.Sources
		next.options.Sources = sources
		next.rank()
		return nil
	})
	if err != nil {
		if err == errDropped {
			return nil
		}
		return err
	}
	c.mutex.RLock()
	w := c.watcher
	c.mutex.RUnlock()
	if w != nil {
		for _, path := range done.changedUnder(was) {
			w.notifyWatchers(EventPrecedenceChanged + ":" + path)
		}
	}
	return nil
}

func (c *Config) GetPrecedence() []Source {
	c.mutex.RLock()
	defer c.mutex.RUnlock()

	result := make([]Source, len(c.options.Sources))
	copy(result, c.options.Sources)
	return result
}

// SetSecurityOptions sets the checks LoadFile and Save give their file from now
// on; the file already loaded, and its watcher, keep those of its load
func (c *Config) SetSecurityOptions(opts SecurityOptions) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.securityOpts = &opts
}

// generation is the file source's, which each load that replaces it moves on
func (c *Config) generation() uint64 {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	return c.fileGeneration
}

// refuse notes the digest of a document a load refused, unless a load since
// generation replaced the file source
func (c *Config) refuse(sum digest, generation uint64) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if c.fileGeneration == generation {
		c.refused = sum
	}
}

// Document is the text of the file source as it was applied, nil until a load
// applied one and once the file source is reset
func (c *Config) Document() []byte {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	return slices.Clone(c.document)
}

// Get returns a copy of path's effective value and whether path is registered
func (c *Config) Get(path string) (any, bool) {
	c.mutex.RLock()
	item, registered := c.items[path]
	value, singles := item.currentValue, c.singles
	c.mutex.RUnlock()
	if !registered {
		return nil, false
	}
	if value == nil || scalarKind(reflect.TypeOf(value).Kind()) {
		return value, true // as written too: a list made of one value is no scalar
	}
	if singles {
		return c.getWritten(path)
	}
	return cloneHeld(value), true
}

// getWritten is Get in a Config with a path marked single: the value as its
// sources wrote it, worked out under no lock, where a table laid over asks its
// key function, from a state read anew
func (c *Config) getWritten(path string) (any, bool) {
	c.mutex.RLock()
	held := c.state
	c.mutex.RUnlock()
	item, registered := held.items[path]
	if !registered {
		return nil, false
	}
	return cloneOwned(held.written(item)), true
}

// GetSource returns a copy of path's value from source; SourceDefault gives the
// registered default
func (c *Config) GetSource(path string, source Source) (any, bool) {
	c.mutex.RLock()
	defer c.mutex.RUnlock()

	item, registered := c.items[path]
	if !registered {
		return nil, false
	}

	val, exists := item.held(source)
	if source == SourceDefault {
		return cloneOwned(item.defaultValue), true
	}
	return cloneOwned(val), exists
}

// Set gives path a runtime value, which outranks every load by default and which
// no load replaces; nil takes it away. A string is one value, never split.
func (c *Config) Set(path string, value any) error {
	return c.publish(func(next *candidate) error { return next.set(SourceRuntime, path, value) })
}

// SetSource gives path a value in source, nil taking it away. A text source's
// string for a list path splits at commas, as its load's would.
func (c *Config) SetSource(source Source, path string, value any) error {
	if !validSource(source) {
		return wrapError(ErrTypeMismatch, fmt.Errorf("invalid source %q", source))
	}
	return c.publish(func(next *candidate) error { return next.set(source, path, value) })
}

// SetAll joins values, by path, to what source holds, in one publication: all
// are admitted or none, so values that pass only together may be set. A nil
// value takes the path's value in source away; a default it makes the type's zero.
func (c *Config) SetAll(source Source, values map[string]any) error {
	if !validSource(source) {
		return wrapError(ErrTypeMismatch, fmt.Errorf("invalid source %q", source))
	}
	return c.publish(func(next *candidate) error {
		// Of several refusals the first in path order stands, the same every run
		var first string
		var refusal error
		for path, value := range values {
			if err := next.set(source, path, value); err != nil && (refusal == nil || path < first) {
				first, refusal = path, err
			}
		}
		return refusal
	})
}

// set is the one place a value joins or leaves a source outside that source's load
func (n *candidate) set(source Source, path string, value any) error {
	item, registered := n.items[path]
	if !registered {
		return wrapError(ErrPathNotRegistered, fmt.Errorf("path %q is not registered", path))
	}
	if value == nil && source != SourceDefault {
		if _, held := item.held(source); held {
			n.put(path, source, nil)
		}
		return nil
	}
	if source != SourceDefault {
		value, err := n.admitValue(path, item, source, value, true)
		if err != nil {
			return err
		}
		if n.put(path, source, value); source == SourceRuntime {
			n.owed = append(n.owed, path)
		}
		return nil
	}
	return n.setDefault(path, item, value, false)
}

// setDefault makes value the default of item's path: judged as a source's value
// is, a strict one as a document's, then kept as the path's type, which a nil
// default leaves open
func (n *candidate) setDefault(path string, item configItem, value any, strict bool) error {
	typed, err := n.typedValue(item, value, strict)
	if err == nil && item.defaultValue == nil {
		typed, err = copyValue(value)
	} else if err == nil {
		_, err = detach(value, 0, false)
	}
	if err != nil {
		return refused(path, err)
	}
	item.defaultValue = typed
	item.currentValue = n.effective(item)
	n.items[path] = item
	return nil
}

// SourceOf is the source that supplies path's effective value, SourceDefault
// when none holds one, and whether path is registered
func (c *Config) SourceOf(path string) (Source, bool) {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	item, registered := c.items[path]
	if !registered {
		return "", false
	}
	source, _ := c.supplier(item)
	return source, true
}

// GetSources returns copies of path's values, by the sources that set one
func (c *Config) GetSources(path string) map[Source]any {
	c.mutex.RLock()
	defer c.mutex.RUnlock()

	item, registered := c.items[path]
	if !registered {
		return nil
	}

	result := make(map[Source]any)
	for _, source := range slots {
		if value, held := item.held(source); held {
			result[source] = cloneOwned(value)
		}
	}
	return result
}

// Reset clears every source, leaving the registered defaults
func (c *Config) Reset() error {
	return c.publish(func(next *candidate) error {
		for path, item := range next.items {
			if item.values != nil {
				item.values, item.currentValue = nil, item.defaultValue
				next.items[path] = item
			}
		}
		next.held, next.unknown, next.args, next.document, next.fileMoved = 0, nil, nil, nil, true
		return nil
	})
}

func (c *Config) ResetSource(source Source) error {
	return c.publish(func(next *candidate) error {
		for path, item := range next.items {
			if _, held := item.held(source); held {
				next.put(path, source, nil)
			}
		}
		if slot := slices.Index(slots[:], source); slot >= 0 {
			next.held &^= 1 << slot
		}
		next.setUnknown(source, nil)
		switch source {
		case SourceFile:
			next.document, next.fileMoved = nil, true
		case SourceCLI:
			next.args = nil
		}
		return nil
	})
}

// AsStruct decodes the effective values into a new copy of the target type
func (c *Config) AsStruct() (any, error) {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	if c.structCache == nil {
		return nil, wrapError(ErrNotConfigured, fmt.Errorf("no target struct configured"))
	}
	cache := c.structCache
	cache.mu.Lock()
	defer cache.mu.Unlock()
	version := c.version.Load()
	if !cache.populated || cache.version != version {
		next := reflect.New(cache.targetType)
		if err := c.decodeAt(cache.prefix, next.Interface()); err != nil {
			return nil, err
		}
		cache.snapshot = next.Interface()
		cache.version, cache.populated = version, true
	}
	out, err := copyValue(cache.snapshot)
	if err != nil {
		return nil, wrapError(ErrTypeMismatch, err)
	}
	return out, nil
}

// UnknownKeys lists what source's last load held that no registered path takes:
// for SourceCLI the --keys, sorted; for SourceFile the document's keys, table by
// table, a list's element by its index as servers[0].prot; for SourceEnv the names,
// as the environment holds them, unescaped, of the variables set under the prefix
// it read by that no path, nor Build's discovery, reads. Another source has none.
func (c *Config) UnknownKeys(source Source) []string {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	return slices.Clone(c.unknown[source])
}

// Args lists the command line's words that are no flag, before and after "--",
// in order; with flags bound in its place, the flag set's own
func (c *Config) Args() []string {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	return slices.Clone(c.args)
}

// setUnknown records what source's load held that no path takes, in a map of
// the candidate's own
func (n *candidate) setUnknown(source Source, keys []string) {
	if len(keys) == 0 && n.unknown[source] == nil {
		return
	}
	n.unknown = maps.Clone(n.unknown)
	if n.unknown == nil {
		n.unknown = make(map[Source][]string)
	}
	if n.unknown[source] = keys; len(keys) == 0 {
		delete(n.unknown, source)
	}
}

// ranked is the slots in precedence order, those after the default left out:
// a source listed there never applies
func (s *state) ranked() (order [len(slots)]int, n int) {
	for _, source := range s.options.Sources {
		if source == SourceDefault {
			break
		}
		if slot := slices.Index(slots[:], source); slot >= 0 && !slices.Contains(order[:n], slot) {
			order[n] = slot
			n++
		}
	}
	return order, n
}

// supplier is the first source in precedence order that holds a value for item,
// SourceDefault and false when none does
func (s *state) supplier(item configItem) (Source, bool) {
	if item.values != nil {
		order, n := s.ranked()
		for _, slot := range order[:n] {
			if item.values[slot] != nil {
				return slots[slot], true
			}
		}
	}
	return SourceDefault, false
}

// effective is item's value as a typed read takes it: from the source that
// supplies it, else its default, read by its path's marks
func (s *state) effective(item configItem) any {
	order, n := s.ranked()
	if len(s.marks) == 0 {
		return item.first(order[:n])
	}
	return s.underMarks(item, order[:n], true)
}

// underMarks is item's value under order, the slots that rank, by its path's
// marks, which every writer of an effective value asks where there are any: a
// table marked overlay is its sources' laid over its default; at a path marked
// single one value is the list of that one when listed, else as written
func (s *state) underMarks(item configItem, order []int, listed bool) any {
	m := s.marks[item.path]
	var value any
	if m.overlay {
		value = item.laid(order, s.open[item.path])
	} else {
		value = item.first(order)
	}
	if m.single && listed {
		value = oneList(item.defaultValue, value)
	}
	return value
}

// written is item's effective value as its sources wrote it, which Get gives:
// the item holds, at a path marked single, the list a typed read takes
func (s *state) written(item configItem) any {
	if !single(s.marks, item.path) {
		return item.currentValue
	}
	order, n := s.ranked()
	return s.underMarks(item, order[:n], false)
}

// first is item's value in the first of order's slots that holds one, else its default
func (item configItem) first(order []int) any {
	if item.values != nil {
		for _, slot := range order {
			if value := item.values[slot]; value != nil {
				return value
			}
		}
	}
	return item.defaultValue
}

// laid is the effective value of a table marked overlay: the default's keys with
// those of each source that holds a table over them, the last of order first, a
// key's value whole and as its source holds it; the default where none holds
// one. Under keyOf, an open table's, a key lies over the one of its name.
func (item configItem) laid(order []int, keyOf keyNames) any {
	if item.values == nil {
		return item.defaultValue
	}
	var out map[string]any
	var named map[string]string
	for i := len(order) - 1; i >= 0; i-- {
		if value := item.values[order[i]]; value != nil {
			if out == nil {
				if out = make(map[string]any); keyOf != nil {
					named = make(map[string]string)
				}
				layNamed(out, item.defaultValue, keyOf, named)
			}
			layNamed(out, value, keyOf, named)
		}
	}
	if out == nil {
		return item.defaultValue
	}
	return out
}

// layNamed is lay where keyOf, unless nil, names the keys: a key takes the place
// of the one out holds for its name, which named tells by name, so the highest
// source's spelling stands, and of one table's the last in key order. A key
// keyOf refuses is laid as it is spelled.
func layNamed(out map[string]any, table any, keyOf keyNames, named map[string]string) {
	if keyOf == nil {
		lay(out, table)
		return
	}
	held := make(map[string]any)
	lay(held, table)
	for _, key := range slices.Sorted(maps.Keys(held)) {
		if name, takes := keyOf(key); takes {
			if was, laid := named[name]; laid && was != key {
				delete(out, was)
			}
			named[name] = key
		}
		out[key] = held[key]
	}
}

// lay sets each key of table, a map with string keys, in out
func lay(out map[string]any, table any) {
	v, _, _ := reach(reflect.ValueOf(table), 0)
	if !v.IsValid() || !tableType(v.Type()) {
		return
	}
	for key, value := range entries(v) {
		if out[key] = nil; value.IsValid() {
			out[key] = value.Interface()
		}
	}
}
