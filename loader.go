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

// ExportEnv formats each effective value that differs from its default, by the
// variable LoadEnv reads it from
func (c *Config) ExportEnv(prefix string) map[string]string {
	c.mutex.RLock()
	opts := cloneLoadOptions(c.options)
	changed := make(map[string]any)
	for path, item := range c.items {
		if !reflect.DeepEqual(item.currentValue, item.defaultValue) {
			changed[path] = item.currentValue
		}
	}
	c.mutex.RUnlock()
	opts.EnvPrefix = prefix
	exports := make(map[string]string)
	for path, name := range c.envNames(opts) {
		if value, ok := changed[path]; ok {
			exports[name] = fmt.Sprintf("%v", value)
		}
	}
	return exports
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
	if err := c.replaceSourceLocked(SourceCLI, flattenMap(parsed, "")); err != nil {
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

// parseArgs processes command-line arguments into a nested map structure. A
// bare flag is the bool true, which only a bool path accepts; arguments that
// are no --flag before "--" come back as stray, for UnknownCLIKeys.
func parseArgs(args []string) (result map[string]any, stray []string, err error) {
	result = make(map[string]any)
	i := 0
	for i < len(args) {
		arg := args[i]
		if !strings.HasPrefix(arg, "--") {
			stray = append(stray, arg)
			i++
			continue
		}

		argContent := strings.TrimPrefix(arg, "--")
		if argContent == "" {
			break // arguments after the terminator are positional
		}

		var keyPath string
		var valueStr string
		bare := false

		if strings.Contains(argContent, "=") {
			parts := strings.SplitN(argContent, "=", 2)
			keyPath = parts[0]
			valueStr = parts[1]
			i++
		} else {
			keyPath = argContent
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") {
				bare = true
				i++
			} else {
				valueStr = args[i+1]
				i += 2
			}
		}

		if keyPath == "" {
			continue
		}

		segments := strings.Split(keyPath, ".")
		for _, segment := range segments {
			if !isValidKeySegment(segment) {
				return nil, nil, wrapError(ErrInvalidPath, fmt.Errorf("invalid command-line key segment %q in path %q", segment, keyPath))
			}
		}

		if len(valueStr) > MaxValueSize {
			return nil, nil, ErrValueSize
		}
		if bare {
			setNestedValue(result, keyPath, true)
		} else {
			setNestedValue(result, keyPath, valueStr)
		}
	}

	return result, stray, nil
}
