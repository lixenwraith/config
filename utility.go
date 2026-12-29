package config

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
)

// Quick builds a Config of structDefaults from configFile, the environment under
// envPrefix and os.Args, in the default precedence
func Quick(structDefaults any, envPrefix, configFile string) (*Config, error) {
	return NewBuilder().WithDefaults(structDefaults).WithEnvPrefix(envPrefix).WithFile(configFile).Build()
}

// QuickCustom is Quick with opts in place of the default precedence and prefix
func QuickCustom(structDefaults any, opts LoadOptions, configFile string) (*Config, error) {
	b := NewBuilder().WithDefaults(structDefaults).WithFile(configFile)
	b.opts = opts
	return b.Build()
}

// MustQuick is Quick, panicking on any error but a missing file
func MustQuick(structDefaults any, envPrefix, configFile string) *Config {
	return NewBuilder().WithDefaults(structDefaults).WithEnvPrefix(envPrefix).WithFile(configFile).MustBuild()
}

// Flags is a parsed flag set as config reads one; config/flags gives the
// standard library's
type Flags interface {
	Defined(name string) bool          // the set defines the flag
	Each(set func(name, value string)) // each flag the command line set, its value as text
	Args() []string                    // the words the flags left
}

// BindFlags replaces the command-line source with the flags fs parsed, each by
// its text, a list's elements joined with commas. A flag sets the path names
// maps its name to, else the path of its own name; one that names no path is the
// program's own and is left alone. Its errors match ErrCLIParse.
func (c *Config) BindFlags(fs Flags, names map[string]string) error {
	if fs == nil {
		return errNoFlags
	}
	flags := readFlags(fs, names)
	return sourced(ErrCLIParse, flags.name, c.publish(func(next *candidate) error { return next.bindFlags(&flags, names) }))
}

var errNoFlags = &failure{kind: ErrNotConfigured, origin: ErrCLIParse, err: errors.New("nil flag set")}

// flagsRead is what a flag set parsed: each flag given with its text, which of
// the names mapped it defines and the words it left
type flagsRead struct {
	given   map[string]string
	defined map[string]bool
	words   []string
	by      map[string]string // by path, the flag that set it, once bound
}

func (f flagsRead) name(path string) string { return "flag -" + nameText(f.by[path]) }

// take removes the flag name from those given and returns its text
func (f *flagsRead) take(name string) (text string, given bool) {
	text, given = f.given[name]
	delete(f.given, name)
	return text, given
}

// readFlags reads fs before any publication starts: a set's methods are the
// program's code
func readFlags(fs Flags, names map[string]string) flagsRead {
	flags := flagsRead{given: make(map[string]string), defined: make(map[string]bool, len(names)), words: slices.Clone(fs.Args()), by: make(map[string]string)}
	fs.Each(func(name, value string) { flags.given[name] = value })
	for name := range names {
		flags.defined[name] = fs.Defined(name)
	}
	return flags
}

// bindFlags makes the flags given the command-line source. A name names maps
// must be a flag of the set and its path registered, given or not, so a typo
// fails at once; two flags given that set one path must agree.
func (n *candidate) bindFlags(flags *flagsRead, names map[string]string) error {
	if len(names) > 0 {
		for _, name := range slices.Sorted(maps.Keys(names)) {
			if !flags.defined[name] {
				return wrapError(ErrNotConfigured, fmt.Errorf("flag -%s: no such flag", nameText(name)))
			}
			if _, registered := n.items[names[name]]; !registered {
				return wrapError(ErrPathNotRegistered, fmt.Errorf("flag -%s: path %q is not registered", nameText(name), names[name]))
			}
		}
	}
	var values map[string]any
	for _, name := range slices.Sorted(maps.Keys(flags.given)) {
		text := flags.given[name]
		path, mapped := names[name]
		if !mapped {
			path = name
		}
		if _, registered := n.items[path]; !registered {
			continue // the program's own flag
		}
		if other, bound := flags.by[path]; !bound {
			if values == nil {
				values = make(map[string]any)
			}
			flags.by[path], values[path] = name, text
		} else if values[path] != text {
			return wrapError(ErrTypeMismatch, fmt.Errorf("flag -%s: flag -%s gives %s another value", nameText(name), nameText(other), path))
		}
	}
	return n.commandLine(values, nil, flags.words)
}

// Validate requires each named path, else each required one, to be set by a
// source that outranks the defaults, even to the default's value
func (c *Config) Validate(required ...string) error {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	return c.missing(required...)
}

// missing is Validate on a state: the paths, in order, no source sets
func (s *state) missing(required ...string) error {
	var missing []string
	if len(required) == 0 {
		for path, m := range s.marks {
			if !m.required {
				continue
			}
			if _, set := s.supplier(s.items[path]); !set {
				missing = append(missing, path)
			}
		}
		slices.Sort(missing)
	}
	for _, path := range required {
		item, exists := s.items[path]
		if !exists {
			missing = append(missing, path+" (not registered)")
			continue
		}

		if _, set := s.supplier(item); !set {
			missing = append(missing, path)
		}
	}

	if len(missing) > 0 {
		return wrapError(ErrValidation, fmt.Errorf("missing required configuration: %s", strings.Join(missing, ", ")))
	}

	return nil
}

