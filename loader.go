package config

import (
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"
)

// Source names where a value comes from; the precedence orders them
type Source string

const (
	SourceDefault Source = "default" // the registered default
	SourceFile    Source = "file"
	SourceEnv     Source = "env"
	SourceCLI     Source = "cli"     // the command line, or the flags bound in its place
	SourceRuntime Source = "runtime" // what the running program sets: no load replaces it
)

// EnvTransformFunc names the environment variable a path reads
type EnvTransformFunc func(path string) string

// LoadOptions is how the sources rank and how the text sources are read
type LoadOptions struct {
	// Sources is the precedence, first wins: by default runtime, cli, env, file,
	// default. SourceRuntime goes first and SourceDefault last when it lacks them.
	Sources []Source

	// EnvPrefix starts the variable names EnvName gives: "MYAPP_" reads
	// server.port from MYAPP_SERVER_PORT. Without it and without EnvTransform,
	// only a path with a variable of its own is read.
	EnvPrefix string

	// EnvTransform names each path's variable in place of EnvName and the prefix
	EnvTransform EnvTransformFunc

	// EnvWhitelist limits the environment source to its paths, nil for all; one
	// that is not registered fails the load
	EnvWhitelist map[string]bool

	// StrictKeys fails a load of the file or the command line holding a key no
	// registration takes, with an UnknownKeysError. A variable is never refused
	// so, nor a word.
	StrictKeys bool
}

func DefaultLoadOptions() LoadOptions {
	return LoadOptions{
		Sources: []Source{SourceRuntime, SourceCLI, SourceEnv, SourceFile, SourceDefault},
	}
}

// ownOptions detaches opts from the caller and completes its precedence, the
// default one when it names none
func ownOptions(opts LoadOptions) (LoadOptions, error) {
	if len(opts.Sources) == 0 {
		opts.Sources = DefaultLoadOptions().Sources
	}
	sources, err := sourceOrder(opts.Sources)
	opts.Sources, opts.EnvWhitelist = sources, maps.Clone(opts.EnvWhitelist)
	return opts, err
}

// sourceOrder is a copy of sources as a precedence: each a source, SourceRuntime
// put first and SourceDefault last when the list lacks them
func sourceOrder(sources []Source) ([]Source, error) {
	for _, source := range sources {
		if !validSource(source) {
			return nil, wrapError(ErrTypeMismatch, fmt.Errorf("invalid source %q", source))
		}
	}
	order := make([]Source, 0, len(sources)+2)
	if !slices.Contains(sources, SourceRuntime) {
		order = append(order, SourceRuntime)
	}
	order = append(order, sources...)
	if !slices.Contains(sources, SourceDefault) {
		order = append(order, SourceDefault)
	}
	return order, nil
}

func validSource(source Source) bool {
	return slices.Contains(DefaultLoadOptions().Sources, source)
}

// LoadEnv replaces the environment source with the variables set now and keeps
// prefix as the Config's own; without one, and without a custom transform, only
// the paths with a variable of their own are read. Its errors match ErrEnvParse
// and, but for a required path's or a validator's refusal, name the variable or
// the whitelist's path.
func (c *Config) LoadEnv(prefix string) error {
	opts, items := c.envOptions(prefix)
	opts.EnvPrefix = prefix // none is a prefix too: this load reads by it, and keeps it
	env, err := readEnv(opts, items)
	if err == nil {
		err = c.publish(func(next *candidate) error {
			next.options.EnvPrefix = prefix
			return next.loadEnv(env)
		})
	}
	return sourced(ErrEnvParse, env.name, err)
}

// envOptions gives the options an environment call reads by, under prefix when
// it names one and under the Config's own otherwise, and the published paths
func (c *Config) envOptions(prefix string) (LoadOptions, map[string]configItem) {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	opts := c.options
	if prefix != "" {
		opts.EnvPrefix = prefix
	}
	return opts, c.items
}

// DiscoverEnv maps each path whose variable is set to the variable's name, read
// under prefix, else under the prefix the Config keeps
func (c *Config) DiscoverEnv(prefix string) map[string]string {
	opts, items := c.envOptions(prefix)
	discovered := make(map[string]string)
	for path, name := range envNames(opts, items) {
		if _, set := lookupEnv(name); set {
			discovered[path] = name
		}
	}
	return discovered
}

// ExportEnv gives each effective value that differs from its default as the
// variable LoadEnv reads, under prefix or else the Config's own, and the text it
// reads back; a value without one, as a table, is left out, as is a variable two
// paths share, which LoadEnv refuses
func (c *Config) ExportEnv(prefix string) map[string]string {
	opts, items := c.envOptions(prefix)
	names := envNames(opts, items)
	readers := make(map[string]int, len(names))
	for _, name := range names {
		readers[name]++
	}
	exports := make(map[string]string)
	for path, name := range names {
		if text, ok := envText(items[path]); ok && readers[name] == 1 {
			exports[name] = text
		}
	}
	return exports
}

