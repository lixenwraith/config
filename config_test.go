package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// Every way to give a precedence completes it: SourceRuntime goes first and
// SourceDefault last when the list lacks them, options that name none take the
// default one, and a source that is none is refused
func TestPrecedenceHoldsRuntimeFirstAndDefaultLast(t *testing.T) {
	standard := []Source{SourceRuntime, SourceCLI, SourceEnv, SourceFile, SourceDefault}
	for _, tc := range []struct{ given, want []Source }{
		{[]Source{SourceFile, SourceEnv}, []Source{SourceRuntime, SourceFile, SourceEnv, SourceDefault}},
		{[]Source{SourceDefault, SourceCLI}, []Source{SourceRuntime, SourceDefault, SourceCLI}},
		{[]Source{SourceCLI, SourceRuntime, SourceDefault, SourceFile}, []Source{SourceCLI, SourceRuntime, SourceDefault, SourceFile}},
	} {
		set, ordered := New(), New()
		mustNoError(t, set.SetLoadOptions(LoadOptions{Sources: tc.given}))
		mustNoError(t, ordered.SetPrecedence(tc.given...))
		built, err := NewBuilder().WithSources(tc.given...).WithArgs(nil).Build()
		mustNoError(t, err)
		for name, c := range map[string]*Config{
			"NewWithOptions": NewWithOptions(LoadOptions{Sources: tc.given}), "SetLoadOptions": set, "SetPrecedence": ordered, "WithSources": built,
		} {
			checkEqual(t, c.GetPrecedence(), tc.want, name)
		}
	}
	c := New()
	checkEqual(t, c.GetPrecedence(), standard)
	mustNoError(t, c.SetPrecedence())
	checkEqual(t, c.GetPrecedence(), []Source{SourceRuntime, SourceDefault})
	mustNoError(t, c.SetLoadOptions(LoadOptions{}))
	checkEqual(t, c.GetPrecedence(), standard)

	bogus := []Source{SourceFile, "bogus"}
	_, built := NewBuilder().WithSources(bogus...).WithArgs(nil).Build()
	_, quick := QuickCustom(&struct{}{}, LoadOptions{Sources: bogus}, "")
	for name, err := range map[string]error{
		"SetPrecedence": c.SetPrecedence(bogus...), "SetLoadOptions": c.SetLoadOptions(LoadOptions{Sources: bogus}), "WithSources": built, "QuickCustom": quick,
	} {
		if !errors.Is(err, ErrTypeMismatch) || err.Error() != `invalid source "bogus"` {
			t.Errorf("%s: %v", name, err)
		}
	}
	checkEqual(t, c.GetPrecedence(), standard)
	mustPanic(t, func() { NewWithOptions(LoadOptions{Sources: bogus}) })
}

func TestPathRegistration(t *testing.T) {
	tests := []struct {
		name        string
		path        string
		defaultVal  any
		expectError bool
		errorMsg    string
	}{
		{"ValidSimplePath", "port", 8080, false, ""},
		{"ValidNestedPath", "server.host.name", "localhost", false, ""},
		{"EmptyPath", "", nil, true, "path cannot be empty"},
		{"InvalidCharacter", "server.port!", 8080, true, "invalid path segment"},
		{"InvalidDot", "server..port", 8080, true, "invalid path segment"},
		{"LeadingDot", ".server.port", 8080, true, "invalid path segment"},
		{"TrailingDot", "server.port.", 8080, true, "invalid path segment"},
		{"ValidUnderscore", "server_config.max_connections", 100, false, ""},
		{"ValidDash", "feature-flags.enable-debug", false, false, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := New()
			err := cfg.Register(tt.path, tt.defaultVal)
			if tt.expectError {
				checkErrorContains(t, err, tt.errorMsg)
			} else {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				}
				val, exists := cfg.Get(tt.path)
				if !exists {
					t.Errorf("exists should be true")
				}
				checkEqual(t, val, tt.defaultVal)
			}
		})
	}
}

