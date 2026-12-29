package config

import (
	"errors"
	"flag"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBuilder(t *testing.T) {
	t.Run("BasicBuilder", func(t *testing.T) {
		type Config struct {
			Host string `toml:"host"`
			Port int    `toml:"port"`
		}

		defaults := &Config{
			Host: "localhost",
			Port: 8080,
		}

		cfg, err := NewBuilder().
			WithDefaults(defaults).
			WithEnvPrefix("TEST_").
			Build()

		mustNoError(t, err)
		if got := cfg; got == nil {
			t.Errorf("got %v, want non-nil", got)
		}

		val, exists := cfg.Get("host")
		if !exists {
			t.Errorf("exists should be true")
		}
		checkEqual(t, val, "localhost")
	})

	t.Run("BuilderWithAllOptions", func(t *testing.T) {
		tmpDir := t.TempDir()
		configFile := filepath.Join(tmpDir, "test.toml")
		writeTestFile(t, configFile, []byte(`host = "filehost"`), 0644)

		type Config struct {
			Host string `toml:"hostname"`
			Port int    `toml:"port"`
		}

		defaults := &Config{
			Host: "defaulthost",
			Port: 3000,
		}

		envTransform := func(path string) string {
			return "CUSTOM_" + path
		}

		cfg, err := NewBuilder().
			WithDefaults(defaults).
			WithPrefix("server").
			WithEnvPrefix("APP_").
			WithFile(configFile).
			WithArgs([]string{"--server.hostname=clihost"}).
			WithSources(SourceCLI, SourceFile, SourceEnv, SourceDefault).
			WithEnvTransform(envTransform).
			WithEnvWhitelist("server.hostname").
			Build()

		mustNoError(t, err)

		val, _ := cfg.Get("server.hostname")
		checkEqual(t, val, "clihost")
	})

	t.Run("BuilderWithTarget", func(t *testing.T) {
		type Config struct {
			Database struct {
				Host string `toml:"host"`
				Port int    `toml:"port"`
			} `toml:"db"`
			Cache struct {
				TTL int `toml:"ttl"`
			} `toml:"cache"`
		}

		target := &Config{}
		target.Database.Host = "localhost"
		target.Database.Port = 5432
		target.Cache.TTL = 300

		cfg, err := NewBuilder().
			WithTarget(target).
			Build()

		mustNoError(t, err)

		paths := cfg.GetRegisteredPaths()
		if !paths["db.host"] {
			t.Errorf("paths[\"db.host\"] should be true")
		}
		if !paths["db.port"] {
			t.Errorf("paths[\"db.port\"] should be true")
		}
		if !paths["cache.ttl"] {
			t.Errorf("paths[\"cache.ttl\"] should be true")
		}

		result, err := cfg.AsStruct()
		mustNoError(t, err)
		checkEqual(t, result, target)
	})

	t.Run("BuilderErrorAccumulation", func(t *testing.T) {
		_, err := NewBuilder().
			WithSources(Source("xml")).
			WithDefaults(struct{}{}).
			Build()

		checkErrorContains(t, err, "invalid source")

		_, err = NewBuilder().
			WithTarget("not-a-pointer").
			Build()

		checkErrorContains(t, err, "requires non-nil pointer to struct")
	})

	t.Run("MustBuildPanic", func(t *testing.T) {
		{
			cfg := NewBuilder().
				WithDefaults(struct{ Port int }{Port: 8080}).
				MustBuild()
			if got := cfg; got == nil {
				t.Errorf("got %v, want non-nil", got)
			}
		}

		mustPanic(t, func() {
			NewBuilder().
				WithTarget("not-a-pointer").
				MustBuild()
		})
		// A validator's own error may match a missing file: there is no Config to return
		mustPanic(t, func() {
			NewBuilder().WithArgs(nil).WithValidator(func(*Config) error { return ErrConfigNotFound }).MustBuild()
		})
	})
}

// discoveryBuilder registers a name and a switch; planted writes a file that sets the name
func discoveryBuilder(args ...string) *Builder {
	return NewBuilder().WithArgs(args).WithDefaults(struct {
		Name  string `toml:"name"`
		Debug bool   `toml:"debug"`
	}{Name: "default"})
}

func planted(t *testing.T, name string, elem ...string) string {
	t.Helper()
	path := filepath.Join(elem...)
	mustNoError(t, os.MkdirAll(filepath.Dir(path), 0755))
	writeTestFile(t, path, []byte(`name = "`+name+`"`), 0644)
	return path
}

func loadedName(t *testing.T, cfg *Config, err error) string {
	t.Helper()
	mustNoError(t, err)
	name, _ := cfg.Get("name")
	return name.(string)
}

func TestDiscoveryReadsItsFlagAsLoadCLIDoes(t *testing.T) {
	dir := t.TempDir()
	one, two := planted(t, "one", dir, "one.toml"), planted(t, "two", dir, "two.toml")
	opts := FileDiscoveryOptions{CLIFlag: "--config"}

	// Whatever the order of the builder calls
	cfg, err := NewBuilder().WithFileDiscovery(opts).WithDefaults(struct {
		Name string `toml:"name"`
	}{}).WithArgs([]string{"--config", one}).Build()
	checkEqual(t, loadedName(t, cfg, err), "one")

	// The last repeat wins, a bare one before it included, and "--" ends the flags
	cfg, err = discoveryBuilder("--config", "--config="+one, "w", "--debug", "--config", two, "--", "--config", one).
		WithFileDiscovery(opts).Build()
	checkEqual(t, loadedName(t, cfg, err), "two")
	checkEqual(t, fmt.Sprint(cfg.Args()), fmt.Sprint([]string{"w", "--config", one}))
	if debug, _ := cfg.Get("debug"); debug != true || len(cfg.UnknownKeys(SourceCLI)) != 0 {
		t.Errorf("debug = %v, unknown keys %v: the flag is taken out and swallows no switch", debug, cfg.UnknownKeys(SourceCLI))
	}
}

func TestDiscoveryFlagWithoutAValueFailsBuild(t *testing.T) {
	for _, args := range [][]string{{"--config"}, {"--config", "--debug"}, {"--config="}, {"--config", "f", "--config"}} {
		cfg, err := discoveryBuilder(args...).WithFileDiscovery(FileDiscoveryOptions{CLIFlag: "--config"}).Build()
		if cfg != nil || !errors.Is(err, ErrCLIParse) || !errors.Is(err, ErrTypeMismatch) || err.Error() != "--config needs a value" {
			t.Errorf("%q: Config %v, error %v, want --config needs a value", args, cfg != nil, err)
		}
	}
}

func TestDiscoveryReadsItsFlagFromTheFlagSet(t *testing.T) {
	file := planted(t, "set", t.TempDir(), "c.toml")
	fs := flag.NewFlagSet("app", flag.ContinueOnError)
	fs.String("c", "", "")
	fs.Bool("debug", false, "")
	mustNoError(t, fs.Parse([]string{"-c", file, "-debug"}))

	// The arguments are not the command line then
	cfg, err := discoveryBuilder("--c", "elsewhere.toml").WithFlags(flagSet{fs}, nil).
		WithFileDiscovery(FileDiscoveryOptions{CLIFlag: "-c"}).Build()
	checkEqual(t, loadedName(t, cfg, err), "set")
	if debug, _ := cfg.Get("debug"); fmt.Sprint(debug) != "true" {
		t.Errorf("debug = %v: the other flags are bound as without discovery", debug)
	}

	// The arguments have no single-dash flag, and a flag set none it does not define
	_, err = discoveryBuilder("-c", file).WithFileDiscovery(FileDiscoveryOptions{CLIFlag: "-c"}).Build()
	if !errors.Is(err, ErrNotConfigured) {
		t.Errorf("a -c flag without a flag set: %v, want ErrNotConfigured", err)
	}
	_, err = discoveryBuilder().WithFlags(flagSet{fs}, nil).WithFileDiscovery(FileDiscoveryOptions{CLIFlag: "--cfg"}).Build()
	if !errors.Is(err, ErrNotConfigured) || err.Error() != "WithFileDiscovery: the flag set defines no flag -cfg" {
		t.Errorf("a flag the set does not define: %v", err)
	}

	empty := flag.NewFlagSet("app", flag.ContinueOnError)
	empty.String("c", "", "")
	mustNoError(t, empty.Parse([]string{"-c", ""}))
	_, err = discoveryBuilder().WithFlags(flagSet{empty}, nil).WithFileDiscovery(FileDiscoveryOptions{CLIFlag: "-c"}).Build()
	if !errors.Is(err, ErrCLIParse) || !errors.Is(err, ErrTypeMismatch) || err.Error() != "flag -c needs a value" {
		t.Errorf("an empty flag: %v", err)
	}
}

func TestDiscoveryNamedFileIsWithFileOfThatPath(t *testing.T) {
	dir := t.TempDir()
	fallback, found := planted(t, "fallback", dir, "fallback.toml"), planted(t, "found", dir, "search", "zzdisc.toml")
	missing := filepath.Join(dir, "typo.toml")
	opts := FileDiscoveryOptions{Name: "zzdisc", CLIFlag: "--config", EnvVar: "ZZDISC_CONFIG"}
	want := `config file "` + missing + `" not found`

	// Named and missing: not found by its path, not the search's file nor WithFile's
	opts.Paths = []string{filepath.Dir(found)}
	cfg, err := discoveryBuilder("--config", missing).WithFile(fallback).WithFileDiscovery(opts).Build()
	if cfg == nil || !errors.Is(err, ErrConfigNotFound) || err.Error() != want || cfg.Document() != nil {
		t.Errorf("a flag naming a missing file: %v, want %s", err, want)
	}
	t.Setenv("ZZDISC_CONFIG", missing)
	cfg, err = discoveryBuilder().WithFileDiscovery(opts).WithFile(fallback).Build()
	if cfg == nil || !errors.Is(err, ErrConfigNotFound) || err.Error() != want {
		t.Errorf("a variable naming a missing file: %v, want %s", err, want)
	}

	// The flag before the variable, the variable before the search, the search before WithFile
	cfg, err = discoveryBuilder("--config", fallback).WithFileDiscovery(opts).Build()
	checkEqual(t, loadedName(t, cfg, err), "fallback")
	t.Setenv("ZZDISC_CONFIG", "")
	cfg, err = discoveryBuilder().WithFile(fallback).WithFileDiscovery(opts).Build()
	checkEqual(t, loadedName(t, cfg, err), "found")
	opts.Paths = nil
	cfg, err = discoveryBuilder().WithFileDiscovery(opts).WithFile(fallback).Build()
	checkEqual(t, loadedName(t, cfg, err), "fallback")
}

// Discovery's variable is no unknown one under the prefix, at Build and at each later LoadEnv
func TestDiscoveryVariableIsNoUnknownVariable(t *testing.T) {
	t.Setenv("ZZDISC_CONFIG", planted(t, "named", t.TempDir(), "c.toml"))
	t.Setenv("ZZDISC_NAEM", "typo")
	cfg, err := discoveryBuilder().WithEnvPrefix("ZZDISC_").WithFileDiscovery(FileDiscoveryOptions{EnvVar: "ZZDISC_CONFIG"}).Build()
	checkEqual(t, loadedName(t, cfg, err), "named")
	checkEqual(t, fmt.Sprint(cfg.UnknownKeys(SourceEnv)), "[ZZDISC_NAEM]")
	mustNoError(t, cfg.LoadEnv("ZZDISC_"))
	checkEqual(t, fmt.Sprint(cfg.UnknownKeys(SourceEnv)), "[ZZDISC_NAEM]")
}

func TestBuilderWithTypedValidator(t *testing.T) {
	type Cfg struct {
		Port int `toml:"port"`
	}

	t.Run("WithoutTarget", func(t *testing.T) {
		ran := false
		_, err := NewBuilder().
			WithDefaults(&Cfg{Port: 8080}).
			WithTypedValidator(func(c *Cfg) error { ran = true; return nil }).
			Build()

		if !errors.Is(err, ErrNotConfigured) || ran {
			t.Fatalf("err = %v, ran %v: a typed validator has no struct to judge", err, ran)
		}
	})

	t.Run("MismatchedSignature", func(t *testing.T) {
		target := &Cfg{}
		validator := func(c *struct{ Name string }) error { // Different type
			return nil
		}

		_, err := NewBuilder().
			WithTarget(target).
			WithTypedValidator(validator).
			Build()

		if err == nil {
			t.Fatalf("expected an error")
		}
		checkErrorContains(t, err, "typed validator signature")
	})
}

// Build judges the file, the environment and the command line as one state, so
// values valid only together load; the same change made apart is refused after
func TestBuildJudgesTheSourcesTogether(t *testing.T) {
	type C struct {
		TLS  bool   `toml:"tls"`
		Cert string `toml:"cert"`
		Key  string `toml:"key"`
	}
	path := filepath.Join(t.TempDir(), "c.toml")
	writeTestFile(t, path, []byte("tls = true\n"), 0600)
	t.Setenv("ZZ_CERT", "c.pem")
	c, err := NewBuilder().WithTarget(&C{}).WithFile(path).WithEnvPrefix("ZZ_").WithArgs([]string{"--key=k.pem"}).
		WithTypedValidator(func(c *C) error {
			if c.TLS && (c.Cert == "" || c.Key == "") {
				return errors.New("tls needs a cert and a key")
			}
			return nil
		}).Build()
	mustNoError(t, err)
	if err := c.ResetSource(SourceEnv); !errors.Is(err, ErrValidation) {
		t.Fatalf("the file and the command line passed without the environment: %v", err)
	}
}

// Build reports a failing file alone, else the environment's and the command
// line's errors, a line each, else the first refusal of a required path, the
// typed validators and the validators, in that order, and a missing file only
// when nothing else failed, then with the Config
func TestBuildErrorOrder(t *testing.T) {
	type C struct {
		Port int64 `toml:"port" required:"true"`
	}
	dir := t.TempDir()
	bad, missing := filepath.Join(dir, "bad.toml"), filepath.Join(dir, "missing.toml")
	writeTestFile(t, bad, []byte(`port = "x"`), 0600)
	for _, tc := range []struct {
		file, env, arg string
		built          bool
		text           string
		matches        []error
	}{
		{bad, "x", "--port=y", false, `config file "` + bad + `": port, line 1: takes a whole number`, []error{ErrTypeMismatch}},
		{missing, "x", "--port=y", false, "ZZ_PORT: takes a whole number\n--port: takes a whole number", []error{ErrTypeMismatch, ErrEnvParse, ErrCLIParse}},
		{missing, "", "--port=y", false, "--port: takes a whole number", []error{ErrTypeMismatch, ErrCLIParse}},
		{missing, "", "", false, "missing required configuration: port", []error{ErrValidation}},
		{missing, "", "--port=80", false, "port 80 is below 1024", []error{ErrValidation}},
		{missing, "", "--port=1500", false, "port 1500 is below 2000", []error{ErrValidation}},
		{missing, "", "--port=8080", true, `config file "` + missing + `" not found`, []error{ErrConfigNotFound}},
	} {
		t.Setenv("ZZ_PORT", tc.env)
		// Each check refuses what the one before it refuses, so the words name the one that ran first
		c, err := NewBuilder().WithTarget(&C{}).WithFile(tc.file).WithEnvPrefix("ZZ_").WithArgs(strings.Fields(tc.arg)).
			WithValidator(func(c *Config) error {
				if port, _ := GetTyped[int64](c, "port"); port < 2000 {
					return fmt.Errorf("port %d is below 2000", port)
				}
				return nil
			}).
			WithTypedValidator(func(c *C) error {
				if c.Port < 1024 {
					return fmt.Errorf("port %d is below 1024", c.Port)
				}
				return nil
			}).Build()
		if fmt.Sprint(err) != tc.text || (c != nil) != tc.built {
			t.Errorf("%s %q %s: built %v, err = %v, want %q", filepath.Base(tc.file), tc.env, tc.arg, c != nil, err, tc.text)
		}
		for _, kind := range []error{ErrConfigNotFound, ErrTypeMismatch, ErrEnvParse, ErrCLIParse, ErrValidation} {
			if errors.Is(err, kind) != slices.Contains(tc.matches, kind) {
				t.Errorf("%v: errors.Is(_, %v) = %v", err, kind, errors.Is(err, kind))
			}
		}
	}
}

// A validator is given a Config of the state to publish, which answers Get,
// GetSource, SourceOf, UnknownKeys, Args and AsStruct for it, while the Config
// it belongs to holds the prior state; what a validator does to its candidate
// reaches neither that Config nor the next validator, which is given its own
func TestValidatorReadsTheCandidate(t *testing.T) {
	type C struct {
		Port int64 `toml:"port"`
	}
	var own *Config
	var saw string
	c, err := NewBuilder().WithTarget(&C{Port: 80}).WithEnvPrefix("QQ_").WithArgs(nil).
		WithValidator(func(candidate *Config) error {
			if own == nil {
				return nil // Build's own publication
			}
			port, _ := candidate.Get("port")
			set, _ := candidate.GetSource("port", SourceCLI)
			from, _ := candidate.SourceOf("port")
			snapshot, err := candidate.AsStruct()
			prior, _ := own.Get("port")
			priorFrom, _ := own.SourceOf("port")
			saw = fmt.Sprintf("%v %v %v %v %v %v %v over %v %v %v %v", port, set, from, candidate.UnknownKeys(SourceCLI),
				candidate.Args(), snapshot, err, prior, priorFrom, own.UnknownKeys(SourceCLI), own.Args())
			return candidate.Set("port", 1)
		}).
		WithValidator(func(candidate *Config) error {
			port, _ := candidate.Get("port")
			saw += fmt.Sprint(", then ", port)
			return nil
		}).Build()
	mustNoError(t, err)
	own = c
	mustNoError(t, c.LoadCLI([]string{"--port=9090", "--typo", "word"}))
	if port, _ := c.Get("port"); saw != "9090 9090 cli [typo] [word] &{9090} <nil> over 80 default [] [], then 9090" || port != "9090" {
		t.Fatalf("the validators saw %q, and port is %v", saw, port)
	}
}

// A validator's candidate answers Document and the file's unknown keys for the
// document to load, while the Config holds the one before; it follows no file,
// so it starts no watcher
func TestValidatorJudgesTheDocumentToLoad(t *testing.T) {
	type C struct {
		Port int64 `toml:"port"`
	}
	path := filepath.Join(t.TempDir(), "c.toml")
	writeTestFile(t, path, []byte("port = 1\n"), 0600)
	var own *Config
	var saw string
	c, err := NewBuilder().WithTarget(&C{}).WithEnvPrefix("QQ_").WithArgs(nil).WithFile(path).
		WithValidator(func(candidate *Config) error {
			if own != nil {
				candidate.AutoUpdate()
				saw = fmt.Sprintf("%q %v over %q %v, watched %v", candidate.Document(), candidate.UnknownKeys(SourceFile),
					own.Document(), own.UnknownKeys(SourceFile), candidate.IsWatching())
				candidate.StopAutoUpdate()
			}
			if port, _ := candidate.Get("port"); port == int64(3) {
				return errors.New("port: not 3")
			}
			return nil
		}).Build()
	mustNoError(t, err)
	own = c
	for _, step := range []struct{ text, saw, held string }{
		{"port = 2\nprot = 2\n", `"port = 2\nprot = 2\n" [prot] over "port = 1\n" [], watched false`, "port = 2\nprot = 2\n"},
		{"port = 3\n", `"port = 3\n" [] over "port = 2\nprot = 2\n" [prot], watched false`, "port = 2\nprot = 2\n"},
	} {
		writeTestFile(t, path, []byte(step.text), 0600)
		if err := c.LoadFile(path); saw != step.saw || string(c.Document()) != step.held {
			t.Errorf("%q: %v; the validator saw %s; the Config holds %q", step.text, err, saw, c.Document())
		}
	}
}

// WithStore loads the file source from a store, kept when it holds nothing yet,
// so a later load or a watcher finds its document, and kept not at all when the
// precedence reads no file. A store carries its own checks: beside
// WithSecurityOptions it is a Build error; no store, a nil FileStore too, is
// ErrNotConfigured wherever one is taken, and at Build unless a later one wins.
func TestBuildLoadsAStore(t *testing.T) {
	type C struct {
		Port int64 `toml:"port"`
	}
	path := filepath.Join(t.TempDir(), "c.toml")
	for name, store := range map[string]Store{"a store": &memStore{}, "a file's store": FileStore{Path: path}} {
		var target C
		c, err := NewBuilder().WithTarget(&target).WithEnvPrefix("QQ_").WithArgs(nil).WithFile("other.toml").WithStore(store).Build()
		if c == nil || !errors.Is(err, ErrConfigNotFound) {
			t.Fatalf("%s holding nothing: %v", name, err)
		}
		_, watched := store.(FileStore)
		ch := c.WatchWithOptions(WatchOptions{PollInterval: time.Hour})
		if watching := c.IsWatching(); watching != watched {
			t.Errorf("%s: watched %v", name, watching)
		}
		mustNoError(t, store.Store([]byte("port = 9\n")))
		if watched {
			if events := polled(c, c.watcher, ch); !slices.Equal(events, []string{"port"}) {
				t.Errorf("%s: the watcher sent %q", name, events)
			}
			c.StopAutoUpdate()
		}
		built, err := NewBuilder().WithTarget(&target).WithEnvPrefix("QQ_").WithArgs(nil).WithStore(store).Build()
		mustNoError(t, err)
		if string(built.Document()) != "port = 9\n" || target.Port != 9 {
			t.Errorf("%s: built %+v of %q", name, target, built.Document())
		}
	}
	writeTestFile(t, path, []byte("port = 9\nzz = 1\n"), 0600)
	c, err := NewBuilder().WithTarget(&C{}).WithFile(path).WithSources(SourceEnv).WithStrictKeys().WithArgs(nil).Build()
	if mustNoError(t, err); !closed(c.WatchWithOptions(WatchOptions{PollInterval: time.Hour})) || c.Document() != nil {
		t.Errorf("a file the precedence leaves out: watched, document %q", c.Document())
	}
	var none *FileStore
	for name, b := range map[string]*Builder{
		"the store first": NewBuilder().WithStore(&memStore{}).WithSecurityOptions(SecurityOptions{}),
		"the store last":  NewBuilder().WithSecurityOptions(SecurityOptions{}).WithStore(&memStore{}),
		"no store":        NewBuilder().WithStore(nil),
		"no store unread": NewBuilder().WithStore(nil).WithSources(SourceEnv),
		"a nil FileStore": NewBuilder().WithStore(none),
	} {
		if c, err := b.WithTarget(&C{}).WithArgs(nil).Build(); c != nil || !errors.Is(err, ErrNotConfigured) {
			t.Errorf("%s: built %v, err = %v", name, c != nil, err)
		}
	}
	if _, err := NewBuilder().WithStore(nil).WithFile(path).WithTarget(&C{}).WithArgs(nil).Build(); err != nil {
		t.Errorf("no store, then a file: %v", err)
	}
	_, upgraded := c.LoadUpgraded(none)
	_, written := c.WriteUpgrade(none)
	for name, err := range map[string]error{"LoadStore": c.LoadStore(none), "LoadUpgraded": upgraded, "WriteUpgrade": written, "Persist": c.Persist(none)} {
		if !errors.Is(err, ErrNotConfigured) {
			t.Errorf("%s of a nil FileStore: %v", name, err)
		}
	}
}

// Build takes a parsed flag set in place of the arguments, in its one
// publication: a required path a flag gives passes, the validators judge a
// flag's value beside the file's, and a refused one names its flag
func TestBuildBindsFlagsInItsOnePublication(t *testing.T) {
	type C struct {
		Port int64  `toml:"port" required:"true"`
		TLS  bool   `toml:"tls"`
		Cert string `toml:"cert"`
	}
	path := filepath.Join(t.TempDir(), "c.toml")
	writeTestFile(t, path, []byte("tls = true\n"), 0600)
	build := func(args ...string) (*Config, C, error) {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		fs.String("p", "", "")
		fs.String("cert", "", "")
		fs.Bool("v", false, "")
		mustNoError(t, fs.Parse(args))
		var target C
		c, err := NewBuilder().WithTarget(&target).WithFile(path).WithArgs([]string{"--port=1"}).
			WithFlags(flagSet{fs}, map[string]string{"p": "port"}).
			WithTypedValidator(func(c *C) error {
				if c.TLS && c.Cert == "" {
					return errors.New("tls needs a cert")
				}
				return nil
			}).Build()
		return c, target, err
	}
	c, target, err := build("-p", "9090", "-cert=c.pem", "-v", "word")
	mustNoError(t, err)
	if target != (C{9090, true, "c.pem"}) || !slices.Equal(c.Args(), []string{"word"}) {
		t.Fatalf("built %+v, words %q", target, c.Args())
	}
	for _, tc := range []struct {
		args []string
		kind error
		text string
	}{
		{[]string{"-p", "9090"}, ErrValidation, "tls needs a cert"},
		{[]string{"-cert=c.pem"}, ErrValidation, "missing required configuration: port"},
		{[]string{"-p", "x"}, ErrCLIParse, "flag -p: takes a whole number"},
	} {
		if c, _, err := build(tc.args...); c != nil || !errors.Is(err, tc.kind) || fmt.Sprint(err) != tc.text {
			t.Errorf("%q: built %v, err = %v, want %q", tc.args, c != nil, err, tc.text)
		}
	}
}

// A validator may read the Config it belongs to while a change waits on it: no
// lock a read needs is held across the validators, on a Set or on a reload
func TestValidatorMayReadItsOwnConfig(t *testing.T) {
	type C struct {
		Value int64 `toml:"value"`
	}
	path := filepath.Join(t.TempDir(), "c.toml")
	writeTestFile(t, path, []byte("value = 1\n"), 0600)
	var own *Config
	read := func() error {
		if own != nil {
			var into C
			_, _ = own.Get("value")
			_, _ = own.AsStruct()
			_, _, _ = own.Scan(&into), own.Validate(), own.Clone()
			_, _ = own.IsWatching(), own.WatcherCount()
		}
		return nil
	}
	c, err := NewBuilder().WithTarget(&C{}).WithFile(path).WithEnvPrefix("QQ_").WithArgs(nil).
		WithTypedValidator(func(*C) error { return read() }).
		WithValidator(func(*Config) error { return read() }).Build()
	mustNoError(t, err)
	own = c
	w := manualWatcher(t, c, path)
	writeTestFile(t, path, []byte("value = 3\n"), 0600)
	done := make(chan error, 1)
	go func() {
		err := c.Set("value", 2)
		w.checkAndReload(c)
		done <- err
	}()
	select {
	case err := <-done:
		mustNoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("a validator reading its own Config hung the change")
	}
	if value, _ := c.GetSource("value", SourceFile); value != int64(3) {
		t.Fatalf("the reload did not publish: value = %v", value)
	}
}

// A builder makes one Config: a second Build would register what the first
// loaded as its defaults
func TestBuilderBuildsOnce(t *testing.T) {
	type C struct {
		Port int64 `toml:"port"`
	}
	b := NewBuilder().WithTarget(&C{Port: 1}).WithEnvPrefix("QQ_").WithArgs([]string{"--port=9"})
	first, err := b.Build()
	mustNoError(t, err)
	if second, err := b.Build(); second != nil || !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("a second Build gave %v, %v", second, err)
	}
	if port, _ := first.GetSource("port", SourceDefault); port != int64(1) {
		t.Fatalf("default = %v", port)
	}
}

