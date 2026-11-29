package config

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
)

// Source represents a configuration source, used to define load precedence
type Source string

const (
	// SourceDefault represents use of registered default values
	SourceDefault Source = "default"
	// SourceFile represents values loaded from a configuration file
	SourceFile Source = "file"
	// SourceEnv represents values loaded from environment variables
	SourceEnv Source = "env"
	// SourceCLI represents values loaded from command-line arguments
	SourceCLI Source = "cli"
)

// EnvTransformFunc converts a configuration path to an environment variable name
type EnvTransformFunc func(path string) string

// LoadOptions configures how configuration is loaded from multiple sources
type LoadOptions struct {
	// Sources defines the precedence order (first = highest priority)
	// Default: [SourceCLI, SourceEnv, SourceFile, SourceDefault]
	Sources []Source

	// EnvPrefix is prepended to environment variable names
	// Example: "MYAPP_" transforms "server.port" to "MYAPP_SERVER_PORT"
	EnvPrefix string

	// EnvTransform customizes how paths map to environment variables
	// If nil, uses default transformation (dots to underscores, uppercase)
	EnvTransform EnvTransformFunc

	// EnvWhitelist limits which paths are checked for env vars (nil = all)
	EnvWhitelist map[string]bool
}

func DefaultLoadOptions() LoadOptions {
	return LoadOptions{
		Sources: []Source{SourceCLI, SourceEnv, SourceFile, SourceDefault},
	}
}

func cloneLoadOptions(opts LoadOptions) LoadOptions {
	opts.Sources = slices.Clone(opts.Sources)
	if len(opts.Sources) == 0 {
		opts.Sources = DefaultLoadOptions().Sources
	}
	opts.EnvWhitelist = maps.Clone(opts.EnvWhitelist)
	return opts
}

func (c *Config) loadWithOptions(filePath string, args []string, opts LoadOptions) error {
	opts = cloneLoadOptions(opts)
	c.SetLoadOptions(opts)

	var loadErrors []error
	var missingFile error

	for i := len(opts.Sources) - 1; i >= 0; i-- {
		source := opts.Sources[i]

		switch source {
		case SourceDefault:
			continue // registration placed the defaults

		case SourceFile:
			if filePath != "" {
				if err := c.loadFile(filePath); err != nil {
					if errors.Is(err, ErrConfigNotFound) {
						missingFile = err
					} else {
						return wrapError(ErrFileAccess, err) // only a missing file is not fatal
					}
				}
			}

		case SourceEnv:
			if err := c.loadEnv(opts); err != nil {
				loadErrors = append(loadErrors, wrapError(ErrEnvParse, err))
			}

		case SourceCLI:
			if err := c.loadCLI(args); err != nil {
				loadErrors = append(loadErrors, wrapError(ErrCLIParse, err))
			}
		}
	}

	if len(loadErrors) != 0 {
		return errors.Join(loadErrors...)
	}
	return missingFile
}

// LoadEnv replaces the environment source with the variables set now
func (c *Config) LoadEnv(prefix string) error {
	c.mutex.RLock()
	opts := cloneLoadOptions(c.options)
	c.mutex.RUnlock()
	opts.EnvPrefix = prefix
	return c.loadEnv(opts)
}

// LoadCLI replaces the command-line source with args
func (c *Config) LoadCLI(args []string) error {
	if err := c.loadCLI(args); err != nil {
		return wrapError(ErrCLIParse, err)
	}
	return nil
}

// LoadFile replaces the file source with the TOML file at filePath
func (c *Config) LoadFile(filePath string) error {
	if err := c.loadFile(filePath); err != nil {
		return wrapError(ErrFileAccess, err)
	}
	return nil
}

// DiscoverEnv maps each path whose variable is set to the variable's name
func (c *Config) DiscoverEnv(prefix string) map[string]string {
	c.mutex.RLock()
	opts := cloneLoadOptions(c.options)
	c.mutex.RUnlock()
	opts.EnvPrefix = prefix
	discovered := make(map[string]string)
	for path, name := range c.envNames(opts) {
		if _, set := lookupEnv(name); set {
			discovered[path] = name
		}
	}
	return discovered
}

// ExportEnv gives each effective value that differs from its default as the
// variable LoadEnv reads and the text it reads back; a value without one, as a
// table, is left out
func (c *Config) ExportEnv(prefix string) map[string]string {
	c.mutex.RLock()
	opts := cloneLoadOptions(c.options)
	texts := make(map[string]string)
	for path, item := range c.items {
		if text, ok := envText(item); ok {
			texts[path] = text
		}
	}
	c.mutex.RUnlock()
	opts.EnvPrefix = prefix
	exports := make(map[string]string)
	for path, name := range c.envNames(opts) {
		if text, ok := texts[path]; ok {
			exports[name] = text
		}
	}
	return exports
}

