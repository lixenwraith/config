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

// Builder collects a Config's sources, schema and validators for one Build
type Builder struct {
	opts            LoadOptions
	defaults        any
	target          any
	securityOpts    *SecurityOptions
	prefix          string
	file            string
	store           Store // read in place of file
	discovery       *FileDiscoveryOptions
	template        []byte
	args            []string
	flags           Flags // read in place of args
	flagNames       map[string]string
	err             error
	validators      []ValidatorFunc
	typedValidators []reflect.Value
	open            map[string]keyNames

	// What a template, upgrade options, discovery and a flag set alone need is
	// reached through these, so a program that asks for none links none of it
	setTemplate func(*candidate, map[string]any, []byte) error
	upgrade     func(*candidate) error
	discover    func(*Builder, []string, *flagsRead) (string, []string, error)
	readFlags   func(Flags, map[string]string) flagsRead
	bindFlags   func(*candidate, *flagsRead, map[string]string) (func(string) string, error)
}

// ValidatorFunc judges a state before it is published: c answers for that state
// alone and is dropped after the call. Its error refuses the publication and
// comes back as worded, matching ErrValidation.
type ValidatorFunc func(c *Config) error

// NewBuilder starts a builder reading os.Args; WithArgs(nil) reads none
func NewBuilder() *Builder {
	b := &Builder{opts: DefaultLoadOptions()}
	if len(os.Args) > 1 {
		b.args = os.Args[1:]
	}
	return b
}

// Build registers the defaults and admits the file, the environment and the
// command line into one state, which the required paths and the validators judge
// once, then fills the target. Its error is a failing file's alone, else the
// environment's and the command line's, a line each, else the refusal. A missing
// file is returned with the Config when nothing else failed.
func (b *Builder) Build() (*Config, error) {
	if b.err != nil {
		return nil, b.err
	}
	// A second Build would register what the first loaded as the defaults
	b.err = wrapError(ErrNotConfigured, errors.New("Build ran already: a builder makes one Config"))

	cfg := New()
	cfg.securityOpts, cfg.validators = b.securityOpts, b.validators
	schema := b.defaults // WithDefaults' struct, else the target's own values
	if b.target != nil {
		targetType := reflect.TypeOf(b.target)
		if t := reflect.TypeOf(schema); t != nil && t != targetType && t != targetType.Elem() {
			return nil, wrapError(ErrTypeMismatch, fmt.Errorf("explicit defaults must have the target struct type"))
		}
		for _, validator := range b.typedValidators {
			if validator.Type().In(0) != targetType {
				return nil, wrapError(ErrTypeMismatch, fmt.Errorf("typed validator signature %v does not match target type %v", validator.Type(), targetType))
			}
		}
		cfg.structCache = &structCache{targetType: targetType.Elem(), prefix: strings.TrimSuffix(b.prefix, ".")}
		cfg.typed = b.typedValidators
		if schema == nil {
			schema = b.target
		}
	} else if len(b.typedValidators) > 0 {
		return nil, wrapError(ErrNotConfigured, errors.New("WithTypedValidator needs WithTarget: it validates the target's type"))
	}
	var staged state
	if schema != nil {
		var err error
		if staged, err = stageStruct(b.prefix, schema); err != nil {
			return nil, err
		}
	}

	// Each source is read before the publication starts; one the precedence leaves out is not read, nor its store kept
	opts, err := ownOptions(b.opts)
	if err != nil {
		return nil, err
	}
	reads := func(source Source) bool { return slices.Contains(opts.Sources, source) }
	store, args := b.store, b.args
	switch {
	case store != nil && b.securityOpts != nil:
		return nil, wrapError(ErrNotConfigured, errors.New("WithStore with WithSecurityOptions: a store carries its own"))
	case store == nil && b.file != "":
		store = cfg.fileStore(b.file)
	}
	var flags *flagsRead // made only for a flag set: a func value's argument is the heap's
	if b.flags != nil {
		read := b.readFlags(b.flags, b.flagNames)
		flags = &read
	}
	if b.discovery != nil {
		var path string
		if path, args, err = b.discover(b, args, flags); err != nil {
			return nil, err
		} else if path != "" {
			store = cfg.fileStore(path)
		}
	}
	if store != nil && usable(store) == errNilStore {
		return nil, errNilStore
	}
	var root, shipped map[string]any
	var data []byte
	var env envRead
	var missing, envErr, cliErr error
	if b.template != nil {
		if shipped, err = parse(b.template); err != nil {
			return nil, placed("template", err)
		}
	}
	if store = kept(store); !reads(SourceFile) {
		store = nil
	}
	found := store != nil
	if found {
		var err error
		if root, data, err = readStore(store); errors.Is(err, ErrConfigNotFound) {
			missing, found = err, false
		} else if err != nil {
			return nil, err
		} else if data == nil || !fresh(store) {
			data = append([]byte{}, data...) // the Config's own, and never nil
		}
	}
	if reads(SourceEnv) {
		env, envErr = readEnv(opts, staged)
	}

	var built *candidate
	err = cfg.publish(func(next *candidate) error {
		// The store is kept even when its document is missing, so a watcher finds the file later
		next.options, next.built, next.store = opts, true, store
		if built = next; b.target != nil {
			next.target, next.structs = cfg.structCache, next.structs+1
		}
		if b.discovery != nil {
			next.envVar = b.discovery.EnvVar
		}
		next.open = maps.Clone(b.open)
		if err := next.merge(staged); err != nil {
			return err
		}
		if b.template != nil {
			if err := b.setTemplate(next, shipped, b.template); err != nil {
				return err
			}
		}
		if b.upgrade != nil {
			if err := b.upgrade(next); err != nil {
				return err
			}
		}
		if found {
			if err := next.apply(root, data, digestOf(data), store); err != nil {
				return err
			}
		}
		if envErr == nil {
			envErr = next.loadEnv(env)
		}
		name := cliName
		switch {
		case !reads(SourceCLI):
		case b.flags != nil:
			name, cliErr = b.bindFlags(next, flags, b.flagNames)
		default:
			cliErr = next.loadCLI(args)
		}
		envErr = sourced(ErrEnvParse, env.name, envErr)
		cliErr = sourced(ErrCLIParse, name, cliErr)
		if envErr != nil && cliErr != nil {
			return errors.Join(envErr, cliErr)
		}
		if envErr != nil {
			return envErr
		}
		return cliErr
	})
	if err != nil {
		return nil, err
	}
	if b.target != nil {
		// In place: a field that is no setting stays as the caller set it
		held := built.asTables()
		if err := held.scan(strings.TrimSuffix(b.prefix, "."), b.target); err != nil {
			return nil, err
		}
	}
	return cfg, missing
}