// envText is the text LoadEnv reads back as item's effective value when that
// differs from the default: a scalar, or a list's scalars joined by commas, which
// none may hold. Empty text reads as unset, and a variable holds no NUL.
func envText(item configItem) (string, bool) {
	value, err := typedValue(item, item.currentValue, false)
	if err != nil || reflect.DeepEqual(value, item.defaultValue) {
		return "", false
	}
	v, err := fileValue(reflect.ValueOf(value), 0)
	list, isList := v.([]any)
	if err != nil || isList && item.defaultValue == nil {
		return "", false // a path without a type takes its text whole
	}
	if !isList {
		list = []any{v}
	}
	parts := make([]string, len(list))
	for i, x := range list {
		switch x.(type) {
		case nil, []any, map[string]any:
			return "", false
		}
		parts[i] = fmt.Sprint(x)
		if isList && strings.Contains(parts[i], ",") {
			return "", false
		}
	}
	text := strings.Join(parts, ",")
	return text, text != "" && !strings.ContainsRune(text, 0)
}

// envRead is what one read of the environment found
type envRead struct {
	values  map[string]any    // by path, the text of each variable set
	names   map[string]string // by those paths, the variable each reads
	unknown []string          // the variables set under the prefix that no path reads
}

func (e envRead) name(path string) string { return nameText(e.names[path]) }

// loadEnv makes what env found the environment source
func (n *candidate) loadEnv(env envRead) error {
	if err := n.replaceSource(SourceEnv, env.values); err != nil {
		return err
	}
	n.setUnknown(SourceEnv, slices.DeleteFunc(env.unknown, func(name string) bool { return name == n.envVar }))
	return nil
}

// readEnv reads the variable of each path in items. A variable unset since the
// last load is not among the values, so the load takes its value away. With no
// prefix, transform or variable of a path's own it reads, and makes, nothing.
func readEnv(opts LoadOptions, items map[string]configItem) (envRead, error) {
	var env envRead
	var set []string // the paths whose variable is set
	for path, item := range items {
		if name, read := envVariable(opts, path, item); read {
			if value, ok := lookupEnv(name); ok {
				if set = append(set, path); env.values == nil {
					env.values, env.names = make(map[string]any), make(map[string]string)
				}
				env.values[path], env.names[path] = value, name
			}
		}
	}
	if len(opts.EnvWhitelist) > 0 {
		for _, path := range slices.Sorted(maps.Keys(opts.EnvWhitelist)) {
			if _, registered := items[path]; opts.EnvWhitelist[path] && !registered {
				return env, wrapError(ErrPathNotRegistered, fmt.Errorf("EnvWhitelist: path %q is not registered", path))
			}
		}
	}
	// In path order, so of two paths that share a variable the same one is named first
	slices.Sort(set)
	byVar := make(map[string]string, len(set)) // each variable set, to the path that reads it
	for _, path := range set {
		name := env.names[path]
		if other, dup := byVar[name]; dup {
			return env, wrapError(ErrInvalidPath, fmt.Errorf("%s would set both %s and %s", nameText(name), other, path))
		}
		byVar[name] = path
	}
	if opts.EnvPrefix != "" {
		for _, entry := range os.Environ() {
			name, value, _ := strings.Cut(entry, "=")
			if _, read := byVar[name]; !read && value != "" && strings.HasPrefix(name, opts.EnvPrefix) {
				env.unknown = append(env.unknown, name)
			}
		}
		slices.Sort(env.unknown)
	}
	return env, nil
}

// envVariable names the variable path reads, when the whitelist admits it: its
// own, else the custom transform's, else EnvName's under a prefix; without any
// the path is not read
func envVariable(opts LoadOptions, path string, item configItem) (name string, read bool) {
	if opts.EnvWhitelist != nil && !opts.EnvWhitelist[path] {
		return "", false
	}
	switch {
	case item.envName != "":
		return item.envName, true
	case opts.EnvTransform != nil:
		return opts.EnvTransform(path), true
	case opts.EnvPrefix != "":
		return EnvName(opts.EnvPrefix, path), true
	}
	return "", false
}

// envNames maps each path the environment reads to its variable. items is a
// published map, read under no lock, since a transform may read the Config.
func envNames(opts LoadOptions, items map[string]configItem) map[string]string {
	var names map[string]string
	for path, item := range items {
		if name, read := envVariable(opts, path, item); read {
			if names == nil {
				names = make(map[string]string, len(items))
			}
			names[path] = name
		}
	}
	return names
}

