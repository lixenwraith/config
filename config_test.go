package config

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net"
	"net/url"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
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

	// A path marked single is told by its value as written: the list it reads as may stand
	t.Run("ASinglePathIsToldByItsValueAsWritten", func(t *testing.T) {
		cfg := New()
		mustNoError(t, cfg.Register("ports", []int{}))
		mustNoError(t, cfg.Register("same", []int{}))
		mustNoError(t, cfg.SetSingle("ports", "same"))
		mustNoError(t, cfg.LoadStore(holding("ports = 80\nsame = 80\n")))
		mustNoError(t, cfg.SetSource(SourceEnv, "ports", []any{int64(80)}))
		mustNoError(t, cfg.SetSource(SourceEnv, "same", int64(80)))
		var moved []string
		mustNoError(t, cfg.publish(func(next *candidate) error {
			was := next.options.Sources
			next.options.Sources, _ = sourceOrder([]Source{SourceFile, SourceEnv})
			next.rank()
			moved = next.changedUnder(was)
			return nil
		}))
		ports, err := GetTyped[[]int](cfg, "ports")
		if !slices.Equal(moved, []string{"ports"}) || err != nil || !slices.Equal(ports, []int{80}) {
			t.Errorf("under the file first, told %v; ports reads %v, %v", moved, ports, err)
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

// A mark is refused at a path no registration made and at one whose type does
// not take it, the paths named beside it staying unmarked; a tag on such a
// field refuses its struct; and a mark goes with the type it was for
func TestAMarkIsRefusedWhereItsTypeTakesNone(t *testing.T) {
	c := New()
	for path, value := range map[string]any{
		"list": []int{}, "array": [1]int{}, "lists": map[string][]int{}, "table": map[string]any{}, "text": "", "ip": net.IP{}, "open": nil,
	} {
		mustNoError(t, c.Register(path, value))
	}
	// One value at a list is refused but at a path marked single
	marked := func(path string, value any) bool { return c.Set(path, value) == nil && c.Set(path, nil) == nil }
	for _, tc := range []struct {
		mark  func(...string) error
		paths []string
		kind  error
		text  string
	}{
		{c.SetSingle, []string{"list", "table"}, ErrTypeMismatch, `path "table" takes no list`},
		{c.SetSingle, []string{"list", "text"}, ErrTypeMismatch, `path "text" takes no list`},
		{c.SetSingle, []string{"list", "ip"}, ErrTypeMismatch, `path "ip" takes no list`},
		{c.SetSingle, []string{"list", "open"}, ErrTypeMismatch, `path "open" takes no list`},
		{c.SetSingle, []string{"list", "nope"}, ErrPathNotRegistered, `path "nope" is not registered`},
		{c.SetOverlay, []string{"table", "list"}, ErrTypeMismatch, `path "list" takes no table`},
		{c.SetOverlay, []string{"table", "open"}, ErrTypeMismatch, `path "open" takes no table`},
		{c.SetOverlay, []string{"table", "nope"}, ErrPathNotRegistered, `path "nope" is not registered`},
	} {
		if err := tc.mark(tc.paths...); !errors.Is(err, tc.kind) || fmt.Sprint(err) != tc.text || len(c.marks) != 0 || marked("list", 5) {
			t.Errorf("%v: %v, want %q under %v; the marks are %v", tc.paths, err, tc.text, tc.kind, c.marks)
		}
	}
	mustNoError(t, c.SetSingle("list", "array", "lists"))
	mustNoError(t, c.SetOverlay("table", "lists"))
	if !marked("list", 5) || !marked("array", 5) || !marked("lists", map[string]int{"k": 5}) {
		t.Errorf("a marked path refused one value: the marks are %v", c.marks)
	}
	// Another type's default takes the mark away, and the same type's keeps it
	mustNoError(t, c.Register("lists", map[string][]int{"k": {1}}))
	mustNoError(t, c.Register("list", 0))
	mustNoError(t, c.Register("list", []int{}))
	if !marked("lists", map[string]int{"k": 5}) || marked("list", 5) || len(c.marks) != 3 {
		t.Errorf("after the paths were registered again the marks are %v", c.marks)
	}
	// A struct's tags are the path's marks: a value held under one it lacks is refused
	type tagged struct {
		Array []int `toml:"array" single:"true"`
	}
	type plain struct {
		Array []int `toml:"array"`
	}
	mustNoError(t, c.Set("array", 5))
	if err := c.RegisterStruct("", plain{}); !errors.Is(err, ErrTypeMismatch) || fmt.Sprint(err) != "array: takes a list" {
		t.Errorf("a struct without the tag over one value held: %v", err)
	}
	mustNoError(t, c.RegisterStruct("", tagged{}))
	type misfit struct {
		Text  string          `toml:"text" single:"true"`
		List  []string        `toml:"list" overlay:"true"`
		Table map[string]int  `toml:"table" single:"true"`
		Sub   struct{ K int } `toml:"sub" overlay:"true"`
	}
	want := "failed to register 4 field(s): field Text: tag single: type string takes no list; field List: tag overlay: type []string takes no table; " +
		"field Table: tag single: type map[string]int takes no list; field Sub: tag overlay: type struct { K int } takes no table"
	if err := New().RegisterStruct("", misfit{}); !errors.Is(err, ErrTypeMismatch) || fmt.Sprint(err) != want {
		t.Errorf("tags on types that take none: %v", err)
	}
}

// Unmark takes both marks off its paths in one publication, which Marked then
// tells, and leaves a path required. A path not registered refuses it, and so
// does one value a source holds for a list, judged as that source's load judges
// it at a path not marked: then no path loses a mark.
func TestUnmarkTakesBothMarksOffOrNone(t *testing.T) {
	type marks [2]bool // single, overlay
	for name, tc := range map[string]struct {
		hold  func(c *Config) error
		paths []string
		kind  error
		text  string
	}{
		"no value held": {func(*Config) error { return nil }, []string{"copy", "keys", "names", "tags"}, nil, ""},
		"lists held": {func(c *Config) error {
			return c.LoadStore(holding("copy = [\"a\"]\nports = [1]\n[keys]\nq = [\"q\"]\n"))
		}, []string{"copy", "ports", "keys"}, nil, ""},
		"a text set":               {func(c *Config) error { return c.Set("copy", "alt+c") }, []string{"copy"}, nil, ""}, // one entry of any list, set
		"the file's one text":      {func(c *Config) error { return c.LoadStore(holding("copy = \"alt+c\"\n")) }, []string{"names", "copy"}, ErrTypeMismatch, "copy: takes a list"},
		"a number set":             {func(c *Config) error { return c.Set("ports", 80) }, []string{"keys", "ports"}, ErrTypeMismatch, "ports: takes a list"},
		"one value at a table key": {func(c *Config) error { return c.Set("keys", map[string]any{"q": 5}) }, []string{"keys"}, ErrTypeMismatch, "keys.q: takes a list"},
		"a path not registered":    {func(*Config) error { return nil }, []string{"copy", "nope"}, ErrPathNotRegistered, `path "nope" is not registered`},
	} {
		c := markConfig(t)
		mustNoError(t, tc.hold(c))
		told := func() map[string]marks {
			out := map[string]marks{}
			for _, path := range []string{"copy", "ports", "keys", "names", "tags", "nope"} {
				single, overlay := c.Marked(path)
				out[path] = marks{single, overlay}
			}
			return out
		}
		want := map[string]marks{"copy": {true, false}, "ports": {true, false}, "keys": {true, true}, "names": {false, true}, "tags": {}, "nope": {}}
		checkEqual(t, told(), want, name+": before")
		err := c.Unmark(tc.paths...)
		if tc.kind == nil {
			for _, path := range tc.paths {
				want[path] = marks{}
			}
		}
		if !errors.Is(err, tc.kind) || tc.kind != nil && fmt.Sprint(err) != tc.text {
			t.Errorf("%s: Unmark(%v) = %v, want %q", name, tc.paths, err, tc.text)
		}
		checkEqual(t, told(), want, name+": after")
	}
	// A table no longer laid over is its highest source's whole, and a path
	// still marked, by its field's tag alone, gives its one value as written
	c := markConfig(t)
	mustNoError(t, c.Set("names", map[string]string{"c": "C"}))
	mustNoError(t, c.Set("ports", 80))
	mustNoError(t, c.Unmark("names"))
	names, err := GetTyped[map[string]string](c, "names")
	checkEqual(t, names, map[string]string{"c": "C"}, fmt.Sprint(err))
	written, _ := c.Get("ports")
	checkEqual(t, written, any(80), "Get of one value at a path a tag marks single")
	// A path stays required, takes one value no more, and is marked again by the call that marks
	plain := New()
	mustNoError(t, plain.RegisterRequired("need", []int{}))
	mustNoError(t, plain.SetSingle("need"))
	mustNoError(t, plain.Unmark("need"))
	if err := plain.Validate(); !errors.Is(err, ErrValidation) || plain.Set("need", 5) == nil || plain.SetSingle("need") != nil || plain.Set("need", 5) != nil {
		t.Errorf("need, unmarked: Validate %v, and one value set or refused against its mark", err)
	}
}

// At a path marked single, wherever its type takes a list, one value reads as
// the list of that one: in a file and a Set, at the path or at a key of a table
// of lists. Each source keeps the value as written, every typed read gives the
// list, and a path not marked refuses one value in the words it always had.
func TestASinglePathTakesOneValueOrAList(t *testing.T) {
	var judged markSettings
	var read []int // what a validator's typed read of the state to publish gave
	var c *Config
	underLock := 0 // the calls of keys' key function made while a reader held the Config's lock
	c = markConfig(t, func(b *Builder) *Builder {
		return b.WithTypedValidator(func(s *markSettings) error { judged = *s; return nil }).
			WithValidator(func(c *Config) (err error) { read, err = GetTyped[[]int](c, "ports"); return err }).
			WithOpenTable("keys", func(k string) (string, bool) {
				if c != nil && !c.mutex.TryLock() {
					underLock++
				} else if c != nil {
					c.mutex.Unlock()
				}
				return k, true
			})
	})
	mustNoError(t, c.LoadStore(holding("copy = \"alt+c\"\nports = 80\n[keys]\ncopy = \"alt+c\"\nquit = [\"q\", \"ctrl+q\"]\n")))
	mustNoError(t, c.Set("keys", map[string]any{"paste": "p", "zoom": 5}))
	want := markSettings{
		Copy: []string{"alt+c"}, Ports: []int{80}, Tags: []string{},
		Keys:  map[string][]string{"copy": {"alt+c"}, "paste": {"p"}, "quit": {"q", "ctrl+q"}, "zoom": {"5"}},
		Names: map[string]string{"a": "A", "b": "B"}, Meta: map[string]string{"m": "M"},
	}
	// As written to every reader of a source's value
	raw, _ := c.Get("copy")
	held, _ := c.GetSource("ports", SourceFile)
	keys, _ := c.GetSource("keys", SourceFile)
	if raw != "alt+c" || held != int64(80) || !reflect.DeepEqual(keys, map[string]any{"copy": "alt+c", "quit": []any{"q", "ctrl+q"}}) ||
		!reflect.DeepEqual(c.GetSources("keys")[SourceRuntime], map[string]any{"paste": "p", "zoom": 5}) ||
		!strings.Contains(c.Debug(), "  copy:\n    Current: alt+c\n") {
		t.Errorf("the sources hold %#v, %#v, %#v and %#v; Debug\n%s", raw, held, keys, c.GetSources("keys"), c.Debug())
	}
	laid, _ := c.Get("keys") // each key as its source wrote it
	checkEqual(t, laid, any(map[string]any{"copy": "alt+c", "paste": "p", "quit": []any{"q", "ctrl+q"}, "zoom": 5}), "Get of a table laid over")
	checkEqual(t, underLock, 0, "calls of a key function under the Config's lock")
	// As the list to every typed read
	var scanned markSettings
	var tree map[string]any
	var set struct {
		Keys map[string][]string `toml:"keys"`
	}
	var under map[string][]string
	mustNoError(t, c.Scan(&scanned))
	mustNoError(t, c.Scan(&tree))
	mustNoError(t, c.Scan(&under, "keys"))
	mustNoError(t, c.ScanSource(SourceRuntime, &set))
	whole, _ := c.AsStruct()
	ports, err := GetTyped[[]int](c, "ports")
	open, _ := GetTyped[any](c, "copy")
	fallback, _ := GetTypedWithDefault(c, "ports", []int{1})
	checkEqual(t, scanned, want, "Scan")
	checkEqual(t, *whole.(*markSettings), want, "AsStruct")
	checkEqual(t, judged, want, "the typed validator")
	checkEqual(t, tree["ports"], any([]any{int64(80)}), "Scan into a map")
	checkEqual(t, under, want.Keys, "Scan of the path")
	checkEqual(t, set.Keys, map[string][]string{"paste": {"p"}, "zoom": {"5"}}, "ScanSource")
	checkEqual(t, open, any([]any{"alt+c"}), "GetTyped[any]")
	// One rule for every typed read: a type that takes no list is refused the path,
	// as a field of that type is, whatever a source wrote
	var field struct {
		Ports int `toml:"ports"`
	}
	_, scalar := GetTyped[int](c, "ports")
	_, text := GetTyped[string](c, "copy")
	_, defaulted := GetTypedWithDefault(c, "ports", 1)
	if scan := c.Scan(&field); !errors.Is(scalar, ErrDecode) || fmt.Sprint(scan) != "ports: "+fmt.Sprint(scalar) || fmt.Sprint(scalar) != wholeInt ||
		fmt.Sprint(text) != "takes text" || fmt.Sprint(defaulted) != wholeInt {
		t.Errorf("a scalar read of one value at a list: GetTyped %v, %v, with a default %v, a Scan %v", scalar, text, defaulted, scan)
	}
	cloned, _ := GetTyped[[]int](c.Clone(), "ports")
	if err != nil || !slices.Equal(ports, []int{80}) || !slices.Equal(fallback, ports) || !slices.Equal(read, ports) || !slices.Equal(cloned, ports) ||
		c.ExportEnv("ZZ_")["ZZ_PORTS"] != "80" {
		t.Errorf("GetTyped gives %v, %v, with a default %v, to a validator %v, of a clone %v; ExportEnv %v", ports, err, fallback, read, cloned, c.ExportEnv("ZZ_"))
	}
	// One value its element refuses is the element's refusal, and a table is no value
	for doc, text := range map[string]string{
		"copy = 5":            "copy, line 1: takes text",
		"copy = { a = 1 }":    "copy, line 1: takes a list",
		`ports = "x"`:         "ports, line 1: " + wholeInt,
		"[keys]\ncopy = 5":    "keys.copy, line 2: takes text",
		"keys = 5":            "keys, line 1: takes a table",
		`tags = "a"`:          "tags, line 1: takes a list",
		"[meta]\nm = [\"a\"]": "meta.m, line 2: takes text",
	} {
		if err := c.LoadStore(holding(doc)); !errors.Is(err, ErrTypeMismatch) || fmt.Sprint(err) != text {
			t.Errorf("%q: %v, want %s", doc, err, text)
		}
	}
	if err := c.Set("tags", 5); !errors.Is(err, ErrTypeMismatch) || fmt.Sprint(err) != "tags: takes a list" {
		t.Errorf("one value set at a list not marked: %v", err)
	}
	// A default is the path's type: one value given for it is held as the list
	mustNoError(t, c.SetSource(SourceDefault, "ports", 7))
	if value, _ := c.GetSource("ports", SourceDefault); !reflect.DeepEqual(value, []int{7}) {
		t.Errorf("the default is %#v", value)
	}
}

// A table marked overlay reads as its default's keys with each source's laid
// over them, the lowest in precedence first and a key's value whole, to every
// reader of the effective value. Each source still holds its own keys, the
// highest that holds any supplies the path, and none takes a key away.
func TestAnOverlayLaysEachSourceOverItsDefault(t *testing.T) {
	var judged any
	c := markConfig(t, func(b *Builder) *Builder {
		return b.WithValidator(func(c *Config) error { judged, _ = c.Get("names"); return nil })
	})
	read := func(want map[string]string, from Source) {
		t.Helper()
		value, _ := c.Get("names")
		typed, err := GetTyped[map[string]string](c, "names")
		whole, _ := c.AsStruct()
		var scanned markSettings
		mustNoError(t, c.Scan(&scanned))
		source, _ := c.SourceOf("names")
		keys := reflect.ValueOf(value).Len() // as the default with no source's table over it, else each key as its source holds it
		_, laid := value.(map[string]any)
		if err != nil || laid == (from == SourceDefault) || keys != len(want) || !maps.Equal(typed, want) || !maps.Equal(whole.(*markSettings).Names, want) ||
			!maps.Equal(scanned.Names, want) || !reflect.DeepEqual(judged, value) || source != from {
			t.Errorf("names read %#v from %s, typed %v, %v; the validator saw %#v; want %v from %s", value, source, typed, err, judged, want, from)
		}
	}
	read(map[string]string{"a": "A", "b": "B"}, SourceDefault)
	mustNoError(t, c.LoadStore(holding("[names]\nb = \"file\"\nc = \"file\"\n[meta]\nx = \"X\"\n[keys]\ncopy = \"alt+c\"\n")))
	read(map[string]string{"a": "A", "b": "file", "c": "file"}, SourceFile)
	mustNoError(t, c.Set("names", map[string]string{"c": "set", "d": ""}))
	mustNoError(t, c.SetSource(SourceEnv, "names", map[string]any{"b": "env", "c": "env"}))
	read(map[string]string{"a": "A", "b": "env", "c": "set", "d": ""}, SourceRuntime)
	mustNoError(t, c.SetPrecedence(SourceFile, SourceEnv))
	read(map[string]string{"a": "A", "b": "file", "c": "set", "d": ""}, SourceRuntime)
	checkEqual(t, c.GetSources("names"), map[Source]any{
		SourceRuntime: map[string]string{"c": "set", "d": ""}, SourceEnv: map[string]any{"b": "env", "c": "env"}, SourceFile: map[string]any{"b": "file", "c": "file"},
	})
	out := captureStdout(t, func() { mustNoError(t, c.Dump()) })
	if _, exported := c.ExportEnv("ZZ_")["ZZ_NAMES"]; exported || !strings.Contains(out, "[names]\na = \"A\"\nb = \"file\"\nc = \"set\"\nd = \"\"\n") {
		t.Errorf("a table has a variable's text, %v, or Dump writes\n%s", exported, out)
	}
	// A table not marked is its highest source's whole, and the two marks on one
	// path compose: each key's value is one value or a list
	meta, _ := c.Get("meta")
	keys, err := GetTyped[map[string][]string](c, "keys")
	checkEqual(t, meta, any(map[string]any{"x": "X"}))
	checkEqual(t, keys, map[string][]string{"copy": {"alt+c"}, "paste": {"ctrl+v", "shift+ins"}}, fmt.Sprint(err))
	mustNoError(t, c.Set("names", nil))
	mustNoError(t, c.ResetSource(SourceEnv))
	read(map[string]string{"a": "A", "b": "file", "c": "file"}, SourceFile)
	mustNoError(t, c.Reset())
	read(map[string]string{"a": "A", "b": "B"}, SourceDefault)
	// An open table's key function names the keys laid over: a source's spelling
	// takes the place of a lower one's, and of two in one table the last in key order
	named := markConfig(t, func(b *Builder) *Builder {
		return b.WithOpenTable("names", func(k string) (string, bool) { return strings.ToLower(k), k != "no" })
	})
	spelled := func(want map[string]string) {
		t.Helper()
		got, err := GetTyped[map[string]string](named, "names")
		checkEqual(t, got, want, fmt.Sprint(err))
	}
	mustNoError(t, named.LoadStore(holding("[names]\nB = \"file\"\nC = \"upper\"\nc = \"lower\"\n")))
	spelled(map[string]string{"a": "A", "B": "file", "c": "lower"})
	mustNoError(t, named.Set("names", map[string]string{"b": "set", "no": "kept as spelled", "NO": "named no"}))
	spelled(map[string]string{"a": "A", "b": "set", "c": "lower", "no": "kept as spelled", "NO": "named no"})
	mustNoError(t, named.SetSource(SourceEnv, "names", map[string]any{"A": "env", "b": "env"}))
	spelled(map[string]string{"A": "env", "b": "set", "c": "lower", "no": "kept as spelled", "NO": "named no"})
	// One level deep, and from the mark on: a path marked after its values were set
	mustNoError(t, c.Register("deep", map[string]map[string]int{"a": {"x": 1, "y": 2}, "b": {"x": 3}}))
	mustNoError(t, c.Set("deep", map[string]map[string]int{"a": {"x": 9}}))
	mustNoError(t, c.SetOverlay("deep"))
	deep, err := GetTyped[map[string]map[string]int](c, "deep")
	checkEqual(t, deep, map[string]map[string]int{"a": {"x": 9}, "b": {"x": 3}}, fmt.Sprint(err))
	// A value nested as deep as a table takes is read laid over too, where it lies a level deeper
	mustNoError(t, c.Register("lists", map[string][][]any{}))
	mustNoError(t, c.SetOverlay("lists"))
	var nested any = "x"
	for accepted := true; accepted; {
		nested = []any{nested}
		if accepted = c.Set("lists", map[string][][]any{"k": {nested.([]any)}}) == nil; accepted {
			lists, _ := c.Get("lists")
			held, _ := c.GetSource("lists", SourceRuntime)
			checkEqual(t, lists.(map[string]any)["k"], any(held.(map[string][][]any)["k"]))
		}
	}
}

// An overlay is the fold of its sources: as random tables are set, loaded and
// taken away in every source and the default, the effective table is the
// default's keys with each ranked source's laid over them, the lowest first,
// under every precedence there is; a table not marked stays its highest
// source's, and an open table's keys are laid over by the names its function gives
func TestAnOverlayIsTheFoldOfItsSources(t *testing.T) {
	every := [][]Source{{}} // each selection of the sources in each order
	for at := 0; at < len(every); at++ {
		for _, source := range []Source{SourceDefault, SourceFile, SourceEnv, SourceCLI, SourceRuntime} {
			if !slices.Contains(every[at], source) {
				every = append(every, append(slices.Clone(every[at]), source))
			}
		}
	}
	paths := []string{"over", "lists", "plain", "named"}
	// named's keys are one in either case, and x is no key of it
	keyOf := func(k string) (string, bool) { return strings.ToLower(k), k != "x" }
	for seed := range uint64(60) {
		r := rand.New(rand.NewPCG(seed, 9))
		c, err := NewBuilder().WithArgs(nil).WithOpenTable("named", keyOf).Build()
		mustNoError(t, err)
		mustNoError(t, c.Register("over", map[string]int{}))
		mustNoError(t, c.Register("lists", map[string][]int{}))
		mustNoError(t, c.Register("plain", map[string]int{}))
		mustNoError(t, c.Register("named", map[string]int{}))
		mustNoError(t, c.SetOverlay("over", "lists", "named"))
		mustNoError(t, c.SetSingle("lists"))
		// held is the model: by path and source, the table held, each value a list
		held := map[string]map[Source]map[string][]int{}
		for _, path := range paths {
			held[path] = map[Source]map[string][]int{SourceDefault: {}}
		}
		// table is a random table as a source is given it, lists holding one value or more
		table := func(path string) (given map[string]any, lists map[string][]int) {
			given, lists = map[string]any{}, map[string][]int{}
			for range r.IntN(4) {
				key, n := string(rune('a'+r.IntN(5))), r.IntN(10)
				if path == "named" {
					key = string("aAbBxX"[r.IntN(6)])
				}
				switch {
				case path != "lists":
					given[key], lists[key] = n, []int{n}
				case r.IntN(2) == 0:
					given[key], lists[key] = n, []int{n}
				default:
					given[key], lists[key] = []int{n, n + 1}, []int{n, n + 1}
				}
			}
			return given, lists
		}
		check := func(step string) {
			t.Helper()
			order := c.GetPrecedence()
			ranked := order[:slices.Index(order, SourceDefault)]
			for _, path := range paths {
				want, from := maps.Clone(held[path][SourceDefault]), SourceDefault
				spelled := map[string]string{} // by name, the key of named laid last
				lay := func(lists map[string][]int) {
					for _, key := range slices.Sorted(maps.Keys(lists)) {
						if name, takes := keyOf(key); takes && path == "named" {
							if was, laid := spelled[name]; laid && was != key {
								delete(want, was)
							}
							spelled[name] = key
						}
						want[key] = lists[key]
					}
				}
				for _, source := range slices.Backward(ranked) {
					if lists, holds := held[path][source]; holds && path == "plain" {
						want, from = lists, source
					} else if holds {
						if from == SourceDefault { // the default's keys are laid by name once a source lies over them
							want = map[string][]int{}
							lay(held[path][SourceDefault])
						}
						lay(lists)
						from = source
					}
				}
				got, err := GetTyped[map[string][]int](c, path)
				if path != "lists" { // one value where no list goes: read as it is
					var plain map[string]int
					plain, err = GetTyped[map[string]int](c, path)
					got = map[string][]int{}
					for key, n := range plain {
						got[key] = []int{n}
					}
				}
				if source, _ := c.SourceOf(path); err != nil || source != from || !maps.EqualFunc(got, want, slices.Equal[[]int]) {
					t.Fatalf("seed %d, %s, under %v: %s reads %v from %s, %v; want %v from %s", seed, step, order, path, got, source, err, want, from)
				}
			}
		}
		for range 10 {
			path, source := paths[r.IntN(len(paths))], slots[r.IntN(len(slots))]
			given, lists := table(path)
			step := ""
			switch r.IntN(8) {
			case 0: // a load replaces the file source whole
				values, doc := map[string]any{}, []byte{}
				for _, path := range paths {
					if delete(held[path], SourceFile); r.IntN(3) > 0 {
						values[path], held[path][SourceFile] = table(path)
						if path == "named" { // a key the function refuses is no key of the file's table
							delete(held[path][SourceFile], "x")
						}
					}
				}
				doc, _ = marshalSaved(values)
				step = fmt.Sprintf("load %q", doc)
				mustNoError(t, c.LoadStore(holding(string(doc))))
			case 1:
				step = fmt.Sprintf("take %s away from %s", path, source)
				mustNoError(t, c.SetSource(source, path, nil))
				delete(held[path], source)
			case 2:
				step = fmt.Sprintf("reset %s", source)
				mustNoError(t, c.ResetSource(source))
				for _, path := range paths {
					delete(held[path], source)
				}
			case 3:
				step = fmt.Sprintf("default %s to %v", path, given)
				mustNoError(t, c.SetSource(SourceDefault, path, given))
				held[path][SourceDefault] = lists
			case 4:
				step = fmt.Sprintf("register %s as %v", path, lists)
				registered := any(lists)
				if path != "lists" {
					registered, _ = GetTyped[map[string]int](c, path) // a value of the path's type
					lists = map[string][]int{}
					for key, n := range registered.(map[string]int) {
						lists[key] = []int{n}
					}
				}
				mustNoError(t, c.Register(path, registered))
				held[path][SourceDefault] = lists
			default:
				step = fmt.Sprintf("set %s in %s to %v", path, source, given)
				mustNoError(t, c.SetSource(source, path, given))
				held[path][source] = lists
			}
			mustNoError(t, c.SetPrecedence(every[r.IntN(len(every))]...))
			check(step)
		}
		for _, order := range every {
			mustNoError(t, c.SetPrecedence(order...))
			check("at the end")
		}
	}
}