// Build writes the settings into the target once the state passed: a field that
// is no setting stays as the caller set it, and a refused Build leaves the
// target whole, whatever a validator wrote through its pointer
func TestBuildFillsTheTargetInPlace(t *testing.T) {
	type Sub struct {
		Level string `toml:"level"`
		Label string `toml:"-"`
	}
	type C struct {
		Port    int64  `toml:"port"`
		Version string `toml:"-"`
		Sub     Sub    `toml:"sub"`
		Ptr     *Sub   `toml:"ptr"`
		started time.Time
	}
	fresh := func() C {
		return C{Port: 80, Version: "1.2.3", Sub: Sub{"info", "keep"}, Ptr: &Sub{"warn", "kept"}, started: time.Unix(1, 0)}
	}
	args := []string{"--port=9090", "--sub.level=debug", "--ptr.level=error"}
	target, want := fresh(), fresh()
	want.Port, want.Sub.Level, want.Ptr.Level = 9090, "debug", "error"
	_, err := NewBuilder().WithTarget(&target).WithEnvPrefix("QQ_").WithArgs(args).Build()
	mustNoError(t, err)
	checkEqual(t, target, want)

	target = fresh()
	_, err = NewBuilder().WithTarget(&target).WithEnvPrefix("QQ_").WithArgs(args).
		WithTypedValidator(func(c *C) error { c.Version = "scribbled"; return errors.New("refused") }).Build()
	if !errors.Is(err, ErrValidation) {
		t.Fatalf("err = %v", err)
	}
	checkEqual(t, target, fresh())
}