// Debug lists every path's effective, default and source values in path order,
// unredacted, their control and hiding runes escaped
func (c *Config) Debug() string {
	c.mutex.RLock()
	held := c.state // read under no lock: a value as written may ask a table's key function
	c.mutex.RUnlock()

	var b strings.Builder
	b.WriteString("Configuration Debug Info:\n")
	fmt.Fprintf(&b, "Precedence: %v\n", held.options.Sources)
	b.WriteString("Current values:\n")
	for _, path := range slices.Sorted(maps.Keys(held.items)) {
		item := held.items[path]
		fmt.Fprintf(&b, "  %s:\n    Current: %s\n    Default: %s\n", path, debugText(held.written(item)), debugText(item.defaultValue))
		for _, source := range []Source{SourceCLI, SourceEnv, SourceFile, SourceRuntime} {
			if value, held := item.held(source); held {
				fmt.Fprintf(&b, "    %s: %s\n", source, debugText(value))
			}
		}
	}
	return b.String()
}

// debugText is v as %v prints it, escaped where strconv.Quote escapes
func debugText(v any) string {
	quoted := strconv.Quote(fmt.Sprint(v))
	return quoted[1 : len(quoted)-1]
}

// nameText is a name as an error shows it, escaped as a file's name is
func nameText(name string) string { return pathText(debugText(name)) }

// Dump writes the effective values to stdout as TOML
func (c *Config) Dump() error {
	c.mutex.RLock()
	base := c.state
	c.mutex.RUnlock()
	saved, err := base.saved("")
	if err != nil {
		return err
	}
	data, err := marshalSaved(saved)
	if err != nil {
		return wrapError(ErrFileFormat, err)
	}
	_, err = os.Stdout.Write(data)
	return err
}

// Clone is a Config of the same paths, values, options and validators, with no
// watcher or subscription and nothing a Persist owes; a change to either leaves
// the other as it was
func (c *Config) Clone() *Config {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	clone := c.detached(c.state)
	clone.validators, clone.typed = c.validators, c.typed
	if c.securityOpts != nil {
		opts := *c.securityOpts
		clone.securityOpts = &opts
	}
	return clone
}

// QuickTyped builds a Config for target, as NewBuilder().WithTarget does
func QuickTyped[T any](target *T, envPrefix, configFile string) (*Config, error) {
	return NewBuilder().
		WithTarget(target).
		WithEnvPrefix(envPrefix).
		WithFile(configFile).
		Build()
}

// GetTyped converts path's effective value to T, as Scan converts
func GetTyped[T any](c *Config, path string) (T, error) {
	var zero T
	c.mutex.RLock()
	item, exists := c.items[path]
	raw := item.currentValue
	c.mutex.RUnlock()
	if !exists {
		return zero, wrapError(ErrPathNotFound, fmt.Errorf("path %q not found", path))
	}
	// Straight from the held value: a decode shares nothing with what it reads
	var scalar T
	if done, err := decodeScalarConfig(raw, &scalar); done {
		if err != nil {
			return zero, err
		}
		return scalar, nil
	}
	var target T
	if err := decodeConfig(raw, &target); err != nil {
		return zero, err
	}
	return target, nil
}

// GetTypedWithDefault is GetTyped, registering path with defaultValue first when
// no registration has made it. Registering is a change, so not from a validator
// of c: that waits for good.
func GetTypedWithDefault[T any](c *Config, path string, defaultValue T) (T, error) {
	c.mutex.RLock()
	item, exists := c.items[path]
	raw := item.currentValue
	c.mutex.RUnlock()
	if !exists {
		owned, err := admitDefault(path, defaultValue)
		if err == nil {
			raw = owned
			err = c.publish(func(next *candidate) error {
				if item, ok := next.items[path]; ok {
					raw = item.currentValue // registered since the probe
					return errDropped
				}
				return next.register(path, owned, nil)
			})
		}
		if err != nil && err != errDropped {
			return defaultValue, err
		}
	}
	var scalar T
	if done, err := decodeScalarConfig(raw, &scalar); done {
		return scalar, err
	}
	var result T
	err := decodeConfig(raw, &result)
	return result, err
}

// ScanTyped is Scan into a new T
func ScanTyped[T any](c *Config, basePath ...string) (*T, error) {
	var target T
	if err := c.Scan(&target, basePath...); err != nil {
		return nil, err
	}
	return &target, nil
}

// ScanMap decodes configMap into target with Scan's conversions, no Config needed
func ScanMap(configMap map[string]any, target any) error {
	return decodeConfig(configMap, target)
}
