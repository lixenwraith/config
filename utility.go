package config

import (
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// Quick registers structDefaults and loads configFile, the environment under
// envPrefix and os.Args, in the default precedence
func Quick(structDefaults any, envPrefix, configFile string) (*Config, error) {
	cfg := New()

	if structDefaults != nil {
		if err := cfg.RegisterStruct("", structDefaults); err != nil {
			return nil, wrapError(ErrTypeMismatch, fmt.Errorf("failed to register defaults: %w", err))
		}
	}

	opts := DefaultLoadOptions()
	opts.EnvPrefix = envPrefix

	err := cfg.loadWithOptions(configFile, os.Args[1:], opts)
	return cfg, err
}

// QuickCustom is Quick with opts in place of the default precedence and prefix
func QuickCustom(structDefaults any, opts LoadOptions, configFile string) (*Config, error) {
	cfg := NewWithOptions(opts)
	if structDefaults != nil {
		if err := cfg.RegisterStruct("", structDefaults); err != nil {
			return nil, wrapError(ErrTypeMismatch, fmt.Errorf("failed to register defaults: %w", err))
		}
	}

	err := cfg.loadWithOptions(configFile, os.Args[1:], opts)
	return cfg, err
}

// MustQuick is Quick, panicking on any error but a missing file
func MustQuick(structDefaults any, envPrefix, configFile string) *Config {
	cfg, err := Quick(structDefaults, envPrefix, configFile)
	if err != nil && !errors.Is(err, ErrConfigNotFound) {
		panic(fmt.Sprintf("config initialization failed: %v", err))
	}
	return cfg
}

// GenerateFlags returns a flag set with a flag per registered path, its default the path's
func (c *Config) GenerateFlags() *flag.FlagSet {
	fs := flag.NewFlagSet("config", flag.ContinueOnError)

	c.mutex.RLock()
	defer c.mutex.RUnlock()

	for path, item := range c.items {
		switch v := item.defaultValue.(type) {
		case bool:
			fs.Bool(path, v, fmt.Sprintf("Config: %s", path))
		case int64:
			fs.Int64(path, v, fmt.Sprintf("Config: %s", path))
		case int:
			fs.Int(path, v, fmt.Sprintf("Config: %s", path))
		case float64:
			fs.Float64(path, v, fmt.Sprintf("Config: %s", path))
		case string:
			fs.String(path, v, fmt.Sprintf("Config: %s", path))
		default:
			fs.String(path, fmt.Sprintf("%v", v), fmt.Sprintf("Config: %s", path))
		}
	}

	return fs
}

// BindFlags replaces the command-line source with the flags fs parsed
func (c *Config) BindFlags(fs *flag.FlagSet) error {
	if fs == nil {
		return wrapError(ErrCLIParse, fmt.Errorf("nil flag set"))
	}
	values := make(map[string]any)
	fs.Visit(func(f *flag.Flag) { values[f.Name] = f.Value.String() })
	c.mutex.Lock()
	defer c.mutex.Unlock()
	for path := range values {
		if _, ok := c.items[path]; !ok {
			return wrapError(ErrCLIParse, fmt.Errorf("failed to bind unregistered flag %q: %w", path, ErrPathNotRegistered))
		}
	}
	if err := c.replaceSourceLocked(SourceCLI, values); err != nil {
		return wrapError(ErrCLIParse, err)
	}
	return nil
}

// Validate requires each named path, else each required one, to be set by a
// source that outranks the defaults, even to the default's value
func (c *Config) Validate(required ...string) error {
	c.mutex.RLock()
	defer c.mutex.RUnlock()

	var missing []string
	if len(required) == 0 {
		for path, item := range c.items {
			if item.required {
				required = append(required, path)
			}
		}
	}

	for _, path := range required {
		item, exists := c.items[path]
		if !exists {
			missing = append(missing, path+" (not registered)")
			continue
		}

		if reflect.DeepEqual(item.currentValue, item.defaultValue) {
			hasValue := false
			for _, source := range c.options.Sources {
				if source == SourceDefault {
					break
				}
				val := item.values[source]
				if val != nil {
					hasValue = true
					break
				}
			}
			if !hasValue {
				missing = append(missing, path)
			}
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
	defer c.mutex.RUnlock()

	var b strings.Builder
	b.WriteString("Configuration Debug Info:\n")
	fmt.Fprintf(&b, "Precedence: %v\n", c.options.Sources)
	b.WriteString("Current values:\n")
	for _, path := range slices.Sorted(maps.Keys(c.items)) {
		item := c.items[path]
		fmt.Fprintf(&b, "  %s:\n    Current: %s\n    Default: %s\n", path, debugText(item.currentValue), debugText(item.defaultValue))
		for _, source := range slices.Sorted(maps.Keys(item.values)) {
			fmt.Fprintf(&b, "    %s: %s\n", source, debugText(item.values[source]))
		}
	}
	return b.String()
}

// debugText is v as %v prints it, escaped where strconv.Quote escapes
func debugText(v any) string {
	quoted := strconv.Quote(fmt.Sprint(v))
	return quoted[1 : len(quoted)-1]
}

// Dump writes the effective values to stdout as TOML
func (c *Config) Dump() error {
	c.mutex.RLock()
	saved, err := c.savedLocked("")
	c.mutex.RUnlock()
	if err != nil {
		return wrapError(ErrFileFormat, err)
	}
	data, err := marshalSaved(saved)
	if err != nil {
		return wrapError(ErrFileFormat, err)
	}
	_, err = os.Stdout.Write(data)
	return err
}

// Clone deep-copies the configuration, not its watcher or subscriptions
func (c *Config) Clone() *Config {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	clone := NewWithOptions(c.options)
	clone.configFilePath = c.configFilePath
	clone.loadedFile = c.loadedFile // never written into
	clone.unknownCLIKeys = append([]string(nil), c.unknownCLIKeys...)
	if c.securityOpts != nil {
		opts := *c.securityOpts
		clone.securityOpts = &opts
	}
	for path, item := range c.items {
		next := item
		next.defaultValue, next.currentValue = cloneOwned(item.defaultValue), cloneOwned(item.currentValue)
		next.values = make(map[Source]any, len(item.values))
		for source, value := range item.values {
			next.values[source] = cloneOwned(value)
		}
		clone.items[path] = next
	}
	if c.structCache != nil {
		clone.structCache = &structCache{targetType: c.structCache.targetType, prefix: c.structCache.prefix}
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

	rawValue, exists := c.Get(path)
	if !exists {
		return zero, wrapError(ErrPathNotFound, fmt.Errorf("path %q not found", path))
	}

	var target T
	if err := decodeConfig(rawValue, &target); err != nil {
		return zero, err
	}
	return target, nil
}

// GetTypedWithDefault is GetTyped, registering path with defaultValue first when
// no registration has made it
func GetTypedWithDefault[T any](c *Config, path string, defaultValue T) (T, error) {
	c.mutex.Lock()
	if item, exists := c.items[path]; exists {
		raw := item.currentValue
		c.mutex.Unlock()
		var result T
		if err := decodeConfig(raw, &result); err != nil {
			return result, err
		}
		return result, nil
	}
	if err := validatePath(path); err != nil {
		c.mutex.Unlock()
		return defaultValue, err
	}
	owned, err := copyValue(defaultValue)
	if err == nil {
		err = c.registerLocked(path, owned)
	}
	c.mutex.Unlock()
	if err != nil {
		return defaultValue, err
	}
	var result T
	err = decodeConfig(owned, &result)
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