// envText is the text LoadEnv reads back as item's effective value when that
// differs from the default: a scalar, or a list's scalars joined by commas, which
// none may hold. Empty text reads as unset, and a variable holds no NUL.
func envText(item configItem) (string, bool) {
	value, err := typedValue(item, item.currentValue)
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

// loadEnv replaces the environment source, so a variable unset since the last
// load takes its value away
func (c *Config) loadEnv(opts LoadOptions) error {
	names := c.envNames(opts)
	values := make(map[string]any)
	byVar := make(map[string]string, len(names))
	for _, path := range slices.Sorted(maps.Keys(names)) {
		name := names[path]
		if value, set := lookupEnv(name); set {
			if other, dup := byVar[name]; dup {
				return fmt.Errorf("%s would set both %s and %s", name, other, path)
			}
			byVar[name] = path
			values[path] = value
		}
	}
	c.mutex.Lock()
	defer c.mutex.Unlock()
	return c.replaceSourceLocked(SourceEnv, values)
}

// envNames maps each path the whitelist admits to its variable: its own, else
// the transform's, run outside the lock since a transform may read the Config
func (c *Config) envNames(opts LoadOptions) map[string]string {
	c.mutex.RLock()
	names := make(map[string]string, len(c.items))
	for path, item := range c.items {
		if opts.EnvWhitelist == nil || opts.EnvWhitelist[path] {
			names[path] = item.envName
		}
	}
	c.mutex.RUnlock()
	transform := opts.EnvTransform
	if transform == nil {
		transform = defaultEnvTransform(opts.EnvPrefix)
	}
	for path, name := range names {
		if name == "" {
			names[path] = transform(path)
		}
	}
	return names
}

// lookupEnv takes an empty variable as unset, so a template may leave one blank
func lookupEnv(name string) (string, bool) {
	value, ok := os.LookupEnv(name)
	return value, ok && value != ""
}

func (c *Config) loadCLI(args []string) error {
	parsed, stray, err := parseArgs(args)
	if err != nil {
		return err
	}
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if err := c.replaceSourceLocked(SourceCLI, parsed); err != nil {
		return err
	}
	c.unknownCLIKeys = append(c.unknownCLIKeys, stray...)
	return nil
}

// Validate the entire replacement before any mutation. Caller holds c.mutex.
func (c *Config) replaceSourceLocked(source Source, values map[string]any, guard ...func() error) error {
	accepted := make(map[string]any, len(values))
	var unknown []string
	for path, value := range values {
		item, ok := c.items[path]
		if !ok {
			if source == SourceCLI {
				unknown = append(unknown, path)
			}
			continue
		}
		if source == SourceEnv || source == SourceCLI {
			value = textList(item.defaultValue, value)
		}
		if t := reflect.TypeOf(item.defaultValue); source == SourceCLI && value == true && t != nil && t.Kind() != reflect.Bool {
			return fmt.Errorf("--%s needs a value", path)
		}
		if err := validateValue(item, value); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		owned, err := copyValue(value)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		accepted[path] = owned
	}
	if len(guard) > 0 {
		if err := guard[0](); err != nil {
			return err
		}
	}
	for path, item := range c.items {
		if value, ok := accepted[path]; ok {
			item.values[source] = value
		} else {
			delete(item.values, source)
		}
		item.currentValue = c.computeValue(item)
		c.items[path] = item
	}
	if source == SourceCLI {
		slices.Sort(unknown)
		c.unknownCLIKeys = unknown
	}
	c.invalidateCache()
	return nil
}

// defaultEnvTransform maps server.port to <prefix>SERVER_PORT
func defaultEnvTransform(prefix string) EnvTransformFunc {
	return func(path string) string {
		env := strings.ReplaceAll(path, ".", "_")
		env = strings.ToUpper(env)
		if prefix != "" {
			env = prefix + env
		}
		return env
	}
}

// parseArgs maps each --path=value, --path value and bare --path (the bool true,
// which only a bool path takes) to its path, the last of a repeated one winning;
// arguments that are no --flag before "--" come back as stray
func parseArgs(args []string) (map[string]any, []string, error) {
	result := make(map[string]any)
	var stray []string
	for i := 0; i < len(args); i++ {
		key, isFlag := strings.CutPrefix(args[i], "--")
		if !isFlag {
			stray = append(stray, args[i])
			continue
		}
		if key == "" {
			break // arguments after the terminator are positional
		}
		var value any = true
		if k, v, hasValue := strings.Cut(key, "="); hasValue {
			key, value = k, v
		} else if i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
			i++
			value = args[i]
		}
		if err := validatePath(key); err != nil {
			return nil, nil, fmt.Errorf("command-line key %q: %w", key, err)
		}
		if s, ok := value.(string); ok && len(s) > MaxValueSize {
			return nil, nil, ErrValueSize
		}
		result[key] = value
	}
	return result, stray, nil
}