// filledTable and filledSettings stand for a target in the test of the structs
// a publication fills: lists, tables and single values, by value and behind
// pointers, a table filled into what it held, one read as written, and tables
// of paths by value and behind a pointer
type filledTable struct {
	Names []string       `toml:"names"`
	Pair  [2]int         `toml:"pair"`
	Limit map[string]int `toml:"limit"`
	At    time.Time      `toml:"at"`
	Wait  time.Duration  `toml:"wait"`
	N     int            `toml:"n"`
}

type filledSettings struct {
	Names []string          `toml:"names"`
	Tags  []string          `toml:"tags"`
	One   []string          `toml:"one" single:"true"`
	Over  map[string]string `toml:"over" overlay:"true"`
	Lists map[string][]int  `toml:"lists"`
	Hosts []filledTable     `toml:"hosts"`
	Ptr   *[]string         `toml:"ptr"`
	Deep  **filledTable     `toml:"deep"`
	Any   any               `toml:"any"`
	Raw   []any             `toml:"raw"`
	Shut  []filledShut      `toml:"shut"`
	Sub   filledTable       `toml:"sub"`
	Last  []string          `toml:"last"`
	Far   *filledTable      `toml:"far"`
	Keep  string            `toml:"-"`
}

// filledShut holds what no setting is: no copy carries it, so no value is one
type filledShut struct{ n int }