func TestComplexStructRegistration(t *testing.T) {
	type DatabaseConfig struct {
		Host        string        `toml:"host" json:"db_host" yaml:"dbHost"`
		Port        int           `toml:"port" json:"db_port" yaml:"dbPort"`
		MaxConns    int           `toml:"max_connections"`
		Timeout     time.Duration `toml:"timeout"`
		EnableDebug bool          `toml:"debug" env:"DB_DEBUG"`
	}

	type ServerConfig struct {
		Name     string         `toml:"name" json:"name"`
		Database DatabaseConfig `toml:"db" json:"db"`
		Tags     []string       `toml:"tags" json:"tags"`
		Metadata map[string]any `toml:"metadata" json:"metadata"`
	}

	defaultConfig := &ServerConfig{
		Name: "test-server",
		Database: DatabaseConfig{
			Host:        "localhost",
			Port:        5432,
			MaxConns:    100,
			Timeout:     30 * time.Second,
			EnableDebug: false,
		},
		Tags:     []string{"test", "development"},
		Metadata: map[string]any{"version": "1.0"},
	}

	t.Run("TOMLTags", func(t *testing.T) {
		cfg := New()
		err := cfg.RegisterStruct("", defaultConfig)
		mustNoError(t, err)

		paths := cfg.GetRegisteredPaths("")
		if !paths["name"] {
			t.Errorf("paths[\"name\"] should be true")
		}
		if !paths["db.host"] {
			t.Errorf("paths[\"db.host\"] should be true")
		}
		if !paths["db.port"] {
			t.Errorf("paths[\"db.port\"] should be true")
		}
		if !paths["db.max_connections"] {
			t.Errorf("paths[\"db.max_connections\"] should be true")
		}
		if !paths["db.timeout"] {
			t.Errorf("paths[\"db.timeout\"] should be true")
		}
		if !paths["db.debug"] {
			t.Errorf("paths[\"db.debug\"] should be true")
		}
		if !paths["tags"] {
			t.Errorf("paths[\"tags\"] should be true")
		}
		if !paths["metadata"] {
			t.Errorf("paths[\"metadata\"] should be true")
		}

		val, _ := cfg.Get("db.timeout")
		checkEqual(t, val, 30*time.Second)
	})

	t.Run("WithPrefix", func(t *testing.T) {
		cfg := New()
		err := cfg.RegisterStruct("server", defaultConfig)
		mustNoError(t, err)

		paths := cfg.GetRegisteredPaths("server.")
		if !paths["server.name"] {
			t.Errorf("paths[\"server.name\"] should be true")
		}
		if !paths["server.db.host"] {
			t.Errorf("paths[\"server.db.host\"] should be true")
		}
	})
}

func TestSourcePrecedence(t *testing.T) {
	cfg := New()
	cfg.Register("test.value", "default")

	cfg.SetSource(SourceFile, "test.value", "from-file")
	cfg.SetSource(SourceEnv, "test.value", "from-env")
	cfg.SetSource(SourceCLI, "test.value", "from-cli")

	val, _ := cfg.Get("test.value")
	checkEqual(t, val, "from-cli")

	mustNoError(t, cfg.ResetSource(SourceCLI))
	val, _ = cfg.Get("test.value")
	checkEqual(t, val, "from-env")

	mustNoError(t, cfg.SetLoadOptions(LoadOptions{
		Sources: []Source{SourceFile, SourceEnv, SourceCLI, SourceDefault},
	}))
	val, _ = cfg.Get("test.value")
	checkEqual(t, val, "from-file")

	sources := cfg.GetSources("test.value")
	checkEqual(t, sources[SourceFile], "from-file")
	checkEqual(t, sources[SourceEnv], "from-env")
}

// Set writes the runtime source, which by default outranks the command line and
// which no load replaces
func TestSetWritesTheRuntimeSource(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.toml")
	writeTestFile(t, path, []byte("port = 4\n"), 0600)
	t.Setenv("ZZ_PORT", "5")
	c := New()
	mustNoError(t, c.Register("port", int64(80)))
	mustNoError(t, c.LoadCLI([]string{"--port=1"}))
	mustNoError(t, c.Set("port", 2))
	for name, load := range map[string]func() error{
		"LoadCLI":  func() error { return c.LoadCLI([]string{"--port=3"}) },
		"LoadEnv":  func() error { return c.LoadEnv("ZZ_") },
		"LoadFile": func() error { return c.LoadFile(path) },
	} {
		mustNoError(t, load())
		value, _ := c.Get("port")
		held, _ := c.GetSource("port", SourceRuntime)
		if value != 2 || held != 2 {
			t.Errorf("after %s: port = %v, the runtime source holds %v", name, value, held)
		}
	}
	checkEqual(t, c.GetSources("port"), map[Source]any{SourceRuntime: 2, SourceCLI: "3", SourceEnv: "5", SourceFile: int64(4)})
}

