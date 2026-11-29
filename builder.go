package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
)

// Builder collects a Config's sources, schema and validators for one Build
type Builder struct {
	cfg             *Config
	opts            LoadOptions
	defaults        any
	securityOpts    *SecurityOptions
	prefix          string
	file            string
	args            []string
	err             error
	validators      []ValidatorFunc
	typedValidators []any
}

// ValidatorFunc checks a Config once Build has loaded every source
type ValidatorFunc func(c *Config) error

// NewBuilder starts a builder reading os.Args; WithArgs(nil) reads none
func NewBuilder() *Builder {
	return &Builder{
		cfg:             New(),
		opts:            DefaultLoadOptions(),
		args:            os.Args[1:],
		validators:      make([]ValidatorFunc, 0),
		typedValidators: make([]any, 0),
	}
}

// Build registers the defaults, loads every source, then runs Validate, the
// validators and, on the filled target, the typed validators. A missing file
// is returned with the Config when nothing else failed.
func (b *Builder) Build() (*Config, error) {
	if b.err != nil {
		return nil, b.err
	}
	if b.securityOpts != nil {
		b.cfg.securityOpts = b.securityOpts
	}

	// WithDefaults' struct, else the target's own values
	if b.defaults != nil {
		if b.cfg.structCache != nil {
			t := reflect.TypeOf(b.defaults)
			if t.Kind() == reflect.Pointer {
				t = t.Elem()
			}
			if t != b.cfg.structCache.targetType {
				return nil, wrapError(ErrTypeMismatch, fmt.Errorf("explicit defaults must have the target struct type"))
			}
		}
		if err := b.cfg.RegisterStruct(b.prefix, b.defaults); err != nil {
			return nil, wrapError(ErrTypeMismatch, fmt.Errorf("failed to register defaults: %w", err))
		}
	} else if b.cfg.structCache != nil && b.cfg.structCache.target != nil {
		if err := b.cfg.RegisterStruct(b.prefix, b.cfg.structCache.target); err != nil {
			return nil, wrapError(ErrTypeMismatch, fmt.Errorf("failed to register target struct as defaults: %w", err))
		}
	}

	// Set before loading, so a watcher finds a file that is missing now
	b.cfg.configFilePath = b.file
	if b.cfg.structCache != nil {
		b.cfg.structCache.prefix = strings.TrimSuffix(b.prefix, ".")
	}

	loadErr := b.cfg.loadWithOptions(b.file, b.args, b.opts)
	if loadErr != nil && !errors.Is(loadErr, ErrConfigNotFound) {
		return nil, loadErr
	}

	if err := b.cfg.Validate(); err != nil {
		return nil, err
	}
	for _, validator := range b.validators {
		if err := validator(b.cfg); err != nil {
			return nil, wrapError(ErrValidation, fmt.Errorf("configuration validation failed: %w", err))
		}
	}

	if b.cfg.structCache != nil && b.cfg.structCache.target != nil {
		populatedTarget, err := b.cfg.AsStruct()
		if err != nil {
			return nil, wrapError(ErrValidation, fmt.Errorf("failed to populate target struct for validation: %w", err))
		}

		reflect.ValueOf(b.cfg.structCache.target).Elem().Set(reflect.ValueOf(populatedTarget).Elem())

		for _, validator := range b.typedValidators {
			validatorFunc := reflect.ValueOf(validator)
			validatorType := validatorFunc.Type()
			if validatorType.In(0) != reflect.TypeOf(populatedTarget) {
				return nil, wrapError(ErrTypeMismatch, fmt.Errorf("typed validator signature %v does not match target type %T", validatorType, populatedTarget))
			}

			results := validatorFunc.Call([]reflect.Value{reflect.ValueOf(populatedTarget)})
			if !results[0].IsNil() {
				err := results[0].Interface().(error)
				return nil, wrapError(ErrValidation, fmt.Errorf("typed configuration validation failed: %w", err))
			}
		}
	}

	return b.cfg, loadErr
}

// MustBuild is Build, panicking on any error but a missing file
func (b *Builder) MustBuild() *Config {
	cfg, err := b.Build()
	if err != nil && !errors.Is(err, ErrConfigNotFound) {
		panic(fmt.Sprintf("config build failed: %v", err))
	}
	return cfg
}

// WithDefaults registers defaults' fields in place of the target's values
func (b *Builder) WithDefaults(defaults any) *Builder {
	b.defaults = defaults
	return b
}

func (b *Builder) WithSecurityOptions(opts SecurityOptions) *Builder {
	b.securityOpts = &opts
	return b
}

// WithPrefix puts the registered paths, and the target's section, under prefix
func (b *Builder) WithPrefix(prefix string) *Builder {
	b.prefix = prefix
	return b
}