func newFilledSettings() *filledSettings {
	deep, ptr := &filledTable{Names: []string{"deep"}, N: 7}, []string{"p"}
	return &filledSettings{
		Tags: []string{"t"}, One: []string{"o"}, Over: map[string]string{"a": "A", "b": "B"}, Lists: map[string][]int{"l": {1}},
		Hosts: []filledTable{{N: 1}}, Ptr: &ptr, Deep: &deep, Any: []string{"any"}, Raw: []any{},
		Sub: filledTable{Names: []string{"s"}, Limit: map[string]int{"m": 1}, Wait: time.Second, N: 2},
		Far: &filledTable{Names: []string{"f"}, N: 3}, Keep: "kept",
	}
}

// The struct a publication fills, Build's target and a typed validator's, takes
// the values admission converted. Under random sources in every precedence it
// holds what a Scan of the state reads and shares nothing with the state or the
// other struct; a value admitted that the fill refuses is refused in a Scan's words.
func TestAFilledStructIsAScanOfTheState(t *testing.T) {
	nested := func(levels int) string { return strings.Repeat("[", levels) + `"x"` + strings.Repeat("]", levels) }
	// Each key's values as a file writes them, a variable's and an argument's,
	// and those some source refuses, or the fill does (64 levels), drawn seldom
	file := map[string][]string{
		"names": {`["top"]`}, "tags": {`["a", "b"]`, `[]`}, "one": {`"solo"`, `["p", "q"]`}, "over": {`{ b = "file", c = "C" }`},
		"lists": {`{ k = [1, 2], e = [] }`, `{}`}, "hosts": {`[{ names = ["h"], n = 4, wait = "2s" }, { pair = [5, 6] }]`, `[]`},
		"shut": {`[]`}, "last": {`["l"]`, `[]`}, "ptr": {`["z"]`}, "deep": {`{ wait = "1s" }`}, "any": {`["v", "w"]`},
		"raw": {nested(1), nested(63), `[1, "x", { k = [2] }]`}, "sub.names": {`["n"]`, `[]`}, "sub.pair": {`[7, 8]`}, "sub.limit": {`{ x = 9 }`},
		"sub.at": {`"2024-01-02T03:04:05Z"`}, "sub.wait": {`"3s"`}, "sub.n": {`11`}, "far.names": {`["far"]`}, "far.limit": {`{ y = 2 }`}, "far.n": {`12`},
	}
	refused := map[string][]string{
		"tags": {`"one"`}, "hosts": {`[{ n = 1, zz = ` + nested(64) + ` }]`}, "shut": {`[{}]`}, "any": {`[1, 2]`},
		"raw": {nested(64), nested(65)}, "sub.pair": {`[7]`}, "sub.wait": {`3`},
	}
	env := map[string][]string{"TAGS": {"e1,e2"}, "ONE": {"lone"}, "PTR": {"ep"}, "SUB_NAMES": {"x,y"}, "SUB_N": {"5", "5", "5", "five"}, "SUB_PAIR": {"1,2"}, "FAR_NAMES": {"ef"}}
	args := [][]string{{"--tags=c1,c2"}, {"--sub.wait=4s"}, {"--far.n", "13"}, {"--sub.names=cn"}, {"--ptr=cp"}, {"--lists=text"}}
	keys, vars := slices.Sorted(maps.Keys(file)), slices.Sorted(maps.Keys(env))
	text := func(err error) string {
		if err == nil {
			return ""
		}
		return err.Error()
	}
	built, loaded := 0, 0 // the seeds whose Build, and whose later load, no source refused
	for seed := range uint64(400) {
		r := rand.New(rand.NewPCG(seed, 21))
		// Every other Config holds its paths under a prefix
		prefix, under, upper := "", "", ""
		if seed%2 == 1 {
			prefix, under, upper = "app", "app.", "APP_"
		}
		var doc, tables strings.Builder
		for _, key := range keys {
			value := file[key][r.IntN(len(file[key]))]
			if bad := refused[key]; len(bad) > 0 && r.IntN(12) == 0 {
				value = bad[r.IntN(len(bad))]
			}
			if _, _, inTable := strings.Cut(under+key, "."); r.IntN(3) > 0 && !inTable {
				fmt.Fprintf(&doc, "%s = %s\n", key, value)
			} else if r.IntN(3) > 0 && inTable {
				fmt.Fprintf(&tables, "%s%s = %s\n", under, key, value)
			}
		}
		doc.WriteString(tables.String())
		for _, name := range vars {
			t.Setenv("ZZF_APP_"+name, "")
			if t.Setenv("ZZF_"+name, ""); r.IntN(4) == 0 {
				t.Setenv("ZZF_"+upper+name, env[name][r.IntN(len(env[name]))])
			}
		}
		var line []string
		for i, arg := range args {
			if r.IntN(5) == 0 && (i < len(args)-1 || r.IntN(4) == 0) { // the last is refused: a table has no text
				line = append(append(line, "--"+under+arg[0][2:]), arg[1:]...)
			}
		}
		order := []Source{SourceFile, SourceEnv, SourceCLI}
		r.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
		if seed%7 == 0 { // one in seven ranks no file: Build reads none, and one loaded later applies nowhere
			order = slices.DeleteFunc(order, func(source Source) bool { return source == SourceFile })
		}
		build := func() *Builder {
			return NewBuilder().WithPrefix(prefix).WithStore(holding(doc.String())).WithEnvPrefix("ZZF_").WithArgs(line).WithSources(order...)
		}
		// What a Scan of the same state reads, into the target's values and into none
		want, bare := newFilledSettings(), new(filledSettings)
		plain, err := build().WithDefaults(newFilledSettings()).Build()
		if err == nil {
			err = plain.Scan(want, prefix)
			_ = plain.Scan(bare, prefix)
		}
		wanted := text(err)

		target := newFilledSettings()
		_, err = build().WithTarget(target).Build()
		if text(err) != wanted || err == nil && !reflect.DeepEqual(target, want) {
			t.Fatalf("seed %d, %v, %q\n%s\nthe target is %+v, %v\na Scan reads  %+v, %s", seed, order, line, doc.String(), target, err, want, wanted)
		}

		// With a typed validator, which keeps what it was given and writes all over it
		var seen any
		judged := newFilledSettings()
		c, err := build().WithTarget(judged).WithTypedValidator(func(s *filledSettings) error {
			seen, _ = copyValue(s)
			scribble(reflect.ValueOf(s))
			return nil
		}).Build()
		if text(err) != wanted || err == nil && !reflect.DeepEqual(judged, want) {
			t.Fatalf("seed %d, %v, %q\n%s\nbeside a typed validator the target is %+v, %v\na Scan reads %+v, %s", seed, order, line, doc.String(), judged, err, want, wanted)
		}
		if err != nil {
			continue
		}
		built++
		checkEqual(t, seen, any(bare), fmt.Sprintf("seed %d: the typed validator's struct", seed))
		// The state holds nothing of either struct: written all over, they change no read
		scribble(reflect.ValueOf(judged))
		after, again := newFilledSettings(), newFilledSettings()
		mustNoError(t, c.Scan(after, prefix))
		checkEqual(t, after, want, fmt.Sprintf("seed %d: a Scan after the target was written over", seed))
		// A load fills the typed validator's struct alone, with the values themselves,
		// beside a path that is no field of it and one of another type than its field
		later := "zz = [\"z\"]\n" + doc.String()
		mustNoError(t, plain.Register("zz", []string{}))
		mustNoError(t, c.Register("zz", []string{}))
		if retyped := plain.Register(under+"raw", []string{}); (retyped == nil) != (c.Register(under+"raw", []string{}) == nil) {
			t.Fatalf("seed %d: raw registered again beside a typed validator, and without one %v", seed, retyped)
		}
		reread, alone := newFilledSettings(), new(filledSettings)
		if err = plain.LoadStore(holding(later)); err == nil {
			mustNoError(t, plain.Scan(reread, prefix))
			mustNoError(t, plain.Scan(alone, prefix))
		}
		if failed := c.LoadStore(holding(later)); text(failed) != text(err) {
			t.Fatalf("seed %d: the load of\n%s\nbeside a typed validator: %v, want %v", seed, later, failed, err)
		} else if failed != nil {
			continue
		}
		loaded++
		mustNoError(t, c.Scan(again, prefix))
		checkEqual(t, seen, any(alone), fmt.Sprintf("seed %d: the typed validator's struct at a load", seed))
		checkEqual(t, again, reread, fmt.Sprintf("seed %d: a Scan after the load", seed))
	}
	if built < 200 || loaded < 150 {
		t.Errorf("%d of the seeds built and %d loaded after: the sources refuse too much to tell", built, loaded)
	}
}

// scribble writes over everything v reaches: each text, number, list and table
func scribble(v reflect.Value) {
	if v.Type() == reflect.TypeFor[time.Time]() {
		return
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			scribble(v.Elem())
		}
	case reflect.Struct:
		for i := range v.NumField() {
			scribble(v.Field(i))
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			scribble(v.Index(i))
		}
	case reflect.Map:
		if v.IsNil() {
			return
		}
		for _, key := range v.MapKeys() {
			scribble(v.MapIndex(key))
			if elem := reflect.New(v.Type().Elem()).Elem(); elem.Kind() == reflect.String || elem.CanInt() {
				v.SetMapIndex(key, elem)
			}
		}
		if v.Type().Key().Kind() == reflect.String {
			v.SetMapIndex(reflect.ValueOf("scribbled").Convert(v.Type().Key()), reflect.New(v.Type().Elem()).Elem())
		}
	case reflect.String:
		if v.CanSet() {
			v.SetString("scribbled")
		}
	case reflect.Int, reflect.Int64:
		if v.CanSet() {
			v.SetInt(-1)
		}
	}
}