// SetAll joins its values to a source in one publication: a pair that passes
// only together is set where either alone is refused, and one refused value
// leaves the others unset
func TestSetAllAdmitsAllOrNone(t *testing.T) {
	type C struct {
		Slowest int64 `toml:"slowest"`
		Fastest int64 `toml:"fastest"`
	}
	c, err := NewBuilder().WithTarget(&C{7, 27}).WithArgs(nil).WithTypedValidator(func(c *C) error {
		if c.Slowest > c.Fastest {
			return errors.New("slowest is above fastest")
		}
		return nil
	}).Build()
	mustNoError(t, err)
	if err := c.Set("slowest", 28); !errors.Is(err, ErrValidation) {
		t.Fatalf("slowest alone passed its partner: %v", err)
	}
	mustNoError(t, c.SetAll(SourceRuntime, map[string]any{"slowest": 28, "fastest": 28}))
	for name, tc := range map[string]struct {
		values map[string]any
		kind   error
	}{
		"a value its type refuses":     {map[string]any{"fastest": 30, "slowest": "x"}, ErrTypeMismatch},
		"a path not registered":        {map[string]any{"fastest": 30, "slowst": 2}, ErrPathNotRegistered},
		"a pair the validator refuses": {map[string]any{"fastest": 29, "slowest": 30}, ErrValidation},
	} {
		err := c.SetAll(SourceRuntime, tc.values)
		if got, _ := c.AsStruct(); !errors.Is(err, tc.kind) || *got.(*C) != (C{28, 28}) {
			t.Errorf("%s: %v, leaving %+v", name, err, got)
		}
	}
	// The values join what the source holds, whichever source it is
	mustNoError(t, c.SetAll(SourceFile, map[string]any{"slowest": int64(1)}))
	mustNoError(t, c.SetAll(SourceFile, map[string]any{"fastest": int64(2)}))
	var file C
	if err := c.ScanSource(SourceFile, &file); err != nil || file != (C{1, 2}) {
		t.Errorf("the file source holds %+v, %v", file, err)
	}
	if err := c.SetAll("bogus", nil); !errors.Is(err, ErrTypeMismatch) {
		t.Errorf("a source that is none: %v", err)
	}
}

// A nil value takes a source's value away, by Set, SetSource and SetAll alike:
// GetSource then reports none and the next source in precedence supplies the path
func TestNilTakesASourcesValueAway(t *testing.T) {
	c := New()
	mustNoError(t, c.Register("a", "default"))
	mustNoError(t, c.Register("b", "default"))
	sources := []Source{SourceRuntime, SourceCLI, SourceEnv, SourceFile}
	for _, source := range sources {
		mustNoError(t, c.SetAll(source, map[string]any{"a": string(source), "b": string(source)}))
	}
	mustNoError(t, c.Set("a", nil))
	mustNoError(t, c.SetSource(SourceCLI, "a", nil))
	mustNoError(t, c.SetAll(SourceEnv, map[string]any{"a": nil, "b": "kept"}))
	mustNoError(t, c.Set("a", nil)) // none held: nothing to take
	for _, source := range sources[:3] {
		if value, held := c.GetSource("a", source); held || value != nil {
			t.Errorf("%s still holds %v", source, value)
		}
	}
	a, _ := c.Get("a")
	from, _ := c.SourceOf("a")
	if a != "file" || from != SourceFile || len(c.GetSources("a")) != 1 {
		t.Errorf("a = %v from %s, held by %v", a, from, c.GetSources("a"))
	}
	checkEqual(t, c.GetSources("b"), map[Source]any{SourceRuntime: "runtime", SourceCLI: "cli", SourceEnv: "kept", SourceFile: "file"})
	if err := c.Set("nope", nil); !errors.Is(err, ErrPathNotRegistered) {
		t.Errorf("a path not registered: %v", err)
	}
	// A default is never taken away: nil makes it its type's zero
	mustNoError(t, c.SetSource(SourceDefault, "b", nil))
	if value, held := c.GetSource("b", SourceDefault); value != "" || !held {
		t.Errorf("the default is %#v, held %v", value, held)
	}
}