func (b *Builder) WithEnvPrefix(prefix string) *Builder {
	b.opts.EnvPrefix = prefix
	return b
}

func (b *Builder) WithFile(path string) *Builder {
	b.file = path
	return b
}

func (b *Builder) WithArgs(args []string) *Builder {
	b.args = append([]string(nil), args...)
	return b
}

// WithSources orders the sources, first wins
func (b *Builder) WithSources(sources ...Source) *Builder {
	for _, source := range sources {
		if !validSource(source) {
			b.err = wrapError(ErrTypeMismatch, fmt.Errorf("invalid source %q", source))
			return b
		}
	}
	b.opts.Sources = append([]Source(nil), sources...)
	return b
}

func (b *Builder) WithEnvTransform(fn EnvTransformFunc) *Builder {
	b.opts.EnvTransform = fn
	return b
}

// WithEnvWhitelist limits the environment source to paths
func (b *Builder) WithEnvWhitelist(paths ...string) *Builder {
	if b.opts.EnvWhitelist == nil {
		b.opts.EnvWhitelist = make(map[string]bool)
	}
	for _, path := range paths {
		b.opts.EnvWhitelist[path] = true
	}
	return b
}

// WithTarget names the struct Build fills once and AsStruct copies; its values
// are the defaults unless WithDefaults gives others
func (b *Builder) WithTarget(target any) *Builder {
	rv := reflect.ValueOf(target)
	if rv.Kind() != reflect.Ptr || rv.IsNil() {
		b.err = wrapError(ErrTypeMismatch, fmt.Errorf("WithTarget requires non-nil pointer to struct, got %T", target))
		return b
	}

	elem := rv.Elem()
	if elem.Kind() != reflect.Struct {
		b.err = wrapError(ErrTypeMismatch, fmt.Errorf("WithTarget requires pointer to struct, got pointer to %v", elem.Kind()))
		return b
	}

	if b.cfg.structCache == nil {
		b.cfg.structCache = &structCache{
			target:     target,
			targetType: elem.Type(),
		}
	}

	return b
}

// WithFileDiscovery picks the file: the CLI flag's value, else the variable's,
// else the first of Name with an extension in the search paths; none is no error.
// The flag it reads is taken out of the arguments, which are copied first.
func (b *Builder) WithFileDiscovery(opts FileDiscoveryOptions) *Builder {
	if opts.CLIFlag != "" {
		for i, arg := range b.args {
			if arg == "--" {
				break
			}
			if arg == opts.CLIFlag && i+1 < len(b.args) {
				b.file = b.args[i+1]
				b.args = slices.Delete(slices.Clone(b.args), i, i+2)
				return b
			}
			if path, ok := strings.CutPrefix(arg, opts.CLIFlag+"="); ok {
				b.file = path
				b.args = slices.Delete(slices.Clone(b.args), i, i+1)
				return b
			}
		}
	}

	if opts.EnvVar != "" {
		if path := os.Getenv(opts.EnvVar); path != "" {
			b.file = path
			return b
		}
	}

	searchPaths := append([]string(nil), opts.Paths...)
	if opts.UseCurrentDir {
		if cwd, err := os.Getwd(); err == nil {
			searchPaths = append(searchPaths, cwd)
		}
	}

	if opts.UseXDG {
		searchPaths = append(searchPaths, getXDGConfigPaths(opts.Name)...)
	}

	for _, dir := range searchPaths {
		for _, ext := range opts.Extensions {
			path := filepath.Join(dir, opts.Name+ext)
			if _, err := os.Stat(path); err == nil {
				b.file = path
				return b
			}
		}
	}

	return b
}

// WithValidator adds fn to the validators Build runs in order, stopping at the first error
func (b *Builder) WithValidator(fn ValidatorFunc) *Builder {
	if fn != nil {
		b.validators = append(b.validators, fn)
	}
	return b
}

// WithTypedValidator adds fn, a func(*T) error for WithTarget's *T, which Build
// runs on the filled target after the other validators
func (b *Builder) WithTypedValidator(fn any) *Builder {
	if fn == nil {
		return b
	}
	t := reflect.TypeOf(fn)
	if t.Kind() != reflect.Func || t.NumIn() != 1 || t.NumOut() != 1 || t.Out(0) != reflect.TypeOf((*error)(nil)).Elem() {
		b.err = wrapError(ErrTypeMismatch, fmt.Errorf("WithTypedValidator requires a function with signature func(*T) error"))
		return b
	}

	if reflect.ValueOf(fn).IsNil() {
		return b
	}
	b.typedValidators = append(b.typedValidators, fn)
	return b
}