// MustBuild is Build, panicking on any error but a missing file
func (b *Builder) MustBuild() *Config {
	cfg, err := b.Build()
	// The Config tells, not the error: a validator's own may match ErrConfigNotFound
	if cfg == nil {
		panic(fmt.Sprintf("config build failed: %v", err))
	}
	return cfg
}

// WithDefaults registers defaults' fields in place of the target's values
func (b *Builder) WithDefaults(defaults any) *Builder {
	b.defaults = defaults
	return b
}

// WithSecurityOptions sets the checks of the file WithFile names, and of each
// the Config names later
func (b *Builder) WithSecurityOptions(opts SecurityOptions) *Builder {
	b.securityOpts = &opts
	return b
}

// WithPrefix puts the registered paths, and the target's section, under prefix
func (b *Builder) WithPrefix(prefix string) *Builder {
	b.prefix = prefix
	return b
}

// WithEnvPrefix names the prefix of the variables read; without it, and without
// WithEnvTransform, only the paths with a variable of their own are read
func (b *Builder) WithEnvPrefix(prefix string) *Builder {
	b.opts.EnvPrefix = prefix
	return b
}

// WithFile loads the file source from the TOML file at path; a missing one is
// kept, so a watcher finds it later
func (b *Builder) WithFile(path string) *Builder {
	b.file, b.store = path, nil
	return b
}

// WithTemplate makes doc the template, as SetTemplate does, once the defaults
// are registered: its values replace theirs
func (b *Builder) WithTemplate(doc []byte) *Builder {
	b.template, b.setTemplate = append([]byte{}, doc...), (*candidate).setTemplate
	return b
}

// WithUpgradeOptions sets what an Upgrade keeps and renames, as
// SetUpgradeOptions does, once the defaults are registered
func (b *Builder) WithUpgradeOptions(opts UpgradeOptions) *Builder {
	opts.Renames = maps.Clone(opts.Renames)
	b.upgrade = func(next *candidate) error { return next.setUpgradeOptions(opts) }
	return b
}

// WithStore loads the file source from s in place of a file. A store carries its
// own checks: with WithSecurityOptions it is a Build error, as is a nil one that
// no later WithFile, WithStore or discovery replaces.
func (b *Builder) WithStore(s Store) *Builder {
	if s == nil {
		s = (*FileStore)(nil) // a choice still, which Build refuses
	}
	b.store, b.file = s, ""
	return b
}

func (b *Builder) WithArgs(args []string) *Builder {
	b.args = append([]string(nil), args...)
	return b
}

