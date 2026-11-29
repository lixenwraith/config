// Package config provides thread-safe configuration management for Go applications
// with support for multiple sources: TOML files, environment variables, command-line
// arguments, and default values with configurable precedence.
package config

import (
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
)

type configItem struct {
	required     bool
	envName      string // the variable LoadEnv reads, in place of the transform's name
	defaultValue any
	values       map[Source]any
	currentValue any // the first value in precedence order
}

// structCache holds AsStruct's last decode while version matches the Config's
type structCache struct {
	target     any // the caller's struct, written once by Build
	targetType reflect.Type
	snapshot   any // never handed out: AsStruct returns copies
	prefix     string
	version    int64
	populated  bool
	mu         sync.RWMutex
}

// SecurityOptions are the checks LoadFile and the watcher apply to the file they
// read; Save keeps to MaxFileSize too
type SecurityOptions struct {
	PreventPathTraversal bool  // refuse a relative path climbing above the working directory
	EnforceFileOwnership bool  // Unix only: refuse another user's file, or one writable by its group or all
	MaxFileSize          int64 // bytes; zero for DefaultMaxFileSize
}

// Config manages application configuration. It can be used in two primary ways:
// 1. As a dynamic key-value store, accessed via Get() and GetTyped[T]()
// 2. As a source for typed structs, populated via Scan() or AsStruct()
type Config struct {
	items          map[string]configItem
	securityOpts   *SecurityOptions
	mutex          sync.RWMutex
	options        LoadOptions
	fileComments   []string
	fileGeneration uint64 // invalidates staged watcher reloads
	version        atomic.Int64
	structCache    *structCache
	unknownCLIKeys []string // the last CLI load's unregistered paths and strays
	watcher        *watcher
	configFilePath string
}

func New() *Config {
	return &Config{
		items:   make(map[string]configItem),
		options: DefaultLoadOptions(),
	}
}

func NewWithOptions(opts LoadOptions) *Config {
	c := New()
	c.options = cloneLoadOptions(opts)
	return c
}

// SetLoadOptions replaces the load options and recomputes every effective value
func (c *Config) SetLoadOptions(opts LoadOptions) {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	c.options = cloneLoadOptions(opts)
	for path, item := range c.items {
		item.currentValue = c.computeValue(item)
		c.items[path] = item
	}
	c.invalidateCache()
}

// SetPrecedence orders the sources, first wins; SourceDefault is appended when
// missing, and each path whose effective value changes is notified
func (c *Config) SetPrecedence(sources ...Source) error {
	sources = slices.Clone(sources)
	required := map[Source]bool{
		SourceDefault: false,
		SourceFile:    false,
		SourceEnv:     false,
		SourceCLI:     false,
	}

	for _, s := range sources {
		if _, valid := required[s]; !valid {
			return wrapError(ErrTypeMismatch, fmt.Errorf("invalid source: %q", s))
		}
		required[s] = true
	}

	if !required[SourceDefault] {
		sources = append(sources, SourceDefault)
	}

	c.mutex.Lock()
	defer c.mutex.Unlock()

	oldPrecedence := c.options.Sources
	if reflect.DeepEqual(oldPrecedence, sources) {
		return nil
	}

	oldValues := make(map[string]any)
	for path, item := range c.items {
		oldValues[path] = item.currentValue
	}

	c.options.Sources = sources

	changedPaths := make([]string, 0)
	for path, item := range c.items {
		item.currentValue = c.computeValue(item)
		if !reflect.DeepEqual(oldValues[path], item.currentValue) {
			changedPaths = append(changedPaths, path)
		}
		c.items[path] = item
	}

	if c.watcher != nil && len(changedPaths) > 0 {
		for _, path := range changedPaths {
			c.watcher.notifyWatchers(fmt.Sprintf("%s:%s", EventPrecedenceChanged, path))
		}
	}

	c.invalidateCache()
	return nil
}

func (c *Config) GetPrecedence() []Source {
	c.mutex.RLock()
	defer c.mutex.RUnlock()

	result := make([]Source, len(c.options.Sources))
	copy(result, c.options.Sources)
	return result
}

// SetSecurityOptions applies to the next load and makes a pending watcher reload stale
func (c *Config) SetSecurityOptions(opts SecurityOptions) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.securityOpts = &opts
	c.fileGeneration++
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

	val, exists := item.values[source]
	if source == SourceDefault {
		return cloneOwned(item.defaultValue), true
	}
	return cloneOwned(val), exists
}

// Set writes value to the first source in precedence, SourceCLI by default;
// the next load of that source replaces it
func (c *Config) Set(path string, value any) error {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	return c.setSourceLocked(c.options.Sources[0], path, value)
}

func (c *Config) SetSource(source Source, path string, value any) error {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	return c.setSourceLocked(source, path, value)
}

func (c *Config) setSourceLocked(source Source, path string, value any) error {
	item, registered := c.items[path]
	if !registered {
		return wrapError(ErrPathNotRegistered, fmt.Errorf("path %q is not registered", path))
	}

	if str, ok := value.(string); ok && len(str) > MaxValueSize {
		return ErrValueSize
	}

	if item.values == nil {
		item.values = make(map[Source]any)
	}

	if !validSource(source) {
		return wrapError(ErrTypeMismatch, fmt.Errorf("invalid source %q", source))
	}
	if source == SourceEnv || source == SourceCLI {
		value = textList(item.defaultValue, value)
	}
	if err := validateValue(item, value); err != nil {
		return err
	}
	owned, err := copyValue(value)
	if err != nil {
		return err
	}
	value = owned
	if source == SourceDefault {
		if item.defaultValue != nil {
			target := reflect.New(reflect.TypeOf(item.defaultValue))
			if err := decodeConfig(value, target.Interface()); err != nil {
				return err
			}
			value = target.Elem().Interface()
		}
		item.defaultValue = value
	} else {
		item.values[source] = value
	}
	item.currentValue = c.computeValue(item)
	c.items[path] = item
	c.invalidateCache()
	return nil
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
	for source, value := range item.values {
		result[source] = cloneOwned(value)
	}
	return result
}

// Reset clears every source, leaving the registered defaults
func (c *Config) Reset() {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	c.unknownCLIKeys = nil
	c.fileGeneration++
	for path, item := range c.items {
		item.values = make(map[Source]any)
		item.currentValue = item.defaultValue
		c.items[path] = item
	}

	c.invalidateCache()
}

func (c *Config) ResetSource(source Source) {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	switch source {
	case SourceFile:
		c.fileGeneration++
	case SourceCLI:
		c.unknownCLIKeys = nil
	}
	for path, item := range c.items {
		delete(item.values, source)
		item.currentValue = c.computeValue(item)
		c.items[path] = item
	}

	c.invalidateCache()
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
		if err := decodeConfig(navigateToPath(c.nestedLocked(""), cache.prefix), next.Interface()); err != nil {
			return nil, err
		}
		cache.snapshot = next.Interface()
		cache.version, cache.populated = version, true
	}
	return copyValue(cache.snapshot)
}

// UnknownCLIKeys returns CLI paths that matched no registered config path
func (c *Config) UnknownCLIKeys() []string {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	return slices.Clone(c.unknownCLIKeys)
}

func (c *Config) computeValue(item configItem) any {
	for _, source := range c.options.Sources {
		if source == SourceDefault {
			return item.defaultValue
		}
		if val, exists := item.values[source]; exists && val != nil {
			return val
		}
	}
	return item.defaultValue
}

// invalidateCache moves the version AsStruct's cache is valid for
func (c *Config) invalidateCache() {
	c.version.Add(1)
}