// SourceOf names the source that supplies a path's effective value: the first
// in precedence that holds one, else the default
func TestSourceOfNamesTheSupplier(t *testing.T) {
	c := New()
	mustNoError(t, c.Register("v", ""))
	for _, source := range []Source{SourceDefault, SourceFile, SourceEnv, SourceCLI, SourceRuntime} {
		mustNoError(t, c.SetSource(source, "v", string(source)))
		if from, registered := c.SourceOf("v"); from != source || !registered {
			t.Errorf("after a value in %s: supplied by %s, registered %v", source, from, registered)
		}
	}
	mustNoError(t, c.SetPrecedence(SourceEnv, SourceRuntime))
	first, _ := c.SourceOf("v")
	mustNoError(t, c.ResetSource(SourceEnv))
	next, _ := c.SourceOf("v")
	if _, registered := c.SourceOf("nope"); first != SourceEnv || next != SourceRuntime || registered {
		t.Errorf("supplied by %s, then %s; a path not registered: %v", first, next, registered)
	}
}

func TestSetPrecedence(t *testing.T) {
	t.Run("BasicPrecedenceSwitch", func(t *testing.T) {
		cfg := New()
		cfg.Register("test.value", "default")

		cfg.SetSource(SourceFile, "test.value", "from-file")
		cfg.SetSource(SourceEnv, "test.value", "from-env")
		cfg.SetSource(SourceCLI, "test.value", "from-cli")

		val, _ := cfg.Get("test.value")
		checkEqual(t, val, "from-cli")

		err := cfg.SetPrecedence(SourceFile, SourceCLI, SourceEnv, SourceDefault)
		mustNoError(t, err)

		val, _ = cfg.Get("test.value")
		checkEqual(t, val, "from-file")

		precedence := cfg.GetPrecedence()
		checkEqual(t, precedence, []Source{SourceRuntime, SourceFile, SourceCLI, SourceEnv, SourceDefault})
	})

	t.Run("NoPrecedenceChangeOptimization", func(t *testing.T) {
		cfg := New()
		cfg.Register("test.value", "default")
		cfg.SetSource(SourceFile, "test.value", "from-file")

		initialPrecedence := cfg.GetPrecedence()
		err := cfg.SetPrecedence(initialPrecedence...)
		mustNoError(t, err)

		// Should be no-op, verify by checking version
		version1 := cfg.version.Load()
		err = cfg.SetPrecedence(initialPrecedence...)
		mustNoError(t, err)
		version2 := cfg.version.Load()

		checkEqual(t, version2, version1, "Version should not change on no-op")
	})

	t.Run("PrecedenceChangeNotifications", func(t *testing.T) {
		tmpDir := t.TempDir()
		configFile := filepath.Join(tmpDir, "test.toml")
		writeTestFile(t, configFile, []byte(`value = "from-file"`), 0644)

		cfg := New()
		cfg.Register("value", "default")
		cfg.LoadFile(configFile)
		cfg.SetSource(SourceCLI, "value", "from-cli")

		opts := WatchOptions{
			PollInterval: 100 * time.Millisecond,
			Debounce:     50 * time.Millisecond,
		}
		cfg.AutoUpdateWithOptions(opts)
		defer cfg.StopAutoUpdate()

		changes := cfg.Watch()

		mustNoError(t, cfg.SetPrecedence(SourceFile, SourceCLI, SourceEnv, SourceDefault))

		select {
		case change := <-changes:
			checkEqual(t, change, "precedence:value")

			val, _ := cfg.Get("value")
			checkEqual(t, val, "from-file")
		case <-time.After(500 * time.Millisecond):
			t.Error("Timeout waiting for precedence change notification")
		}
	})

	t.Run("MultipleValuesAffected", func(t *testing.T) {
		cfg := New()
		paths := []string{"app.name", "app.version", "app.debug"}

		for _, path := range paths {
			cfg.Register(path, "default-"+path)
			cfg.SetSource(SourceFile, path, "file-"+path)
			cfg.SetSource(SourceEnv, path, "env-"+path)
		}

		cfg.SetPrecedence(SourceEnv, SourceFile, SourceDefault)
		for _, path := range paths {
			val, _ := cfg.Get(path)
			checkEqual(t, val, "env-"+path)
		}

		err := cfg.SetPrecedence(SourceFile, SourceEnv, SourceDefault)
		mustNoError(t, err)

		for _, path := range paths {
			val, _ := cfg.Get(path)
			checkEqual(t, val, "file-"+path)
		}
	})

	t.Run("ConcurrentPrecedenceChanges", func(t *testing.T) {
		cfg := New()
		cfg.Register("test", "default")
		cfg.SetSource(SourceFile, "test", "file")
		cfg.SetSource(SourceCLI, "test", "cli")

		var wg sync.WaitGroup
		errors := make(chan error, 20)

		for i := 0; i < 10; i++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()

				var sources []Source
				if id%2 == 0 {
					sources = []Source{SourceFile, SourceCLI, SourceDefault}
				} else {
					sources = []Source{SourceCLI, SourceFile, SourceDefault}
				}

				if err := cfg.SetPrecedence(sources...); err != nil {
					errors <- err
				}
			}(i)
		}

		for i := 0; i < 10; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()

				val, exists := cfg.Get("test")
				if !exists {
					errors <- fmt.Errorf("value not found during concurrent access")
				}
				// Value should be either "file" or "cli"
				if val != "file" && val != "cli" {
					errors <- fmt.Errorf("unexpected value: %v", val)
				}
			}()
		}

		wg.Wait()
		close(errors)

		var errs []error
		for err := range errors {
			errs = append(errs, err)
		}
		if got := len(errs); got != 0 {
			t.Errorf("length = %d, want %d: %s", got, 0, "Concurrent precedence changes should not produce errors")
		}
	})
}