// WithFlags makes the flags fs has parsed by Build the command-line source, in
// place of the arguments and as BindFlags binds them, inside Build's one state
func (b *Builder) WithFlags(fs Flags, names map[string]string) *Builder {
	if fs == nil {
		b.err = errNoFlags
		return b
	}
	b.flags, b.flagNames, b.readFlags = fs, maps.Clone(names), readFlags
	b.bindFlags = func(next *candidate, flags *flagsRead, names map[string]string) (func(string) string, error) {
		return flags.name, next.bindFlags(flags, names)
	}
	return b
}

// WithStrictKeys refuses a file or a command line holding a key no registration
// takes, at Build and at each later load, with an UnknownKeysError
func (b *Builder) WithStrictKeys() *Builder {
	b.opts.StrictKeys = true
	return b
}

// WithSources orders the sources, first wins; SourceRuntime goes first and
// SourceDefault last when the list lacks them
func (b *Builder) WithSources(sources ...Source) *Builder {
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

// WithTarget names the struct Build fills in place, once the state passed, and
// AsStruct copies; its values are the defaults unless WithDefaults gives others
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

	if b.target == nil {
		b.target = target
	}
	return b
}

// WithOpenTable marks path, a map registered now or later, an open table, which
// Upgrade judges and fills key by key. key, unless nil, names the key each
// spelling stands for, so two spellings are one, and refuses with false a key
// the table does not take, which is unknown. The mark stays with the Config.
func (b *Builder) WithOpenTable(path string, key func(string) (string, bool)) *Builder {
	if b.open == nil {
		b.open = make(map[string]keyNames)
	}
	b.open[path] = key
	return b
}

// keyNames names the key a spelling of an open table's stands for, false for one
// the table does not take; nil takes each as spelled
type keyNames func(string) (string, bool)

// WithFileDiscovery has Build pick the file, whatever WithFile or WithStore
// named: the flag's value, taken out of the command line, else the variable's,
// each as WithFile of that path; else the first regular file of the search. None
// found leaves WithFile's or WithStore's. A flag without a value fails Build.
func (b *Builder) WithFileDiscovery(opts FileDiscoveryOptions) *Builder {
	opts.Extensions, opts.Paths = slices.Clone(opts.Extensions), slices.Clone(opts.Paths)
	b.discovery, b.discover = &opts, discover
	return b
}

// discover returns the path b's discovery picks, "" for none, and the arguments
// without its flag, which it takes out of flags when a flag set is the command line
func discover(b *Builder, args []string, flags *flagsRead) (path string, rest []string, err error) {
	opts := b.discovery
	if name := strings.TrimLeft(opts.CLIFlag, "-"); name != "" {
		place, given := "flag -"+name, false
		if b.flags != nil {
			if !b.flags.Defined(name) {
				return "", nil, wrapError(ErrNotConfigured, fmt.Errorf("WithFileDiscovery: the flag set defines no %s", nameText(place)))
			}
			path, given = flags.take(name)
		} else if place = "--" + name; opts.CLIFlag != place {
			return "", nil, wrapError(ErrNotConfigured, fmt.Errorf("WithFileDiscovery: the arguments hold no %s flag: name it %s, or parse a flag set for WithFlags", nameText(opts.CLIFlag), nameText(place)))
		} else {
			path, given, args = takeFlag(args, place)
		}
		if given && path == "" {
			return "", nil, &failure{kind: ErrTypeMismatch, origin: ErrCLIParse, err: fmt.Errorf("%s needs a value", nameText(place))}
		}
		if given {
			return path, args, nil
		}
	}
	if path, ok := lookupEnv(opts.EnvVar); ok {
		return path, args, nil
	}
	return opts.find(), args, nil
}

// WithValidator adds fn to the validators that judge every state before it is
// published, by Build and by each later change, in order; the first error refuses
// it and the prior state stays. Upgrade and Persist run them too, on a document
// over the defaults, beside any publication. fn may read the Config it belongs
// to, which holds the prior state, and must not change it: that waits for good.
func (b *Builder) WithValidator(fn ValidatorFunc) *Builder {
	if fn != nil {
		b.validators = append(b.validators, fn)
	}
	return b
}

// WithTypedValidator adds fn, a func(*T) error for WithTarget's *T, which runs
// before the other validators on a struct decoded from the state to publish, by
// Build and by each later change. WithValidator's rule on the Config holds for it.
func (b *Builder) WithTypedValidator(fn any) *Builder {
	if fn == nil {
		return b
	}
	t := reflect.TypeOf(fn)
	if t.Kind() != reflect.Func || t.NumIn() != 1 || t.NumOut() != 1 || t.Out(0) != reflect.TypeFor[error]() {
		b.err = wrapError(ErrTypeMismatch, fmt.Errorf("WithTypedValidator requires a function with signature func(*T) error"))
		return b
	}
	if v := reflect.ValueOf(fn); !v.IsNil() {
		b.typedValidators = append(b.typedValidators, v)
	}
	return b
}
