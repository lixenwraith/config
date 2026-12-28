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
	required     bool
	envName      string // the variable LoadEnv reads, in place of the transform's name
	defaultValue any
	values       *[len(slots)]any // what each of slots holds, nil for none; never written once made
	currentValue any              // the first value in precedence order
}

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

// state is what a publication replaces whole. Once published, its items map and
// each item's values map are never written again: a candidate clones what it changes.
type state struct {
	items    map[string]configItem
	options  LoadOptions
	store    Store               // where the file source loads from; a watcher follows a FileStore
	document []byte              // the file source's text as applied, nil while it holds none
	template []byte              // the document the defaults came from, which Upgrade fills from and a new file starts as
	open     map[string]keyNames // the open tables by path, judged and filled key by key (WithOpenTable)
	tables   map[string]bool     // the tables the paths lie in, nil until a registration reads them; never written once published
	sum      digest              // of what the store held when the file source was last applied
	unknown  map[Source][]string // by source, what its last load held that no path takes
	args     []string            // the command line's words that are no flag
	envVar   string              // discovery's variable, which no environment load lists as unknown
	built    bool                // Build ran: every publication checks the required paths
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
	before    map[string]configItem // the published items it started from
	sole      string                // the first path it changed, its effective value due
	owned     map[string]bool       // the paths it changed after that one; none kept once all are due
	all       bool                  // every effective value is due: the precedence moved, or every path is new
	ownTables bool                  // tables is a map of its own
	fileMoved bool                  // the file source was replaced: a staged reload is stale
	owed      []string              // the paths given a runtime value, which a Persist owes its store
	guard     func() error          // run under mutex before the swap; an error ends the publication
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
	next := &candidate{state: c.state, before: c.items}
	c.mutex.RUnlock()
	next.items = maps.Clone(next.items)
	if err := edit(next); err != nil {
		return err
	}
	if err := c.check(next); err != nil {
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

// check is what every publication passes, in order: the effective values, the
// required paths once Build has run, the typed validators on a struct decoded for
// them, each validator on a Config of the candidate alone. A validator's refusal
// reads as the validator worded it.
func (c *Config) check(next *candidate) error {
	// A required path the candidate left alone was set when its own state passed
	var required []string
	for path, item := range next.due {
		item.currentValue = next.effective(item)
		next.items[path] = item
		if item.required && next.built {
			required = append(required, path)
		}
	}
	if len(required) > 0 {
		slices.Sort(required)
		if err := next.missing(required...); err != nil {
			return err
		}
	}
	if len(c.typed) > 0 {
		// Not AsStruct's snapshot: a validator may write through the pointer
		target := reflect.New(c.structCache.targetType)
		if err := decodeConfig(navigateToPath(next.nested(""), c.structCache.prefix), target.Interface()); err != nil {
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

// due yields the items whose effective value the candidate may have moved
func (n *candidate) due(yield func(string, configItem) bool) {
	if n.all {
		for path, item := range n.items {
			if !yield(path, item) {
				return
			}
		}
		return
	}
	if item, registered := n.items[n.sole]; registered && n.sole != "" && !yield(n.sole, item) {
		return
	}
	for path := range n.owned {
		if item, registered := n.items[path]; registered && !yield(path, item) {
			return
		}
	}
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

// own gives path's item, which the candidate puts back changed, and makes its
// effective value due
func (n *candidate) own(path string) configItem {
	switch {
	case n.all, path == n.sole:
	case n.sole == "":
		n.sole = path // most publications change one path: no set made for it
	default:
		if n.owned == nil {
			n.owned = make(map[string]bool)
		}
		n.owned[path] = true
		// Past a quarter of the paths, a pass over all costs less than their set
		if len(n.owned) > 8 && len(n.owned) > len(n.items)/4 {
			n.all, n.owned = true, nil
		}
	}
	return n.items[path]
}

// put gives path's item value in source, nil taking it away
func (n *candidate) put(path string, source Source, value any) {
	item := n.own(path)
	values := new([len(slots)]any)
	if item.values != nil {
		*values = *item.values
	}
	values[slices.Index(slots[:], source)] = value
	item.values = values
	n.items[path] = item
}

// changed lists, in path order, the paths whose effective value the candidate moved
func (n *candidate) changed() []string {
	var paths []string
	for path, item := range n.due {
		if !reflect.DeepEqual(n.before[path].currentValue, item.currentValue) {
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
		next.options, next.all = opts, true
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
	err = c.publish(func(next *candidate) error {
		if slices.Equal(next.options.Sources, sources) {
			return errDropped
		}
		done = next
		next.options.Sources, next.all = sources, true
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
		for _, path := range done.changed() {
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
	defer c.mutex.RUnlock()

	item, registered := c.items[path]
	if !registered {
		return nil, false
	}

	return cloneOwned(item.currentValue), true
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
		value, err := admitValue(path, item, source, value)
		if err != nil {
			return err
		}
		if n.put(path, source, value); source == SourceRuntime {
			n.owed = append(n.owed, path)
		}
		return nil
	}
	// Judged as a source's value is, then kept as the path's type, which a nil
	// default leaves open
	typed, err := typedValue(item, value, false)
	if err == nil && item.defaultValue == nil {
		typed, err = copyValue(value)
	} else if err == nil {
		_, err = detach(value, 0, false)
	}
	if err != nil {
		return refused(path, err)
	}
	item = n.own(path)
	item.defaultValue = typed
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
				item = next.own(path)
				item.values = nil
				next.items[path] = item
			}
		}
		next.unknown, next.args, next.document, next.fileMoved = nil, nil, nil, true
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
		if err := decodeConfig(navigateToPath(c.nested(""), cache.prefix), next.Interface()); err != nil {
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

// supplier is the first source in precedence order that holds a value for item,
// SourceDefault and false when none does
func (s *state) supplier(item configItem) (Source, bool) {
	if item.values == nil {
		return SourceDefault, false
	}
	for _, source := range s.options.Sources {
		if source == SourceDefault {
			break
		}
		if _, held := item.held(source); held {
			return source, true
		}
	}
	return SourceDefault, false
}

// effective is item's value from the source that supplies it, else its default
func (s *state) effective(item configItem) any {
	if source, held := s.supplier(item); held {
		value, _ := item.held(source)
		return value
	}
	return item.defaultValue
}