// EnvName is the variable the default rule reads path from under prefix:
// SERVER_LOG_LEVEL after the prefix for server.log-level
func EnvName(prefix, path string) string {
	var b strings.Builder
	b.Grow(len(prefix) + len(path))
	b.WriteString(prefix)
	for i := 0; i < len(path); i++ {
		switch c := path[i]; {
		case c == '.' || c == '-':
			b.WriteByte('_')
		case 'a' <= c && c <= 'z':
			b.WriteByte(c - 'a' + 'A')
		case c < utf8.RuneSelf:
			b.WriteByte(c)
		default:
			// Beyond ASCII a letter's capital may be longer than the letter
			return prefix + strings.ToUpper(strings.NewReplacer(".", "_", "-", "_").Replace(path))
		}
	}
	return b.String()
}

// lookupEnv takes an empty variable as unset, so a template may leave one blank
func lookupEnv(name string) (string, bool) {
	value, ok := os.LookupEnv(name)
	return value, ok && value != ""
}

// LoadCLI replaces the command-line source with args, read by the registered
// paths: --path=value, --path value for a path that is no boolean, a bare --path
// for a boolean one. Its errors match ErrCLIParse and, but for a required path's
// or a validator's refusal, name the --key.
func (c *Config) LoadCLI(args []string) error {
	return sourced(ErrCLIParse, cliName, c.publish(func(next *candidate) error { return next.loadCLI(args) }))
}

func cliName(path string) string { return "--" + path }

// loadCLI makes args the command-line source: their values, the keys no path
// takes, which StrictKeys refuses, and the words
func (n *candidate) loadCLI(args []string) error {
	values, unknown, words, err := n.parseArgs(args)
	if err != nil {
		return err
	}
	if n.options.StrictKeys && len(unknown) > 0 {
		return wrapError(ErrValidation, &UnknownKeysError{Source: SourceCLI, Keys: unknown})
	}
	return n.commandLine(values, unknown, words)
}

// commandLine makes values the command-line source, beside what it held that is
// no value: the keys no path takes and the words
func (n *candidate) commandLine(values map[string]any, unknown, words []string) error {
	if err := n.replaceSource(SourceCLI, values); err != nil {
		return err
	}
	n.setUnknown(SourceCLI, unknown)
	n.args = words
	return nil
}

// replaceSource makes values the whole of source: a path they lack loses its
// value. Of several refused values the first in path order is reported, every
// run, and a refusal leaves the candidate as it was.
func (n *candidate) replaceSource(source Source, values map[string]any) error {
	type admitted struct {
		path  string
		value any
	}
	var refusal error
	var at string // the path refused, the first in path order so far
	accepted := make([]admitted, 0, len(values))
	for path, value := range values {
		item, ok := n.items[path]
		if !ok {
			continue // unregistered since the source was read
		}
		owned, err := admitValue(path, item, source, value)
		if err == nil {
			accepted = append(accepted, admitted{path, owned})
		} else if refusal == nil || path < at {
			refusal, at = err, path
		}
	}
	if refusal != nil {
		return refusal
	}
	for path, item := range n.items {
		if _, held := item.held(source); held {
			if _, set := values[path]; !set {
				n.put(path, source, nil)
			}
		}
	}
	for _, a := range accepted {
		n.put(a.path, source, a.value)
	}
	return nil
}

// parseArgs reads args by the registered paths, the last of a repeated key
// winning. Only a path that is no boolean takes the next word as its value, so a
// switch or a key no path takes never swallows one. What is no --key, and all
// after "--", is a word.
func (n *candidate) parseArgs(args []string) (values map[string]any, unknown, words []string, err error) {
	for i := 0; i < len(args); i++ {
		key, isKey := strings.CutPrefix(args[i], "--")
		if !isKey {
			words = append(words, args[i])
			continue
		}
		if key == "" {
			words = append(words, args[i+1:]...)
			break
		}
		key, text, hasText := strings.Cut(key, "=")
		if err := validatePath(key); err != nil {
			return nil, nil, nil, placed("--"+nameText(key), err)
		}
		item, registered := n.items[key]
		if !registered {
			unknown = append(unknown, key)
			continue
		}
		if values == nil {
			values = make(map[string]any)
		}
		switch {
		case hasText:
			values[key] = text
		case !isSwitch(item) && i+1 < len(args) && !strings.HasPrefix(args[i+1], "--"):
			i++
			values[key] = args[i]
		default:
			values[key] = true
		}
	}
	// After the last repeat won: a bare key is the bool true, which only a switch
	// takes. Of several the first in key order is named.
	bare := ""
	for key, value := range values {
		if value == true && (bare == "" || key < bare) && !isSwitch(n.items[key]) {
			bare = key
		}
	}
	if bare != "" {
		return nil, nil, nil, wrapError(ErrTypeMismatch, fmt.Errorf("--%s needs a value", bare))
	}
	slices.Sort(unknown)
	return values, slices.Compact(unknown), words, nil
}

// isSwitch reports a bool or *bool path, the kind a bare --key sets
func isSwitch(item configItem) bool {
	t := reflect.TypeOf(item.defaultValue)
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t != nil && t.Kind() == reflect.Bool
}