func TestPrecedenceWithAutoUpdate(t *testing.T) {
	tmpDir := t.TempDir()
	configFile := filepath.Join(tmpDir, "test.toml")

	writeTestFile(t, configFile, []byte(`
	server = "file-server-1"
	port = 8080
	`), 0644)

	cfg := New()
	cfg.Register("server", "default-server")
	cfg.Register("port", 0)

	cfg.LoadFile(configFile)
	cfg.SetSource(SourceCLI, "server", "cli-server")

	val, _ := cfg.Get("server")
	checkEqual(t, val, "cli-server")

	opts := WatchOptions{
		PollInterval: 100 * time.Millisecond,
		Debounce:     50 * time.Millisecond,
	}
	cfg.AutoUpdateWithOptions(opts)
	defer cfg.StopAutoUpdate()

	err := cfg.SetPrecedence(SourceFile, SourceCLI, SourceEnv, SourceDefault)
	mustNoError(t, err)

	val, _ = cfg.Get("server")
	checkEqual(t, val, "file-server-1")

	changes := cfg.Watch()
	writeTestFile(t, configFile, []byte(`
	server = "file-server-2"
	port = 9090
	`), 0644)

	// The watcher publishes registered-path events after updating the snapshot.
	_ = receiveWatchEvent(t, changes)

	val, _ = cfg.Get("server")
	checkEqual(t, val, "file-server-2")

	// CLI value is preserved but not active
	cliVal, exists := cfg.GetSource("server", SourceCLI)
	if !exists {
		t.Errorf("exists should be true")
	}
	checkEqual(t, cliVal, "cli-server")

	err = cfg.SetPrecedence(SourceCLI, SourceFile, SourceEnv, SourceDefault)
	mustNoError(t, err)

	val, _ = cfg.Get("server")
	checkEqual(t, val, "cli-server")
}

func TestTypeConversion(t *testing.T) {
	type TestConfig struct {
		IntValue    int64         `toml:"int"`
		FloatValue  float64       `toml:"float"`
		BoolValue   bool          `toml:"bool"`
		Duration    time.Duration `toml:"duration"`
		Time        time.Time     `toml:"time"`
		IP          net.IP        `toml:"ip"`
		IPNet       *net.IPNet    `toml:"ipnet"`
		URL         *url.URL      `toml:"url"`
		StringSlice []string      `toml:"strings"`
		IntSlice    []int         `toml:"ints"`
	}

	cfg := New()
	defaults := &TestConfig{
		IntValue:    42,
		FloatValue:  3.14,
		BoolValue:   true,
		Duration:    5 * time.Second,
		Time:        time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC),
		IP:          net.ParseIP("127.0.0.1"),
		StringSlice: []string{"a", "b"},
		IntSlice:    []int{1, 2, 3},
	}

	err := cfg.RegisterStruct("", defaults)
	mustNoError(t, err)

	cfg.SetSource(SourceEnv, "int", "100")
	cfg.SetSource(SourceEnv, "float", "2.718")
	cfg.SetSource(SourceEnv, "bool", "false")
	cfg.SetSource(SourceEnv, "duration", "1m30s")
	cfg.SetSource(SourceEnv, "time", "2024-12-25T10:00:00Z")
	cfg.SetSource(SourceEnv, "ip", "192.168.1.1")
	cfg.SetSource(SourceEnv, "ipnet", "10.0.0.0/8")
	cfg.SetSource(SourceEnv, "url", "https://example.com:8080/path")
	cfg.SetSource(SourceEnv, "strings", "x,y,z")
	mustNoError(t, cfg.SetSource(SourceEnv, "ints", "7,8,9"))

	var result TestConfig
	err = cfg.Scan(&result)
	mustNoError(t, err)

	checkEqual(t, result.IntValue, int64(100))
	checkEqual(t, result.FloatValue, 2.718)
	checkEqual(t, result.BoolValue, false)
	checkEqual(t, result.Duration, 90*time.Second)
	checkEqual(t, result.Time.Format(time.RFC3339), "2024-12-25T10:00:00Z")
	checkEqual(t, result.IP.String(), "192.168.1.1")
	checkEqual(t, result.IPNet.String(), "10.0.0.0/8")
	checkEqual(t, result.URL.String(), "https://example.com:8080/path")
	checkEqual(t, result.StringSlice, []string{"x", "y", "z"})
	checkEqual(t, result.IntSlice, []int{7, 8, 9})
}

func TestConcurrentAccess(t *testing.T) {
	cfg := New()

	for i := 0; i < 100; i++ {
		cfg.Register(fmt.Sprintf("path%d", i), i)
	}

	var wg sync.WaitGroup
	errors := make(chan error, 1000)

	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				path := fmt.Sprintf("path%d", j)
				if _, exists := cfg.Get(path); !exists {
					errors <- fmt.Errorf("reader %d: path %s not found", id, path)
				}
			}
		}(i)
	}

	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				path := fmt.Sprintf("path%d", j)
				value := id*100 + j
				if err := cfg.Set(path, value); err != nil {
					errors <- fmt.Errorf("writer %d: %v", id, err)
				}
			}
		}(i)
	}

	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			sources := []Source{SourceFile, SourceEnv, SourceCLI}
			for j := 0; j < 50; j++ {
				path := fmt.Sprintf("path%d", j)
				source := sources[j%len(sources)]
				value := id*100 + j
				if err := cfg.SetSource(source, path, value); err != nil {
					errors <- fmt.Errorf("source writer %d: %v", id, err)
				}
			}
		}(i)
	}

	wg.Wait()
	close(errors)

	var errs []error
	for err := range errors {
		errs = append(errs, err)
	}
	if got := len(errs); got != 0 {
		t.Errorf("length = %d, want %d: %s", got, 0, "Concurrent access should not produce errors")
	}
}

func TestUnregister(t *testing.T) {
	cfg := New()

	cfg.Register("server.host", "localhost")
	cfg.Register("server.port", 8080)
	cfg.Register("server.tls.enabled", true)
	cfg.Register("server.tls.cert", "/path/to/cert")
	cfg.Register("database.host", "dbhost")

	t.Run("UnregisterSinglePath", func(t *testing.T) {
		err := cfg.Unregister("server.port")
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
		_, exists := cfg.Get("server.port")
		if exists {
			t.Errorf("exists should be false")
		}

		_, exists = cfg.Get("server.host")
		if !exists {
			t.Errorf("exists should be true")
		}
	})

	t.Run("UnregisterParentPath", func(t *testing.T) {
		err := cfg.Unregister("server.tls")
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}

		_, exists := cfg.Get("server.tls.enabled")
		if exists {
			t.Errorf("exists should be false")
		}
		_, exists = cfg.Get("server.tls.cert")
		if exists {
			t.Errorf("exists should be false")
		}

		_, exists = cfg.Get("server.host")
		if !exists {
			t.Errorf("exists should be true")
		}
	})

	t.Run("UnregisterNonExistentPath", func(t *testing.T) {
		err := cfg.Unregister("nonexistent.path")
		checkErrorContains(t, err, "path not registered")
	})
}

func TestResetFunctionality(t *testing.T) {
	cfg := New()
	cfg.Register("test1", "default1")
	cfg.Register("test2", "default2")

	cfg.SetSource(SourceFile, "test1", "file1")
	cfg.SetSource(SourceEnv, "test1", "env1")
	cfg.SetSource(SourceCLI, "test2", "cli2")

	t.Run("ResetSingleSource", func(t *testing.T) {
		mustNoError(t, cfg.ResetSource(SourceEnv))

		_, exists := cfg.GetSource("test1", SourceEnv)
		if exists {
			t.Errorf("exists should be false")
		}

		val, exists := cfg.GetSource("test1", SourceFile)
		if !exists {
			t.Errorf("exists should be true")
		}
		checkEqual(t, val, "file1")
	})

	t.Run("ResetAll", func(t *testing.T) {
		mustNoError(t, cfg.Reset())

		val1, _ := cfg.Get("test1")
		val2, _ := cfg.Get("test2")
		checkEqual(t, val1, "default1")
		checkEqual(t, val2, "default2")

		sources := cfg.GetSources("test1")
		if got := len(sources); got != 0 {
			t.Errorf("length = %d, want %d", got, 0)
		}
	})
}

// MaxValueSize bounds one string: a Set's, and each element of a list a text
// source splits, whose whole text may be longer
func TestMaxValueSizeBoundsEachString(t *testing.T) {
	c := New()
	mustNoError(t, c.Register("test", ""))
	mustNoError(t, c.Register("tags", []string{}))
	large := strings.Repeat("x", MaxValueSize+1)
	list := strings.Repeat(large[:MaxValueSize/2]+",", 2) + "x"
	if err := c.Set("test", large); !errors.Is(err, ErrValueSize) {
		t.Errorf("err = %v, want ErrValueSize", err)
	}
	loads := map[Source]func(text string) error{
		SourceCLI: func(text string) error { return c.LoadCLI([]string{"--tags=" + text}) },
	}
	if runtime.GOOS != "windows" { // whose variables hold less than the bound
		loads[SourceEnv] = func(text string) error { t.Setenv("ZZ_TAGS", text); return c.LoadEnv("ZZ_") }
	}
	for source, load := range loads {
		mustNoError(t, load(list))
		if tags, _ := c.GetSource("tags", source); len(tags.([]any)) != 3 {
			t.Errorf("%s: a list of %d bytes read as %d elements", source, len(list), len(tags.([]any)))
		}
		if err := load("a," + large); !errors.Is(err, ErrValueSize) {
			t.Errorf("%s: an element above the bound: %v", source, err)
		}
	}
}

func TestGetRegisteredPaths(t *testing.T) {
	cfg := New()

	paths := []string{
		"server.host",
		"server.port",
		"server.tls.enabled",
		"database.host",
		"database.port",
		"cache.ttl",
	}

	for _, path := range paths {
		cfg.Register(path, "")
	}

	t.Run("GetAllPaths", func(t *testing.T) {
		all := cfg.GetRegisteredPaths("")
		if got := len(all); got != len(paths) {
			t.Errorf("length = %d, want %d", got, len(paths))
		}
		for _, path := range paths {
			if !(all[path]) {
				t.Errorf("all[path] should be true")
			}
		}
	})

	t.Run("GetPathsWithPrefix", func(t *testing.T) {
		serverPaths := cfg.GetRegisteredPaths("server.")
		if got := len(serverPaths); got != 3 {
			t.Errorf("length = %d, want %d", got, 3)
		}
		if !serverPaths["server.host"] {
			t.Errorf("serverPaths[\"server.host\"] should be true")
		}
		if !serverPaths["server.port"] {
			t.Errorf("serverPaths[\"server.port\"] should be true")
		}
		if !serverPaths["server.tls.enabled"] {
			t.Errorf("serverPaths[\"server.tls.enabled\"] should be true")
		}
	})

	t.Run("GetPathsWithDefaults", func(t *testing.T) {
		defaults := cfg.GetRegisteredPathsWithDefaults("database.")
		if got := len(defaults); got != 2 {
			t.Errorf("length = %d, want %d", got, 2)
		}
		if _, ok := defaults["database.host"]; !ok {
			t.Errorf("unexpected map membership for %q", "database.host")
		}
		if _, ok := defaults["database.port"]; !ok {
			t.Errorf("unexpected map membership for %q", "database.port")
		}
	})
}
