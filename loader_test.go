package config

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/toml"
)

func TestFileLoading(t *testing.T) {
	tmpDir := t.TempDir()

	t.Run("ValidTOMLFile", func(t *testing.T) {
		configFile := filepath.Join(tmpDir, "valid.toml")
		content := `
# Server configuration
[server]
host = "example.com"
port = 9000
enabled = true

[server.tls]
cert = "/path/to/cert.pem"
key = "/path/to/key.pem"

[database]
connections = [1, 2, 3]
tags = ["primary", "replica"]
`
		writeTestFile(t, configFile, []byte(content), 0644)

		cfg := New()
		cfg.Register("server.host", "localhost")
		cfg.Register("server.port", 8080)
		cfg.Register("server.enabled", false)
		cfg.Register("server.tls.cert", "")
		cfg.Register("server.tls.key", "")
		cfg.Register("database.connections", []int{})
		cfg.Register("database.tags", []string{})

		err := cfg.LoadFile(configFile)
		mustNoError(t, err)

		host, _ := cfg.Get("server.host")
		checkEqual(t, host, "example.com")

		port, _ := cfg.Get("server.port")
		checkEqual(t, port, int64(9000))

		enabled, _ := cfg.Get("server.enabled")
		checkEqual(t, enabled, true)

		cert, _ := cfg.Get("server.tls.cert")
		checkEqual(t, cert, "/path/to/cert.pem")

		// Arrays are loaded as []any
		connections, _ := cfg.Get("database.connections")
		checkEqual(t, connections, []any{int64(1), int64(2), int64(3)})
	})

	t.Run("UnregisteredPathsIgnored", func(t *testing.T) {
		configFile := filepath.Join(tmpDir, "extra.toml")
		writeTestFile(t, configFile, []byte(`
registered = "value"
unregistered = "ignored"
`), 0644)

		cfg := New()
		cfg.Register("registered", "")

		err := cfg.LoadFile(configFile)
		mustNoError(t, err)

		val, exists := cfg.Get("registered")
		if !exists {
			t.Errorf("exists should be true")
		}
		checkEqual(t, val, "value")

		_, exists = cfg.Get("unregistered")
		if exists {
			t.Errorf("exists should be false")
		}
	})
}

// Update holds the store's lock, when it has one, across one load and one
// store, gives edit nil for a store that holds nothing, stores only a result
// that differs, passes edit's error on with nothing stored, and reads and edits
// again, twice, the document a store finds changed
func TestUpdateStoresOnlyAChange(t *testing.T) {
	m, stop := &memStore{}, errors.New("stop")
	for i, step := range []struct {
		result []byte
		err    error
		old    string // what edit is given, nil for a store that holds nothing
		stores int
	}{
		{nil, nil, "nil", 0},
		{[]byte("a = 1\n"), nil, "nil", 1},
		{[]byte("a = 1\n"), nil, `"a = 1\n"`, 1},
		{[]byte("a = 2\n"), stop, `"a = 1\n"`, 1},
		{[]byte{}, nil, `"a = 1\n"`, 2},
		{nil, nil, `""`, 2},
		{[]byte("a = 3\n"), nil, `""`, 3},
	} {
		given := ""
		err := Update(m, func(old []byte) ([]byte, error) {
			if given = fmt.Sprintf("%q", old); old == nil {
				given = "nil"
			}
			return step.result, step.err
		})
		if err != step.err || given != step.old || m.stores != step.stores || m.locked || m.unlocked != 0 {
			t.Fatalf("step %d: %v, edit given %s, %d stores, %d calls unlocked, lock held %v", i, err, given, m.stores, m.unlocked, m.locked)
		}
	}
	// A store without a lock is updated all the same
	type lockless = Store
	mustNoError(t, Update(struct{ lockless }{m}, func([]byte) ([]byte, error) { return []byte("a = 4\n"), nil }))
	if string(m.data) != "a = 4\n" || m.unlocked != 2 {
		t.Fatalf("a store without a lock holds %q after %d calls", m.data, m.unlocked)
	}
	// One that finds its document changed has it read and edited again, twice
	again, edits := &memStore{}, 0
	again.storing = func() error {
		if edits%3 != 0 {
			return ErrStoreChanged
		}
		return nil
	}
	edit := func([]byte) ([]byte, error) { edits++; return fmt.Appendf(nil, "a = %d\n", edits), nil }
	if err := Update(again, edit); err != nil || edits != 3 || string(again.data) != "a = 3\n" {
		t.Fatalf("a store changed twice: %v after %d edits, holding %q", err, edits, again.data)
	}
	again.storing = func() error { return ErrStoreChanged }
	if err := Update(again, edit); err != ErrStoreChanged || edits != 6 || again.stores != 1 {
		t.Fatalf("a store changed every time: %v after %d edits and %d stores", err, edits-3, again.stores)
	}
}

// gate is a memStore whose lock is not granted until free is closed
type gate struct {
	memStore
	waiting, free chan struct{}
}

func (g *gate) Lock() (func(), error) {
	close(g.waiting)
	<-g.free
	return func() {}, nil
}

// An update waiting for its store's lock holds no other store's update: the
// process's turn is taken once the lock is
func TestAnUpdateWaitingForItsLockHoldsNoOther(t *testing.T) {
	g := &gate{waiting: make(chan struct{}), free: make(chan struct{})}
	one := func([]byte) ([]byte, error) { return []byte("a = 1\n"), nil }
	held, other := make(chan error, 1), make(chan error, 1)
	go func() { held <- Update(g, one) }()
	<-g.waiting
	go func() { other <- Update(&memStore{}, one) }()
	select {
	case err := <-other:
		mustNoError(t, err)
	case <-time.After(2 * time.Second):
		t.Error("an update of another store waited for a lock it does not take")
	}
	close(g.free)
	if mustNoError(t, <-held); string(g.data) != "a = 1\n" {
		t.Errorf("the update that waited stored %q", g.data)
	}
}

// LoadStore makes a store's document the file source and Document its text, a
// copy, nil until one was applied and after the file source is reset. Only a
// FileStore's errors name a place, a name that says another format is the
// Config's refusal, and a store that holds nothing is not found.
func TestLoadStoreMakesADocumentTheFileSource(t *testing.T) {
	c, m := New(), &memStore{}
	mustNoError(t, c.Register("value", int64(0)))
	for _, tc := range []struct {
		stored string
		kind   error
		text   string
	}{
		{"", ErrConfigNotFound, "nothing stored"},
		{"value = ", ErrDecode, "failed to parse TOML: "},
		{`value = "x"`, ErrTypeMismatch, "value, line 1: takes a whole number"},
		{"[value]\nk = 1", ErrTypeMismatch, "value, line 1: takes a whole number"},
	} {
		if tc.stored != "" {
			mustNoError(t, m.Store([]byte(tc.stored)))
		}
		if err := c.LoadStore(m); !errors.Is(err, tc.kind) || !strings.HasPrefix(fmt.Sprint(err), tc.text) || c.Document() != nil {
			t.Errorf("%q: %v, want %q under %v; document %q", tc.stored, err, tc.text, tc.kind, c.Document())
		}
	}
	if err := c.LoadStore(nil); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("a nil store: %v", err)
	}
	mustNoError(t, m.Store([]byte{}))
	mustNoError(t, c.LoadStore(m))
	if document := c.Document(); document == nil || len(document) != 0 {
		t.Errorf("an empty document applied reads %#v", document)
	}
	mustNoError(t, m.Store([]byte("value = 7\n")))
	mustNoError(t, c.LoadStore(m))
	c.Document()[0] = 'X'
	if value, _ := c.Get("value"); value != int64(7) || string(c.Document()) != "value = 7\n" {
		t.Errorf("loaded value %v of %q", value, c.Document())
	}
	for name, reset := range map[string]func() error{"Reset": c.Reset, "ResetSource": func() error { return c.ResetSource(SourceFile) }} {
		mustNoError(t, c.LoadStore(m))
		mustNoError(t, reset())
		if c.Document() != nil {
			t.Errorf("after %s: %q", name, c.Document())
		}
	}
	// A file by its store: read whatever its name, which only the Config refuses
	dir := t.TempDir()
	named, missing := FileStore{Path: filepath.Join(dir, "c.json")}, &FileStore{Path: filepath.Join(dir, "none.toml")}
	mustNoError(t, named.Store([]byte("value = 8\n")))
	if data, err := named.Load(); err != nil || string(data) != "value = 8\n" {
		t.Errorf("FileStore.Load of a .json name: %q, %v", data, err)
	}
	if err := c.LoadStore(named); !errors.Is(err, ErrFileFormat) || fmt.Sprint(err) != `config file "`+named.Path+`": unsupported file format` {
		t.Errorf("LoadStore of a .json name: %v", err)
	}
	if _, err := missing.Load(); !errors.Is(err, ErrConfigNotFound) || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("FileStore.Load of no file: %v", err)
	}
	if err := c.LoadStore(missing); !errors.Is(err, ErrConfigNotFound) || fmt.Sprint(err) != `config file "`+missing.Path+`" not found` {
		t.Errorf("LoadStore of no file: %v", err)
	}
}

// A Memory holds nothing until a document is stored and again once an empty one
// is, hands out and keeps copies, and serves a Config as a file does: a Persist
// into an empty one starts as the template
func TestMemoryHoldsADocumentAsAFileDoes(t *testing.T) {
	var m Memory
	if _, err := m.Load(); !errors.Is(err, ErrConfigNotFound) {
		t.Fatalf("the zero value loads: %v", err)
	}
	c := documentConfig(t)
	mustNoError(t, c.Set("cell", 2.0))
	mustNoError(t, c.Persist(&m))
	held, err := m.Load()
	if mustNoError(t, err); !strings.Contains(string(held), "cell = 2.0\n") || !strings.HasPrefix(string(held), "# settings\n") {
		t.Fatalf("persisted into an empty one:\n%s", held)
	}
	held[0] = 'X'
	if again, _ := m.Load(); again[0] == 'X' {
		t.Error("a loaded document is the store's own bytes")
	}
	mustNoError(t, c.LoadStore(&m))
	mustNoError(t, m.Store([]byte{}))
	if _, err := m.Load(); !errors.Is(err, ErrConfigNotFound) {
		t.Errorf("an empty document loads: %v", err)
	}
}

func TestEnvironmentLoading(t *testing.T) {
	t.Run("DefaultEnvTransform", func(t *testing.T) {
		cfg := New()
		cfg.Register("server.host", "localhost")
		cfg.Register("server.port", 8080)
		cfg.Register("enable_debug", false)

		t.Setenv("APP_SERVER_HOST", "envhost")
		t.Setenv("APP_SERVER_PORT", "9090")
		t.Setenv("APP_ENABLE_DEBUG", "true")

		err := cfg.LoadEnv("APP_")
		mustNoError(t, err)

		host, _ := cfg.Get("server.host")
		checkEqual(t, host, "envhost")

		port, _ := cfg.Get("server.port")
		checkEqual(t, port, "9090") // String from env

		debug, _ := cfg.Get("enable_debug")
		checkEqual(t, debug, "true") // String from env
	})

	t.Run("CustomEnvTransform", func(t *testing.T) {
		cfg := New()
		cfg.Register("db.host", "localhost")

		t.Setenv("DATABASE_HOSTNAME", "customhost")

		opts := LoadOptions{
			Sources: []Source{SourceEnv, SourceDefault},
			EnvTransform: func(path string) string {
				if path == "db.host" {
					return "DATABASE_HOSTNAME"
				}
				return path
			},
		}

		mustNoError(t, cfg.SetLoadOptions(opts))
		mustNoError(t, cfg.LoadEnv(""))

		host, _ := cfg.Get("db.host")
		checkEqual(t, host, "customhost")
	})

	// The whitelist limits the environment source to its paths, and one of them
	// that is no registered path fails the load
	t.Run("EnvWhitelist", func(t *testing.T) {
		cfg := New()
		cfg.Register("allowed.path", "default1")
		cfg.Register("blocked.path", "default2")

		t.Setenv("WL_ALLOWED_PATH", "env1")
		t.Setenv("WL_BLOCKED_PATH", "env2")

		mustNoError(t, cfg.SetLoadOptions(LoadOptions{EnvWhitelist: map[string]bool{"allowed.path": true}}))
		mustNoError(t, cfg.LoadEnv("WL_"))

		blocked, _ := cfg.Get("blocked.path")
		checkEqual(t, blocked, "default2")

		mustNoError(t, cfg.SetLoadOptions(LoadOptions{EnvWhitelist: map[string]bool{"alowed.path": true}}))
		_, built := NewBuilder().WithTarget(&struct{}{}).WithEnvWhitelist("alowed.path").WithArgs(nil).Build()
		for _, err := range []error{cfg.LoadEnv("WL_"), built} {
			if !errors.Is(err, ErrEnvParse) || !errors.Is(err, ErrPathNotRegistered) || err.Error() != `EnvWhitelist: path "alowed.path" is not registered` {
				t.Errorf("a whitelist path that is not registered: %v", err)
			}
		}
		allowed, _ := cfg.Get("allowed.path")
		checkEqual(t, allowed, "env1")
	})
}

// Without a prefix and without a custom transform the environment gives only
// the paths that name a variable of their own: an ordinary variable sets nothing
func TestEnvReadsOnlyNamedVariablesWithoutAPrefix(t *testing.T) {
	type C struct {
		Term string `toml:"term"`
		Pass string `toml:"pass" env:"ZZ_DB_PASSWORD"`
	}
	t.Setenv("TERM", "xterm")
	t.Setenv("ZZ_DB_PASSWORD", "s3cret")
	built, err := NewBuilder().WithTarget(&C{Term: "dumb"}).WithArgs(nil).Build()
	mustNoError(t, err)
	loaded := New()
	mustNoError(t, loaded.RegisterStruct("", C{Term: "dumb"}))
	mustNoError(t, loaded.LoadEnv(""))
	for name, c := range map[string]*Config{"Build": built, "LoadEnv": loaded} {
		var got C
		mustNoError(t, c.Scan(&got))
		if discovered := c.DiscoverEnv(""); got != (C{"dumb", "s3cret"}) || !reflect.DeepEqual(discovered, map[string]string{"pass": "ZZ_DB_PASSWORD"}) {
			t.Errorf("%s: read %+v, discovered %v", name, got, discovered)
		}
	}
}

// A - in a path reads as _ in its variable, a name a shell can assign, and
// EnvName gives that name to a caller without a Config
func TestEnvNameReadsADashAsAnUnderscore(t *testing.T) {
	const path, name = "log-level.max-size", "ZP_LOG_LEVEL_MAX_SIZE"
	c := New()
	mustNoError(t, c.Register(path, "info"))
	t.Setenv(name, "debug")
	t.Setenv("ZP_LOG-LEVEL_MAX-SIZE", "raw")
	mustNoError(t, c.LoadEnv("ZP_"))
	if v, _ := c.Get(path); v != "debug" || EnvName("ZP_", path) != name || !reflect.DeepEqual(c.ExportEnv("ZP_"), map[string]string{name: "debug"}) {
		t.Fatalf("%s = %v, EnvName %s, exports %v", path, v, EnvName("ZP_", path), c.ExportEnv("ZP_"))
	}
}

// LoadEnv keeps its prefix as the Config's own, as the Builder's is: DiscoverEnv
// and ExportEnv read by it when given none, and a refused load leaves the one before
func TestLoadEnvKeepsThePrefix(t *testing.T) {
	type C struct {
		Port int64 `toml:"port"`
	}
	t.Setenv("ZZ_PORT", "9")
	t.Setenv("YY_PORT", "x")
	loaded := New()
	mustNoError(t, loaded.RegisterStruct("", C{}))
	mustNoError(t, loaded.LoadEnv("ZZ_"))
	if err := loaded.LoadEnv("YY_"); !errors.Is(err, ErrEnvParse) {
		t.Fatalf("YY_PORT is no number: %v", err)
	}
	built, err := NewBuilder().WithTarget(&C{}).WithEnvPrefix("ZZ_").WithArgs(nil).Build()
	mustNoError(t, err)
	for name, c := range map[string]*Config{"LoadEnv": loaded, "Build": built} {
		if kept, own := c.DiscoverEnv(""), c.DiscoverEnv("YY_"); kept["port"] != "ZZ_PORT" || own["port"] != "YY_PORT" || !reflect.DeepEqual(c.ExportEnv(""), map[string]string{"ZZ_PORT": "9"}) {
			t.Errorf("%s: discovered %v and %v, exports %v", name, kept, own, c.ExportEnv(""))
		}
	}
}

// Build holds what each source gave and the first in precedence is effective; a
// source the precedence leaves out is not read, so its mistakes fail no Build
func TestBuildLoadsEverySource(t *testing.T) {
	type C struct {
		Server struct {
			Host string `toml:"host"`
			Port int    `toml:"port"`
		} `toml:"server"`
	}
	configFile := filepath.Join(t.TempDir(), "config.toml")
	writeTestFile(t, configFile, []byte(`
[server]
host = "filehost"
port = 8080
`), 0644)

	t.Setenv("TEST_SERVER_HOST", "envhost")
	t.Setenv("TEST_SERVER_PORT", "9090")

	cfg, err := NewBuilder().WithTarget(&C{}).WithFile(configFile).WithEnvPrefix("TEST_").
		WithArgs([]string{"--server.port=7070"}).Build()
	mustNoError(t, err)

	port, _ := cfg.Get("server.port")
	checkEqual(t, port, "7070")

	host, _ := cfg.Get("server.host")
	checkEqual(t, host, "envhost")

	sources := cfg.GetSources("server.port")
	checkEqual(t, sources[SourceCLI], "7070")
	checkEqual(t, sources[SourceEnv], "9090")
	checkEqual(t, sources[SourceFile], int64(8080))

	t.Setenv("TEST_SERVER_PORT", "x")
	_, err = NewBuilder().WithTarget(&C{}).WithFile(configFile + ".json").WithEnvPrefix("TEST_").
		WithArgs([]string{"--server.po!rt=1"}).WithSources(SourceDefault).Build()
	mustNoError(t, err)
}

func TestAtomicSave(t *testing.T) {
	tmpDir := t.TempDir()

	cfg := New()
	cfg.Register("server.host", "localhost")
	cfg.Register("server.port", 8080)
	cfg.Register("database.url", "postgres://localhost/db")

	cfg.Set("server.host", "savehost")
	cfg.Set("server.port", 9999)

	t.Run("SaveCurrentState", func(t *testing.T) {
		savePath := filepath.Join(tmpDir, "saved.toml")
		err := cfg.Save(savePath)
		mustNoError(t, err)

		content, err := os.ReadFile(savePath)
		mustNoError(t, err)
		if got := string(content); !strings.Contains(got, "savehost") {
			t.Errorf("unexpected substring membership: %q in %q", "savehost", got)
		}
		if got := string(content); !strings.Contains(got, "9999") {
			t.Errorf("unexpected substring membership: %q in %q", "9999", got)
		}

		cfg2 := New()
		cfg2.Register("server.host", "")
		cfg2.Register("server.port", 0)
		err = cfg2.LoadFile(savePath)
		mustNoError(t, err)

		host, _ := cfg2.Get("server.host")
		checkEqual(t, host, "savehost")
	})

	t.Run("SaveSpecificSource", func(t *testing.T) {
		cfg.SetSource(SourceEnv, "server.host", "envhost")
		cfg.SetSource(SourceEnv, "server.port", "7777")
		cfg.SetSource(SourceFile, "server.port", "6666")

		savePath := filepath.Join(tmpDir, "env-only.toml")
		err := cfg.SaveSource(savePath, SourceEnv)
		mustNoError(t, err)

		content, err := os.ReadFile(savePath)
		mustNoError(t, err)
		if got := string(content); !strings.Contains(got, "envhost") {
			t.Errorf("unexpected substring membership: %q in %q", "envhost", got)
		}
		if got := string(content); !strings.Contains(got, "7777") {
			t.Errorf("unexpected substring membership: %q in %q", "7777", got)
		}
		if got := string(content); strings.Contains(got, "6666") {
			t.Errorf("unexpected substring membership: %q in %q", "6666", got)
		}
	})

	t.Run("SaveToNonExistentDirectory", func(t *testing.T) {
		savePath := filepath.Join(tmpDir, "new", "dir", "config.toml")
		err := cfg.Save(savePath)
		mustNoError(t, err)

		_, err = os.Stat(savePath)
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
	})
}

// LoadEnv reads back what ExportEnv gives as the same values; a value with no
// such text, a table, a list element holding a comma or an empty text, is left
// out, as is a variable two paths share
func TestExportEnvReadsBack(t *testing.T) {
	type C struct {
		Host  string            `toml:"host"`
		Port  uint16            `toml:"port"`
		On    bool              `toml:"on"`
		Ratio float32           `toml:"ratio"`
		Wait  time.Duration     `toml:"wait"`
		When  time.Time         `toml:"when"`
		IP    net.IP            `toml:"ip"`
		Net   net.IPNet         `toml:"net"`
		URL   url.URL           `toml:"url"`
		Tags  []string          `toml:"tags"`
		IDs   [2]int            `toml:"ids"`
		Key   []byte            `toml:"key"`
		Meta  map[string]string `toml:"meta"`
		Pairs []string          `toml:"pairs"`
		Note  string            `toml:"note"`
		Same  int               `toml:"same"`
		Dash  string            `toml:"a-b"`
		Under string            `toml:"a_b"`
	}
	_, network, _ := net.ParseCIDR("10.0.0.0/8")
	endpoint, _ := url.Parse("https://example.com/a?b=c")
	c := New()
	mustNoError(t, c.RegisterStruct("", C{Note: "x"}))
	for path, value := range map[string]any{"host": "h", "port": 9090, "on": true, "ratio": 0.1,
		"wait": "90s", "when": "2026-01-02T03:04:05.000000006Z", "ip": "::1", "net": *network,
		"url": *endpoint, "tags": []string{"a", "b"}, "ids": [2]int{7, 8}, "key": []byte{1, 255},
		"meta": map[string]string{"k": "v"}, "pairs": []string{"a,b"}, "note": "", "same": 0, "a-b": "d", "a_b": "u"} {
		mustNoError(t, c.Set(path, value))
	}
	exports := c.ExportEnv("RB_")
	for _, name := range []string{"RB_META", "RB_PAIRS", "RB_NOTE", "RB_SAME", "RB_A_B"} {
		if text, ok := exports[name]; ok {
			t.Errorf("exported %s = %q", name, text)
		}
	}
	for name, text := range exports {
		t.Setenv(name, text)
	}
	back := New()
	mustNoError(t, back.RegisterStruct("", C{Note: "x"}))
	mustNoError(t, back.LoadEnv("RB_"))
	var want, got C
	mustNoError(t, c.Scan(&want))
	mustNoError(t, back.Scan(&got))
	if len(got.Meta) != 0 || len(got.Pairs) != 0 || got.Note != "x" {
		t.Fatalf("a value left out was read back: %+v", got)
	}
	got.Meta, got.Pairs, want.Meta, want.Pairs, want.Note, want.Dash, want.Under = nil, nil, nil, nil, "x", "", ""
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("read back %+v, want %+v (exports %q)", got, want, exports)
	}
}

// A template's values become the defaults, each converted to its path's type,
// in one publication the validators judge; a key no registration takes, a value
// its path refuses and a document that does not parse leave the defaults as
// they were
func TestTemplateValuesBecomeTheDefaults(t *testing.T) {
	c := documentConfig(t)
	read := func() string {
		buffer, _ := c.Get("audio.buffer_ms")
		sfx, _ := c.Get("play.sfx")
		source, _ := c.SourceOf("audio.buffer_ms")
		return fmt.Sprintf("%#v %v %s", buffer, sfx, source)
	}
	if got := read(); got != "50 true default" {
		t.Fatalf("the template's defaults read %s", got)
	}
	for _, tc := range []struct {
		doc, text string
		kind      error
	}{
		{"nope = 1\n[play]\nsfx_volme = 1\n", `template: unknown keys "nope" (line 1), "play.sfx_volme" (line 3)`, ErrPathNotRegistered},
		{"[audio]\nbuffer_ms = \"fifty\"\n", "template: audio.buffer_ms, line 2: " + wholeInt, ErrTypeMismatch},
		{"play = 1\n", "template: play, line 1: takes a table", ErrTypeMismatch},
		{"cell = [", "template: failed to parse TOML: unexpected value token EOF at line 1", ErrDecode},
		{"[play]\nsfx_volume = 3\n", "play.sfx_volume: is not 0 to 1", ErrValidation},
	} {
		if err := c.SetTemplate([]byte(tc.doc)); !errors.Is(err, tc.kind) || fmt.Sprint(err) != tc.text || read() != "50 true default" {
			t.Errorf("SetTemplate(%q): %v, want %q under %v; the defaults read %s", tc.doc, err, tc.text, tc.kind, read())
		}
	}
	mustNoError(t, c.SetTemplate([]byte("[audio]\n# more\nbuffer_ms = 60\n")))
	if out, _, err := c.Upgrade(nil); err != nil || string(out) != "[audio]\n# more\nbuffer_ms = 60\n" || read() != "60 true default" {
		t.Errorf("under a second template the defaults read %s and nothing upgrades to %q, %v", read(), out, err)
	}
	mustNoError(t, c.SetTemplate(nil))
	if out, changes, err := c.Upgrade(nil); err != nil || len(out) != 0 || len(changes) != 0 || read() != "60 true default" {
		t.Errorf("with the template taken away the defaults read %s and nothing upgrades to %q, %v, %v", read(), out, changes, err)
	}
	if _, err := NewBuilder().WithTarget(&docSettings{}).WithTemplate([]byte("nope = 1\n")).WithArgs(nil).Build(); !errors.Is(err, ErrPathNotRegistered) {
		t.Errorf("Build under a template with a key no path takes: %v", err)
	}
}

// Upgrade drops each key no registration takes, an unknown table named once,
// resets each value its type or a validator refuses, its reason matching which,
// a value where a table belongs too, and fills what the document lacks from the
// template, comments included; the rest stays byte for byte, the changes come
// dropped, reset, added, and upgrading the result changes nothing
func TestUpgradeDropsResetsAndFills(t *testing.T) {
	c := documentConfig(t)
	mustNoError(t, c.Set("play.sfx_volume", 0.9)) // the document's own value is judged, not the one that masks it
	old := "# my notes\ncell = 12 # wide\nstray = 1 # top-level stray\n\n[paths]\n\"dotted.key\" = 2\n\n# an old table\n[journal]\ncompress = \"yes\"\n[journal.more]\nx = 1\n\n" +
		"[audio]\nbuffer_ms = \"fifty\"\n\n# play\n[play]\nsfx = true # keep me\nsfx_volme = 0.2 # quiet please\nsfx_volume = 7.5\n# the pair\nslowest = 30\nfastest = 10\n"
	want := "# my notes\ncell = 12 # wide\n\n[paths]\n# where content lives\nroot = \"\"\n\n" +
		"[audio]\n# 0 or 10 to 200\nbuffer_ms = 50\n\n# play\n[play]\nsfx = true # keep me\n# 0 to 1\nsfx_volume = 0.5\n# the beat range\nslowest = 7\nfastest = 27\n"
	wantChanges := `dropped journal <nil>; dropped paths."dotted.key" <nil>; dropped play.sfx_volme <nil>; dropped stray <nil>; ` +
		"reset audio.buffer_ms " + wholeInt + " (a type's); reset play.fastest " + errBeats.Error() + " (a validator's); reset play.sfx_volume is not 0 to 1 (a validator's); " +
		"reset play.slowest " + errBeats.Error() + " (a validator's); added paths.root <nil>; "
	list := func(changes []Change) (text string) { // each with the kind its reason matches
		for _, change := range changes {
			text += fmt.Sprintf("%s %s %v", change.Kind, change.Path, change.Err)
			for kind, whose := range map[error]string{ErrTypeMismatch: " (a type's)", ErrValidation: " (a validator's)"} {
				if errors.Is(change.Err, kind) {
					text += whose
				}
			}
			text += "; "
		}
		return text
	}
	out, changes, err := c.Upgrade([]byte(old))
	if err != nil || string(out) != want || list(changes) != wantChanges {
		t.Fatalf("upgraded, %v:\n%s\nwant\n%s\nchanges %s\nwant    %s", err, out, want, list(changes), wantChanges)
	}
	if again, changes, err := c.Upgrade(out); err != nil || string(again) != want || changes != nil {
		t.Errorf("upgraded again, %v: %s\n%s", err, list(changes), again)
	}
	// A pair the validators take together stays, whatever each is beside the other's default
	if out, changes, err := c.Upgrade([]byte("[play]\nslowest = 30\nfastest = 35\n")); err != nil || !strings.HasSuffix(string(out), "slowest = 30\nfastest = 35\n") || strings.Contains(list(changes), "reset") {
		t.Errorf("a valid pair, %v: %s\n%s", err, list(changes), out)
	}
	// A reset table comes back from the template, and its keys are not named as added
	if out, changes, err := c.Upgrade([]byte("play = 5\ncell = 1\n")); err != nil || list(changes) != "reset play takes a table (a type's); added audio.buffer_ms <nil>; added paths.root <nil>; " ||
		!strings.HasPrefix(string(out), "cell = 1\n") || !strings.HasSuffix(string(out), "# the beat range\nslowest = 7\nfastest = 27\n") {
		t.Errorf("a value where a table belongs, %v: %s\n%s", err, list(changes), out)
	}
	if out, changes, err := c.Upgrade([]byte("cell = [")); !errors.Is(err, ErrDecode) || out != nil || changes != nil {
		t.Errorf("a document that does not parse: %q, %v, %v", out, changes, err)
	}
}

// The validators run on the document's own values until they pass, each round
// resetting what their KeyErrors name: the path, those under it, the one it
// lies in. A round that resets nothing ends the upgrade with their error.
func TestUpgradeResetsWhatTheValidatorsName(t *testing.T) {
	type C struct {
		A, B  int
		Play  struct{ X, Y int }
		Hosts []struct{ Name string }
	}
	doc := "A = 1\nB = 2\n\n[Play]\nX = 3\nY = 4\n\n[[Hosts]]\nName = \"h\"\n"
	refuse := func(paths ...string) error {
		var refused []error
		for _, path := range paths {
			refused = append(refused, &KeyError{Path: path, Err: errors.New("no")})
		}
		return fmt.Errorf("refused: %w", errors.Join(refused...))
	}
	set := func(c *Config, path string) bool { source, _ := c.SourceOf(path); return source == SourceFile }
	for name, tc := range map[string]struct {
		validate func(c *Config) error
		reset    string
		rounds   int
		fails    bool
	}{
		"one of a pair a round": {func(c *Config) error { // names A while it is set, then B
			if set(c, "A") {
				return refuse("A")
			}
			if set(c, "B") {
				return refuse("B")
			}
			return nil
		}, "A B", 3, false},
		"a table of paths": {func(c *Config) error {
			if set(c, "Play.X") || set(c, "Play.Y") {
				return refuse("Play")
			}
			return nil
		}, "Play.X Play.Y", 2, false},
		"an element of a path's list": {func(c *Config) error {
			if set(c, "Hosts") {
				return refuse("Hosts[0].Name", "Hosts.Name")
			}
			return nil
		}, "Hosts", 2, false},
		"every path, always":         {func(c *Config) error { return refuse("A", "B", "Play.X", "Play.Y", "Hosts") }, "", 2, true},
		"a path that holds no value": {func(c *Config) error { return refuse("Play.Z", "C") }, "", 1, true},
		"no path at all":             {func(c *Config) error { return errors.New("refused: no") }, "", 1, true},
	} {
		rounds := 0
		c, err := NewBuilder().WithTarget(&C{}).WithArgs(nil).WithValidator(func(c *Config) error {
			if c.Document() == nil {
				return nil // Build's own publication
			}
			rounds++
			return tc.validate(c)
		}).Build()
		mustNoError(t, err)
		out, changes, err := c.Upgrade([]byte(doc))
		var reset []string
		for _, change := range changes {
			if reset = append(reset, change.Path); change.Kind != ChangeReset || fmt.Sprint(change.Err) != "no" {
				t.Errorf("%s: %+v", name, change)
			}
		}
		if strings.Join(reset, " ") != tc.reset || rounds != tc.rounds {
			t.Errorf("%s: reset %v in %d rounds, want %q in %d", name, reset, rounds, tc.reset, tc.rounds)
		}
		if tc.fails != (err != nil) || tc.fails && (!errors.Is(err, ErrValidation) || !strings.HasPrefix(err.Error(), "refused: ") || out != nil) {
			t.Errorf("%s: %v, %q", name, err, out)
		}
	}
}

// keysTemplate ships keys, an open table in keysConfig, and more, a map that is none
const keysTemplate = "[keys]\n# left\nh = \"left\"\nspace = \"fire\"\nj = \"down\"\n\n[more]\na = \"1\"\n"

// keysConfig is a Config whose keys table is open: a key in either case is one,
// and one starting with x none it takes. Its validator refuses the value "bad".
func keysConfig(t *testing.T, with ...func(*Builder) *Builder) *Config {
	t.Helper()
	type C struct {
		Keys map[string]string `toml:"keys"`
		More map[string]string `toml:"more"`
	}
	b := NewBuilder().WithTarget(&C{}).WithTemplate([]byte(keysTemplate)).WithArgs(nil).
		WithOpenTable("keys", func(k string) (string, bool) { return strings.ToLower(k), !strings.HasPrefix(k, "x") }).
		WithTypedValidator(func(c *C) error {
			var refused []error
			for _, k := range slices.Sorted(maps.Keys(c.Keys)) {
				if c.Keys[k] == "bad" {
					refused = append(refused, &KeyError{Path: toml.Key{"keys", k}.String(), Err: errors.New("bad")})
				}
			}
			return errors.Join(refused...)
		})
	for _, option := range with {
		b = option(b)
	}
	c, err := b.Build()
	mustNoError(t, err)
	return c
}

// A value of an open table that its type or a validator refuses, the key named
// as UnknownKeys spells one, goes alone, the rest of the table staying: reset
// where the fill brings the template's value back, in any spelling, else
// dropped with its reason, as where the document holds the key otherwise spelled
func TestAnOpenTableLosesARefusedKeyAlone(t *testing.T) {
	c := keysConfig(t)
	doc := "[keys]\nh = \"bad\" # mine\nz = \"left\"\nt = { a = 1 }\n\"/\" = \"bad\"\nSPACE = \"bad\"\nJ = \"down\"\nj = \"bad\"\n"
	out, changes, err := c.Upgrade([]byte(doc))
	var said []string
	for _, change := range changes {
		said = append(said, fmt.Sprintf("%s %s %v %v", change.Kind, change.Path, change.Err, errors.Is(change.Err, ErrTypeMismatch)))
	}
	want := []string{`dropped keys."/" bad false`, "dropped keys.j bad false", "dropped keys.t takes text true", "reset keys.SPACE bad false", "reset keys.h bad false", "added more.a <nil> false"}
	if err != nil || !slices.Equal(said, want) {
		t.Fatalf("changes %q, %v, want %q:\n%s", said, err, want, out)
	}
	if wantOut := "[keys]\n# left\nh = \"left\"\nspace = \"fire\"\nz = \"left\"\nJ = \"down\"\n\n[more]\na = \"1\"\n"; string(out) != wantOut {
		t.Errorf("upgraded to\n%s\nwant\n%s", out, wantOut)
	}
	if again, changes, err := c.Upgrade(out); err != nil || changes != nil || string(again) != string(out) {
		t.Errorf("upgraded again, %v, %v:\n%s", changes, err, again)
	}
}

// Upgrade fills an open table key by key: each key of the template's table that
// the document's holds in no spelling comes in, with its comments, joining a
// table written inline on its line; a map that is no open table stays whole
func TestAnOpenTableIsFilledKeyByKey(t *testing.T) {
	c := keysConfig(t)
	for doc, want := range map[string]string{
		"[keys]\nH = \"up\" # mine\n\n[more]\nb = \"2\"\n": "[keys]\nspace = \"fire\"\nj = \"down\"\nH = \"up\" # mine\n\n[more]\nb = \"2\"\n",
		"keys = { z = \"x\" } # mine\nmore = {}\n":         "keys = { z = \"x\", h = \"left\", j = \"down\", space = \"fire\" } # mine\nmore = {}\n",
	} {
		out, changes, err := c.Upgrade([]byte(doc))
		if err != nil || string(out) != want || len(changes) == 0 || changes[0].Kind != ChangeAdded {
			t.Errorf("%q upgraded to %q, %v, %v; want %q", doc, out, changes, err, want)
		}
	}
}

// A key an open table's function refuses is unknown: a load lists it and leaves
// it out of the table, StrictKeys refuses it, Upgrade drops it, and a template
// holding one is refused
func TestAKeyAnOpenTableDoesNotTakeIsUnknown(t *testing.T) {
	doc, m := "[keys]\nh = \"up\"\nxq = \"down\"\n", &memStore{}
	mustNoError(t, m.Store([]byte(doc)))
	c := keysConfig(t)
	mustNoError(t, c.LoadStore(m))
	if keys, _ := c.Get("keys"); fmt.Sprint(keys) != "map[h:up]" || !slices.Equal(c.UnknownKeys(SourceFile), []string{"keys.xq"}) {
		t.Errorf("loaded keys %v, unknown %q", keys, c.UnknownKeys(SourceFile))
	}
	if err := keysConfig(t, (*Builder).WithStrictKeys).LoadStore(m); !errors.Is(err, ErrValidation) || !strings.HasSuffix(err.Error(), `unknown key "keys.xq", line 3`) {
		t.Errorf("under StrictKeys: %v", err)
	}
	if _, changes, err := c.Upgrade([]byte(doc)); err != nil || len(changes) == 0 || changes[0] != (Change{Kind: ChangeDropped, Path: "keys.xq"}) {
		t.Errorf("upgraded: %v, %v", changes, err)
	}
	if err := c.SetTemplate([]byte("[keys]\nxa = \"1\"\n")); !errors.Is(err, ErrPathNotRegistered) {
		t.Errorf("a template the table does not take: %v", err)
	}
}

// WithOpenTable marks a map: another type at the path fails Build, or the
// registration after it
func TestOnlyAMapIsAnOpenTable(t *testing.T) {
	type C struct {
		N int `toml:"n"`
	}
	if _, err := NewBuilder().WithTarget(&C{}).WithOpenTable("n", nil).WithArgs(nil).Build(); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("Build: %v", err)
	}
	c, err := NewBuilder().WithOpenTable("m", nil).WithArgs(nil).Build()
	mustNoError(t, err)
	if err := c.Register("m", 1); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("Register: %v", err)
	}
	mustNoError(t, c.Register("m", map[string]any{}))
}

// LoadUpgraded loads a store's document as Upgrade leaves it and writes
// nothing, the bytes the store holds counting as loaded; WriteUpgrade stores
// that text, only when it differs, and loads nothing
func TestUpgradeLoadsAndWritesApart(t *testing.T) {
	c, m := documentConfig(t, (*Builder).WithStrictKeys), &memStore{}
	if _, err := c.LoadUpgraded(m); !errors.Is(err, ErrConfigNotFound) {
		t.Errorf("LoadUpgraded of a store that holds nothing: %v", err)
	}
	if changes, err := c.WriteUpgrade(m); err != nil || changes != nil || m.held {
		t.Errorf("WriteUpgrade of a store that holds nothing: %v, %v, stored %v", changes, err, m.held)
	}
	old := "cell = 12\nstray = 1\n\n[play]\nsfx_volume = 7.5\n"
	mustNoError(t, m.Store([]byte(old)))
	upgraded, _, err := c.Upgrade([]byte(old))
	mustNoError(t, err)
	changes, err := c.LoadUpgraded(m)
	cell, _ := c.Get("cell")
	volume, _ := c.Get("play.sfx_volume")
	if err != nil || len(changes) != 7 || changes[0] != (Change{Kind: ChangeDropped, Path: "stray"}) || cell != int64(12) || volume != 0.5 {
		t.Errorf("LoadUpgraded: %v, %v; cell %v, volume %v", changes, err, cell, volume)
	}
	if string(m.data) != old || m.stores != 1 || string(c.Document()) != string(upgraded) || c.sum != digestOf([]byte(old)) || c.UnknownKeys(SourceFile) != nil {
		t.Errorf("LoadUpgraded left the store %q and the document %q, unknown %v", m.data, c.Document(), c.UnknownKeys(SourceFile))
	}
	mustNoError(t, c.Set("cell", 3.0))
	if written, err := c.WriteUpgrade(m); err != nil || !reflect.DeepEqual(written, changes) || string(m.data) != string(upgraded) || m.stores != 2 || c.sum != digestOf([]byte(old)) {
		t.Errorf("WriteUpgrade: %v, %v; the store holds %q after %d stores", written, err, m.data, m.stores)
	}
	if written, err := c.WriteUpgrade(m); err != nil || written != nil || m.stores != 2 {
		t.Errorf("WriteUpgrade of an upgraded document: %v, %v, %d stores", written, err, m.stores)
	}
	mustNoError(t, m.Store([]byte("cell = [")))
	_, loadErr := c.LoadUpgraded(m)
	_, writeErr := c.WriteUpgrade(m)
	if !errors.Is(loadErr, ErrDecode) || !errors.Is(writeErr, ErrDecode) || string(m.data) != "cell = [" || string(c.Document()) != string(upgraded) || c.refused != digestOf(m.data) {
		t.Errorf("a document that does not parse: %v, %v; the store holds %q", loadErr, writeErr, m.data)
	}
}

// upgradeSettings stands for a program's settings in the tests of the upgrade
// options: listen was bind, limits.rate was rate, limits.labels was the table
// tags and hosts was old.addr
type upgradeSettings struct {
	Listen string `toml:"listen"`
	Limits struct {
		Rate   int               `toml:"rate"`
		Labels map[string]string `toml:"labels"`
	} `toml:"limits"`
	Hosts []struct {
		Name string `toml:"name"`
	} `toml:"hosts"`
}

var upgradeRenames = map[string]string{"bind": "listen", "rate": "limits.rate", "tags": "limits.labels", "old.addr": "hosts"}

// upgradeConfig is a Config of upgradeSettings under opts
func upgradeConfig(t testing.TB, opts UpgradeOptions) *Config {
	t.Helper()
	c, err := NewBuilder().WithTarget(&upgradeSettings{}).WithArgs(nil).WithUpgradeOptions(opts).Build()
	mustNoError(t, err)
	return c
}

// said lists changes, each as its kind, its path, the key it was renamed from
// and its reason
func said(changes []Change) (text string) {
	for _, change := range changes {
		text += string(change.Kind) + " " + change.Path
		if change.From != "" {
			text += " from " + change.From
		}
		if change.Err != nil {
			text += " (" + change.Err.Error() + ")"
		}
		text += "; "
	}
	return text
}

// Under KeepUnknown a key no registration takes stays where it is, its comments
// too, and is told kept, a table once and in UnknownKeys' order; a load lists
// it. A refused value is reset all the same, and a key that goes with it is not
// told kept. The options stay with a clone, and the zero ones drop again.
func TestUpgradeKeepsAKeyNoPathTakes(t *testing.T) {
	c := upgradeConfig(t, UpgradeOptions{KeepUnknown: true})
	old := "# mine\nlisten = 5 # refused\n# a typo\nlistn = \":80\" # kept\n\n# old\n[journal]\nk = 1\n\n[[hosts]]\nname = \"a\"\nnmae = \"b\" # in a list's table\n"
	want := strings.Replace(old, "# mine\nlisten = 5 # refused\n", "", 1)
	const kept = "kept hosts[0].nmae; kept journal; kept listn; "
	out, changes, err := c.Upgrade([]byte(old))
	if err != nil || string(out) != want || said(changes) != kept+"reset listen (takes text); " {
		t.Fatalf("upgraded, %v: %s\n%s\nwant\n%s", err, said(changes), out, want)
	}
	if again, changes, err := c.Clone().Upgrade(out); err != nil || string(again) != want || said(changes) != kept {
		t.Errorf("a clone upgrades the result, %v: %s\n%s", err, said(changes), again)
	}
	m := holding(old)
	if changes, err := c.LoadUpgraded(m); err != nil || !strings.HasPrefix(said(changes), kept) ||
		!slices.Equal(c.UnknownKeys(SourceFile), []string{"hosts[0].nmae", "journal", "listn"}) || string(c.Document()) != want {
		t.Errorf("LoadUpgraded: %s, %v; unknown keys %q", said(changes), err, c.UnknownKeys(SourceFile))
	}
	if changes, err := c.WriteUpgrade(m); err != nil || !strings.HasPrefix(said(changes), kept) || string(m.data) != want {
		t.Errorf("WriteUpgrade: %s, %v; the store holds\n%s", said(changes), err, m.data)
	}
	// The list goes whole for the name it refuses, and its tables' keys with it
	if out, changes, err := c.Upgrade([]byte("[[hosts]]\nname = 5\nnmae = \"b\"\n\n[journal]\n")); err != nil || string(out) != "[journal]\n" ||
		said(changes) != "kept journal; reset hosts (index 0: name: takes text); " {
		t.Errorf("a key under a value reset whole, %v: %s\n%s", err, said(changes), out)
	}
	mustNoError(t, c.SetUpgradeOptions(UpgradeOptions{}))
	if out, changes, err := c.Upgrade([]byte("listn = 1\n")); err != nil || len(out) != 0 || said(changes) != "dropped listn; " {
		t.Errorf("under the zero options, %v: %s\n%s", err, said(changes), out)
	}
}

// KeepUnknown beside StrictKeys contradicts itself: whichever is set second is
// refused, in Build too, and what was set stays
func TestKeepUnknownBesideStrictKeysIsRefused(t *testing.T) {
	keep := UpgradeOptions{KeepUnknown: true}
	c := upgradeConfig(t, keep)
	if err := c.SetLoadOptions(LoadOptions{StrictKeys: true}); !errors.Is(err, ErrNotConfigured) || c.options.StrictKeys {
		t.Errorf("StrictKeys after KeepUnknown: %v", err)
	}
	strict := NewWithOptions(LoadOptions{StrictKeys: true})
	if err := strict.SetUpgradeOptions(keep); !errors.Is(err, ErrNotConfigured) || strict.upgrades != nil {
		t.Errorf("KeepUnknown after StrictKeys: %v", err)
	}
	mustNoError(t, strict.SetUpgradeOptions(UpgradeOptions{Renames: map[string]string{}}))
	if _, err := NewBuilder().WithArgs(nil).WithUpgradeOptions(keep).WithStrictKeys().Build(); !errors.Is(err, ErrNotConfigured) ||
		err.Error() != "StrictKeys with KeepUnknown: a key no path takes is refused or kept, not both" {
		t.Errorf("Build with both: %v", err)
	}
}

// A key the document still holds is renamed where it stands to the path that
// took its place, its value's spelling and its comments kept, before the drop,
// the judgment and the fill: the value is judged as the path's. A document that
// sets the path too keeps it, the key then one no registration takes, as it is
// where toml refuses the rename. The changes come renamed first, by path.
func TestUpgradeRenamesAKeyToThePathThatTookItsPlace(t *testing.T) {
	drops, keeps := upgradeConfig(t, UpgradeOptions{Renames: upgradeRenames}), upgradeConfig(t, UpgradeOptions{Renames: upgradeRenames, KeepUnknown: true})
	// A value as deep as toml reads is one level deeper in an inline table: toml's own sentence
	const tooDeep = "edit refused: value nesting exceeds 1000 at line 1"
	deepest := "[tags]\na = " + strings.Repeat("[", 1000) + strings.Repeat("]", 1000) + "\n"
	for name, tc := range map[string]struct {
		doc, want, changes string
		kept               string // the result and the changes under KeepUnknown, where they differ
		keptChanges        string
	}{
		"a key, and one into a table": {
			doc:     "# where\nbind = \"0.0.0.0:80\" # all\n# how fast\nrate = 0x10 # slow\n",
			want:    "# where\nlisten = \"0.0.0.0:80\" # all\n\n[limits]\n# how fast\nrate = 0x10 # slow\n",
			changes: "renamed limits.rate from rate; renamed listen from bind; ",
		},
		"a table": {
			doc:     "# old labels\n[tags]\na = \"1\" # one\n\n[limits]\nrate = 1\n",
			want:    "# old labels\n[limits.labels]\na = \"1\" # one\n\n[limits]\nrate = 1\n",
			changes: "renamed limits.labels from tags; ",
		},
		"a key out of its table, which stays": {
			doc:         "[old]\n# it\naddr = [{ name = \"x\" }] # here\nother = 1\n",
			want:        "# it\nhosts = [{ name = \"x\" }] # here\n",
			changes:     "renamed hosts from old.addr; dropped old; ",
			kept:        "# it\nhosts = [{ name = \"x\" }] # here\n\n[old]\nother = 1\n",
			keptChanges: "renamed hosts from old.addr; kept old; ",
		},
		"a list's tables": {
			doc:     "[[old.addr]]\nname = \"q\" # c\n",
			want:    "[[hosts]]\nname = \"q\" # c\n",
			changes: "renamed hosts from old.addr; ",
		},
		"the path is set too": {
			doc:         "bind = \"a\"\nlisten = \"b\"\n",
			want:        "listen = \"b\"\n",
			changes:     "dropped bind; ",
			kept:        "bind = \"a\"\nlisten = \"b\"\n",
			keptChanges: "kept bind; ",
		},
		"the path is set to what its type refuses": { // kept, the key takes the path's place once that is reset
			doc:         "listen = 5\nbind = \"a\" # mine\n",
			want:        "",
			changes:     "dropped bind; reset listen (takes text); ",
			kept:        "listen = \"a\" # mine\n",
			keptChanges: "renamed listen from bind; reset listen (takes text); ",
		},
		"a value the path refuses": {
			doc:     "rate = \"fast\" # no\n",
			want:    "[limits]\n",
			changes: "renamed limits.rate from rate; reset limits.rate (" + wholeInt + "); ",
		},
		"a value where the path's table belongs": {
			doc:     "limits = 5\nrate = 3\n",
			want:    "[limits]\nrate = 3\n",
			changes: "renamed limits.rate from rate; reset limits (takes a table); ",
		},
		"a table into a table written inline": { // its comments above that table's line
			doc:     "# rates\nlimits = { rate = 1 } # all\n\n# old labels\n[tags]\na = \"\\u0031\" # one\n",
			want:    "# rates\n# old labels\n# one\nlimits = { rate = 1, labels.a = \"\\u0031\" } # all\n",
			changes: "renamed limits.labels from tags; ",
		},
		"a table toml would write too deep": { // not renamed, and told why
			doc:         "limits = { rate = 1 }\n\n" + deepest,
			want:        "limits = { rate = 1 }\n",
			changes:     "dropped tags (" + tooDeep + "); ",
			kept:        "limits = { rate = 1 }\n\n" + deepest,
			keptChanges: "kept tags (" + tooDeep + "); ",
		},
		"neither is set": {doc: "[limits]\nrate = 1\n", want: "[limits]\nrate = 1\n"},
	} {
		for _, keep := range []bool{false, true} {
			c, want, wantChanges := drops, tc.want, tc.changes
			if keep {
				if c = keeps; tc.kept != "" {
					want, wantChanges = tc.kept, tc.keptChanges
				}
			}
			out, changes, err := c.Upgrade([]byte(tc.doc))
			if err != nil || string(out) != want || said(changes) != wantChanges {
				t.Errorf("%s, kept %v, %v: %s\n%s\nwant %s\n%s", name, keep, err, said(changes), out, wantChanges, want)
				continue
			}
			again, changes, err := c.Upgrade(out)
			if err != nil || string(again) != want || slices.ContainsFunc(changes, func(c Change) bool { return c.Kind != ChangeKept }) {
				t.Errorf("%s, kept %v: upgraded again, %v: %s\n%s", name, keep, err, said(changes), again)
			}
		}
	}
	// The reason matches ErrFileFormat, and is the table's where the key went with one
	under := upgradeConfig(t, UpgradeOptions{Renames: map[string]string{"old.labels": "limits.labels"}})
	out, changes, err := under.Upgrade([]byte("limits = { rate = 1 }\n\n" + strings.Replace(deepest, "[tags]", "[old.labels]", 1)))
	if err != nil || string(out) != "limits = { rate = 1 }\n" || len(changes) != 1 || changes[0].Kind != ChangeDropped || changes[0].Path != "old" ||
		!errors.Is(changes[0].Err, ErrFileFormat) || fmt.Sprint(changes[0].Err) != tooDeep {
		t.Errorf("a key toml would not rename, dropped with its table, %v: %s\n%s", err, said(changes), out)
	}
	// A rename is charged by the text, not by the keys it moves: a table of 20000
	// keys goes into one written inline
	var big strings.Builder
	big.WriteString("limits = { rate = 1 }\n\n[tags]\n")
	for i := range 20000 {
		fmt.Fprintf(&big, "k%d = \"v\"\n", i)
	}
	out, changes, err = drops.Upgrade([]byte(big.String()))
	if err != nil || said(changes) != "renamed limits.labels from tags; " || !strings.HasSuffix(string(out), ", labels.k19999 = \"v\" }\n") {
		t.Errorf("a table of 20000 keys into one written inline, %v: %s", err, said(changes))
	}
	// Seven parses of it, the most a rename was measured to cost: of 64 MiB a
	// document of 1 MiB has nine renames, and a tenth is past the budget, told
	// within the time a call that spends the budget whole is given
	const spent = 3500 * time.Millisecond
	many, renames, text := New(), make(map[string]string), strings.Repeat("# "+strings.Repeat("x", 1021)+"\n", 1<<10)
	for i := range 10 {
		mustNoError(t, many.Register(fmt.Sprint("known", i), 0))
		renames[fmt.Sprint("old", i)] = fmt.Sprint("known", i)
	}
	mustNoError(t, many.SetUpgradeOptions(UpgradeOptions{Renames: renames}))
	for i := range 10 {
		if text += fmt.Sprintf("old%d = %d\n", i, i); i < 8 {
			continue
		}
		start := time.Now()
		_, changes, err := many.Upgrade([]byte(text))
		past := errors.Is(err, ErrFileFormat) && strings.HasSuffix(fmt.Sprint(err), "the document needs more edits than its size allows") && time.Since(start) < spent
		if i == 8 && (err != nil || len(changes) != 9) || i == 9 && !past {
			t.Errorf("%d renames over 1 MiB: %d made, %v in %v", i+1, len(changes), err, time.Since(start))
		}
	}
}

// A rename is charged renameCost parses of the text: as it stands, before toml
// is asked, then of what the rename added, so a text that grows is charged
// whole and one that shrinks as it stood
func TestARenameIsChargedTheTextItLeaves(t *testing.T) {
	c := upgradeConfig(t, UpgradeOptions{Renames: upgradeRenames})
	const text, longer = "tags.a = \"1\"\ntags.b = \"2\"\n", "limits.labels.a = \"1\"\nlimits.labels.b = \"2\"\n"
	const list, shorter = "old.addr = [{ name = \"x\" }]\n", "hosts = [{ name = \"x\" }]\n"
	for _, tc := range []struct {
		text string
		left int
		past bool
		held string
	}{
		{text, renameCost * len(longer), false, longer}, {text, renameCost*len(longer) - 1, true, longer}, {text, renameCost*len(text) - 1, true, text},
		{list, renameCost * len(list), false, shorter}, {list, renameCost*len(list) - 1, true, list},
	} {
		doc, err := toml.ParseDocument([]byte(tc.text))
		mustNoError(t, err)
		run := &renaming{state: c.state, doc: doc, left: budget(tc.left)}
		if err := renameKeys(run); errors.Is(err, ErrFileFormat) != tc.past || err == nil && run.left != 0 || string(doc.Bytes()) != tc.held {
			t.Errorf("%q with %d bytes left of the budget: %v, %d left\n%s", tc.text, tc.left, err, run.left, doc.Bytes())
		}
	}
}

// A validator's refusal of a key an upgrade renamed tells the line the store
// writes it on, where it still has its old name, a table that went into one
// written inline at its header. The upgrade's own judgment, of the document
// over the defaults, passes: the runtime's value refuses.
func TestARenamedKeysRefusalTellsItsOldLine(t *testing.T) {
	slow := &KeyError{Path: "limits.rate", Err: errors.New("at most 5 where all listen")}
	labeled := &KeyError{Path: "limits.labels", Err: errors.New("no labels where all listen")}
	valid := func(c *Config) error {
		rate, _ := GetTyped[int](c, "limits.rate")
		labels, _ := GetTyped[map[string]string](c, "limits.labels")
		switch listen, _ := GetTyped[string](c, "listen"); {
		case listen != "all":
		case rate > 5:
			return slow
		case len(labels) > 0:
			return labeled
		}
		return nil
	}
	c, err := NewBuilder().WithTarget(&upgradeSettings{}).WithArgs(nil).WithUpgradeOptions(UpgradeOptions{Renames: upgradeRenames}).WithValidator(valid).Build()
	mustNoError(t, err)
	mustNoError(t, c.Set("listen", "all"))
	for _, tc := range []struct {
		doc     string
		refusal *KeyError
		line    int
	}{
		{"# where\nbind = \"a\"\n\n# how fast\nrate = 9\n", slow, 5},
		{"limits = { rate = 1 }\n\n# old\n[tags]\na = \"1\"\n", labeled, 4},
	} {
		m := &Memory{}
		mustNoError(t, m.Store([]byte(tc.doc)))
		_, err = c.LoadUpgraded(m)
		told, ok := errors.AsType[*KeyError](err)
		if !ok || !errors.Is(err, tc.refusal) || told.Key != tc.refusal.Path || told.Line != tc.line {
			t.Fatalf("LoadUpgraded: %v, told %+v; want %s refused at line %d, where the store writes its old key", err, told, tc.refusal.Path, tc.line)
		}
	}
}

// A rename is checked where the options are set, in Build too: its path is
// registered, its key a path that is not, lies under none, holds none and is
// renamed to no other. One refused sets nothing: the options stay as they were.
func TestARenameIsCheckedWhenItIsSet(t *testing.T) {
	c := upgradeConfig(t, UpgradeOptions{Renames: map[string]string{"bind": "listen"}})
	for name, tc := range map[string]struct {
		renames map[string]string
		kind    error
		text    string
	}{
		"a key that is no path":          {map[string]string{"a..b": "listen"}, ErrInvalidPath, `rename "a..b" to "listen": invalid path segment ""`},
		"a path not registered":          {map[string]string{"bind": "lisen"}, ErrPathNotRegistered, `rename "bind" to "lisen": path "lisen" is not registered`},
		"a key that is a path":           {map[string]string{"hosts": "listen"}, ErrInvalidPath, `rename "hosts" to "listen": path "hosts" is registered`},
		"a key to itself":                {map[string]string{"listen": "listen"}, ErrInvalidPath, `rename "listen" to "listen": path "listen" is registered`},
		"a key under a path":             {map[string]string{"limits.labels.x": "listen"}, ErrInvalidPath, `rename "limits.labels.x" to "listen": overlapping registration "limits.labels.x" and "limits.labels"`},
		"a key that holds a path":        {map[string]string{"limits": "hosts"}, ErrInvalidPath, `rename "limits" to "hosts": overlapping registration "limits" and "limits.labels"`},
		"two keys to one path":           {map[string]string{"bind": "listen", "addr": "listen"}, ErrInvalidPath, `rename "bind" to "listen": "addr" is renamed to it too`},
		"the first refused in key order": {map[string]string{"z": "nope", "a": "nope"}, ErrPathNotRegistered, `rename "a" to "nope": path "nope" is not registered`},
	} {
		for range 8 { // the same refusal every run
			before := c.upgrades
			if err := c.SetUpgradeOptions(UpgradeOptions{KeepUnknown: true, Renames: tc.renames}); !errors.Is(err, tc.kind) || fmt.Sprint(err) != tc.text || c.upgrades != before {
				t.Fatalf("%s: %v, want %q under %v", name, err, tc.text, tc.kind)
			}
		}
		if _, err := NewBuilder().WithTarget(&upgradeSettings{}).WithArgs(nil).WithUpgradeOptions(UpgradeOptions{Renames: tc.renames}).Build(); !errors.Is(err, tc.kind) || fmt.Sprint(err) != tc.text {
			t.Errorf("%s, at Build: %v", name, err)
		}
	}
	renames := map[string]string{"rate": "limits.rate"}
	mustNoError(t, c.SetUpgradeOptions(UpgradeOptions{Renames: renames}))
	renames["bind"] = "nope" // the caller's map is its own again
	if out, changes, err := c.Upgrade([]byte("bind = \"a\"\nrate = 2\n")); err != nil || string(out) != "[limits]\nrate = 2\n" || said(changes) != "renamed limits.rate from rate; dropped bind; " {
		t.Errorf("a later set replaces the options whole, %v: %s\n%s", err, said(changes), out)
	}
}

// upgradeDocument is a generated document of upgradeSettings: its settings, the
// old keys and keys no path takes, each statement under comments of its own
type upgradeDocument struct {
	text    string
	unknown map[string][]string // by each key no path takes, as UnknownKeys names it, the lines that are its own
	marks   map[string][]string // by each old key, the marks of the comments that are its own
	refused bool                // a table of hosts holds a name its type refuses
}

func generateUpgradeDocument(r *rand.Rand) upgradeDocument {
	d := upgradeDocument{unknown: make(map[string][]string), marks: make(map[string][]string)}
	var text strings.Builder
	n, hosts := 0, 0
	mark := func() string { n++; return fmt.Sprint("m", n) }
	pick := func(texts ...string) string { return texts[r.IntN(len(texts))] }
	// write puts statement, by coin under a comment of its own and with one on its line
	write := func(statement string) (lines, marks []string) {
		if r.IntN(3) == 0 {
			text.WriteString("\n")
		}
		if r.IntN(2) == 0 {
			marks = append(marks, mark())
			lines = append(lines, "# "+marks[0]+"\n")
		}
		if r.IntN(2) == 0 {
			marks = append(marks, mark())
			statement += " # " + marks[len(marks)-1]
		}
		lines = append(lines, statement+"\n")
		text.WriteString(strings.Join(lines, ""))
		return lines, marks
	}
	stray := func(in, under string) {
		name := in + "zz" + mark()
		lines, _ := write(strings.TrimPrefix(name, in) + " = " + pick("1", `"x"`, "[1, 2]"))
		if under == "" {
			under = name
		}
		d.unknown[under] = append(d.unknown[under], lines...)
	}
	old := func(from, statement string) {
		_, marks := write(statement)
		d.marks[from] = append(d.marks[from], marks...)
	}
	if r.IntN(2) == 0 {
		write("listen = " + pick(`":80"`, `"\u0061"`, "5"))
	}
	if r.IntN(2) == 0 {
		old("bind", "bind = "+pick(`"0.0.0.0:80"`, `"\u0062"`, "7"))
	}
	if r.IntN(2) == 0 {
		old("rate", "rate = "+pick("5", "0x10", `"fast"`))
	}
	for range r.IntN(3) {
		stray("", "")
	}
	var tables []func()
	switch r.IntN(6) {
	case 0:
	case 1:
		write("limits = 5")
	case 2:
		write("limits = { " + pick("", "rate = 1", "rate = true", `labels = { a = "1" }`) + " }")
	default:
		tables = append(tables, func() {
			write("[limits]")
			if r.IntN(2) == 0 {
				write("rate = " + pick("1", "9", `"x"`))
			}
			for range r.IntN(2) {
				stray("limits.", "")
			}
		})
		if r.IntN(3) == 0 {
			tables = append(tables, func() {
				write("[limits.labels]")
				write("a = " + pick(`"1"`, "2"))
			})
		}
	}
	if r.IntN(2) == 0 {
		tables = append(tables, func() {
			old("tags", "[tags]")
			for i := range r.IntN(3) {
				old("tags", fmt.Sprintf("k%d = %s", i, pick(`"v"`, `"\u0077"`, "3")))
			}
		})
	}
	if r.IntN(2) == 0 {
		tables = append(tables, func() {
			d.unknown["old"], _ = write("[old]")
			if r.IntN(3) > 0 {
				old("old.addr", "addr = "+pick(`[{ name = "x" }]`, `[{ name = "y" }, { name = "z" }]`, `[{ name = 5 }]`, `"w"`))
			}
			for range r.IntN(2) {
				stray("old.", "old")
			}
		})
	}
	for range r.IntN(3) {
		tables = append(tables, func() {
			write("[[hosts]]")
			name := pick(`"a"`, `"b"`, "5")
			d.refused = d.refused || name == "5"
			write("name = " + name)
			if r.IntN(2) == 0 {
				stray(fmt.Sprintf("hosts[%d].", hosts), "")
			}
			hosts++
		})
	}
	for range r.IntN(2) {
		tables = append(tables, func() {
			name := "tt" + mark()
			d.unknown[name], _ = write("[" + name + "]")
			stray(name+".", name)
		})
	}
	r.Shuffle(len(tables), func(i, j int) { tables[i], tables[j] = tables[j], tables[i] })
	for _, table := range tables {
		table()
	}
	d.text = text.String()
	return d
}

// Under KeepUnknown, over generated documents with and without renames: every
// key no path takes is told kept, but one that goes with a list reset whole;
// each key told kept is one the result holds, its own lines as they were; and
// upgrading the result tells the same keys kept, and nothing else
func TestUpgradeKeepsEveryLineOfAKeyItKeeps(t *testing.T) {
	plain, renaming := upgradeConfig(t, UpgradeOptions{KeepUnknown: true}), upgradeConfig(t, UpgradeOptions{KeepUnknown: true, Renames: upgradeRenames})
	for seed := range uint64(600) {
		r := rand.New(rand.NewPCG(seed, 11))
		d, c := generateUpgradeDocument(r), plain
		if seed%2 == 1 {
			c = renaming
		}
		out, changes, err := c.Upgrade([]byte(d.text))
		if err != nil {
			t.Fatalf("seed %d: %v\n%s", seed, err, d.text)
		}
		var kept []string
		for _, change := range changes {
			if change.Kind == ChangeKept {
				kept = append(kept, change.Path)
			}
		}
		for name, lines := range d.unknown {
			if gone := d.refused && strings.HasPrefix(name, "hosts["); slices.Contains(kept, name) == gone {
				t.Fatalf("seed %d: %q is not among the kept %q, or went with hosts and is\n%s", seed, name, kept, d.text)
			} else if gone {
				continue
			}
			for _, line := range lines {
				if !strings.Contains("\n"+string(out), "\n"+line) {
					t.Fatalf("seed %d: %q was kept without its line %q\n%s\nupgraded to\n%s", seed, name, line, d.text, out)
				}
			}
		}
		loaded := upgradeConfig(t, UpgradeOptions{})
		if err := loaded.LoadStore(holding(string(out))); err != nil || !slices.Equal(loaded.UnknownKeys(SourceFile), kept) {
			t.Fatalf("seed %d: kept %q, and the result holds %q, %v\n%s\nupgraded to\n%s", seed, kept, loaded.UnknownKeys(SourceFile), err, d.text, out)
		}
		again, changes, err := c.Upgrade(out)
		if err != nil || string(again) != string(out) || len(changes) != len(kept) {
			t.Fatalf("seed %d: the result upgrades with %s, %v\n%s\nto\n%s", seed, said(changes), err, out, again)
		}
		for i, change := range changes { // toml refuses no rename of these: none is kept with a reason
			if change.Kind != ChangeKept || change.Path != kept[i] || change.Err != nil {
				t.Fatalf("seed %d: the result upgrades with %s, having kept %q", seed, said(changes), kept)
			}
		}
	}
}

// A rename, over generated documents: a key the document sets, and whose path
// it does not, is renamed, a table into a table written inline too; the path
// then holds the key's value, with every comment that was the key's own, unless
// its type refuses it; and upgrading the result changes nothing
func TestARenameCarriesTheValueAndItsComments(t *testing.T) {
	drops, keeps := upgradeConfig(t, UpgradeOptions{Renames: upgradeRenames}), upgradeConfig(t, UpgradeOptions{Renames: upgradeRenames, KeepUnknown: true})
	renames := 0
	for seed := range uint64(600) {
		r := rand.New(rand.NewPCG(seed, 12))
		d, c := generateUpgradeDocument(r), drops
		if seed%2 == 1 {
			c = keeps
		}
		before, _ := toml.NewParser([]byte(d.text)).Parse()
		out, changes, err := c.Upgrade([]byte(d.text))
		if err != nil {
			t.Fatalf("seed %d: %v\n%s", seed, err, d.text)
		}
		after, _ := toml.NewParser(out).Parse()
		for from, to := range upgradeRenames {
			was, set := heldAt(before, from)
			_, taken := heldAt(before, to)
			resets := 0 // of the path: its own value first, where it held one, then the key's
			for _, change := range changes {
				if change.Kind == ChangeReset && change.Path == to {
					resets++
				}
			}
			// A key kept beside its path takes the path's place once that is reset
			want := set && (!taken || c == keeps && resets > 0)
			if renamed := slices.Contains(changes, Change{Kind: ChangeRenamed, Path: to, From: from}); renamed != want {
				t.Fatalf("seed %d: %s renamed to %s: %v, want %v\n%s\nupgraded with %s to\n%s", seed, from, to, renamed, want, d.text, said(changes), out)
			}
			now, held := heldAt(after, to)
			if !want {
				continue
			}
			if renames++; taken && resets == 2 || !taken && resets == 1 {
				if held {
					t.Fatalf("seed %d: %s was reset and is still set\n%s\nupgraded to\n%s", seed, to, d.text, out)
				}
				continue
			}
			if !held || !reflect.DeepEqual(now, was) {
				t.Fatalf("seed %d: %s held %v and %s holds %v\n%s\nupgraded with %s to\n%s", seed, from, was, to, now, d.text, said(changes), out)
			}
			for _, mark := range d.marks[from] {
				if !strings.Contains(string(out), "# "+mark+"\n") {
					t.Fatalf("seed %d: %s went to %s without its comment %s\n%s\nupgraded to\n%s", seed, from, to, mark, d.text, out)
				}
			}
		}
		again, changes, err := c.Upgrade(out)
		if err != nil || string(again) != string(out) || slices.ContainsFunc(changes, func(c Change) bool { return c.Kind != ChangeKept }) {
			t.Fatalf("seed %d: the result upgrades with %s, %v\n%s\nto\n%s", seed, said(changes), err, out, again)
		}
	}
	if renames < 300 {
		t.Errorf("%d renames were made over the documents: the generator writes too few old keys", renames)
	}
}

// Persist writes the runtime values set since the last one and nothing else:
// a value that reads the same stays as written, the rest of the file byte for
// byte, and a command-line or environment value never reaches it, even where
// it masks. No source changes, and with nothing owed no store is touched.
func TestPersistWritesWhatTheProgramChanged(t *testing.T) {
	c, m := documentConfig(t), holding("# mine\ncell = 0 # zoom\n\n[play]\n# loud\nsfx_volume = 0.25\nother = 1 # not ours\n")
	loaded := string(m.data)
	mustNoError(t, c.LoadStore(m))
	mustNoError(t, c.Persist(m))
	if m.loads != 1 || m.stores != 0 {
		t.Fatalf("with nothing set, Persist made %d loads and %d stores", m.loads-1, m.stores)
	}
	t.Setenv("DOC_PATHS_ROOT", "/env")
	mustNoError(t, c.LoadEnv("DOC_"))
	mustNoError(t, c.LoadCLI([]string{"--play.sfx=false", "--audio.buffer_ms=100"}))
	mustNoError(t, c.SetPrecedence(SourceCLI, SourceRuntime, SourceEnv, SourceFile))
	mustNoError(t, c.SetAll(SourceRuntime, map[string]any{"cell": 0.0, "play.slowest": 30, "play.fastest": 35}))
	mustNoError(t, c.SetSource(SourceRuntime, "play.sfx_volume", 0.75))
	mustNoError(t, c.Set("audio.buffer_ms", 20)) // the command line masks it
	mustNoError(t, c.Set("paths.root", "/set"))
	mustNoError(t, c.Set("paths.root", nil)) // taken away again: nothing is owed
	mustNoError(t, c.SetSource(SourceCLI, "play.sfx", true))
	mustNoError(t, c.Persist(m))
	want := "# mine\ncell = 0 # zoom\n\n[play]\n# loud\nsfx_volume = 0.75\nother = 1 # not ours\nfastest = 35\nslowest = 30\n\n[audio]\nbuffer_ms = 20\n"
	buffer, _ := c.Get("audio.buffer_ms")
	volume, _ := c.GetSource("play.sfx_volume", SourceFile)
	if string(m.data) != want || m.unlocked != 1 || string(c.Document()) != loaded || buffer != "100" || volume != 0.25 {
		t.Fatalf("persisted, %d calls unlocked\n%s\nwant\n%s\nthe Config holds %q, buffer %v, the file's volume %v", m.unlocked, m.data, want, c.Document(), buffer, volume)
	}
	loads := m.loads
	mustNoError(t, c.Persist(m))
	for name, reset := range map[string]func() error{"Reset": c.Reset, "ResetSource": func() error { return c.ResetSource(SourceRuntime) }} {
		mustNoError(t, c.Set("cell", 9.0))
		clone := c.Clone() // holds the value, and owes nothing: the change was not its own
		mustNoError(t, reset())
		mustNoError(t, c.Persist(m))
		if mustNoError(t, clone.Persist(m)); m.loads != loads {
			t.Errorf("after %s, Persist touched the store", name)
		}
	}
	// A store that holds nothing starts as the template
	fresh := &memStore{}
	mustNoError(t, c.Set("play.sfx", false))
	mustNoError(t, c.Persist(fresh))
	if want := strings.Replace(docTemplate, "sfx = true", "sfx = false", 1); string(fresh.data) != want {
		t.Errorf("a new store holds\n%s\nwant\n%s", fresh.data, want)
	}
	if err := c.Persist(nil); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("Persist of no store: %v", err)
	}
}

// A Persist whose document does not load as its values and the defaults make
// it, or whose store fails, stores nothing and keeps all it owes, so the next
// one writes it whole
func TestFailedPersistStoresNothingAndKeepsAllPending(t *testing.T) {
	c, m := documentConfig(t), holding("[play]\nfastest = 35\n")
	mustNoError(t, c.LoadStore(m))
	mustNoError(t, c.LoadCLI([]string{"--play.fastest=40"})) // the file is judged without it
	mustNoError(t, c.SetAll(SourceRuntime, map[string]any{"cell": 3.0, "play.slowest": 30}))
	full := errors.New("the disk is full")
	for _, tc := range []struct {
		held string
		kind error
		text string
	}{
		{"[play]\nfastest = 20 # another program's\n", ErrValidation, "play.slowest: " + errBeats.Error() + "\nplay.fastest, line 2: " + errBeats.Error()},
		{"[audio]\nbuffer_ms = \"fifty\"\n", ErrTypeMismatch, "audio.buffer_ms, line 2: " + wholeInt},
		{"play = 1\n", ErrFileFormat, "key play.slowest is inside the value of play"},
		{"cell = [", ErrDecode, "failed to parse TOML: unexpected value token EOF at line 1"},
		{"[play]\nfastest = 35\n", full, "the disk is full"},
	} {
		m.data, m.storing = []byte(tc.held), nil
		if tc.kind == full {
			m.storing = func() error { return full }
		}
		stores := m.stores
		if err := c.Persist(m); !errors.Is(err, tc.kind) || fmt.Sprint(err) != tc.text || string(m.data) != tc.held || m.stores != stores {
			t.Errorf("over %q: %v, want %q under %v; the store holds %q", tc.held, err, tc.text, tc.kind, m.data)
		}
	}
	m.storing = nil
	mustNoError(t, c.Persist(m))
	if want := "cell = 3.0\n\n[play]\nfastest = 35\nslowest = 30\n"; string(m.data) != want {
		t.Errorf("the next Persist stored %q, want %q", m.data, want)
	}
	// A value no file can hold is refused at its path
	type twice struct {
		A int `toml:"x"`
		B int `toml:"x"`
	}
	mustNoError(t, c.Register("twice", twice{}))
	mustNoError(t, c.Set("twice", twice{1, 2}))
	stores := m.stores
	if key, ok := errors.AsType[*KeyError](c.Persist(m)); !ok || key.Path != "twice" || !errors.Is(c.Persist(m), ErrFileFormat) || m.stores != stores {
		t.Errorf("a value no file can hold: %v", c.Persist(m))
	}
	// An unsigned value is written up to the TOML integer range; past it, it is one to
	// every writer, a save's text starting with the file, and never echoed
	mustNoError(t, c.Unregister("twice"))
	mustNoError(t, c.Register("big", uint64(0)))
	mustNoError(t, c.Set("big", uint64(1<<63-1)))
	path := filepath.Join(t.TempDir(), "c.toml")
	mustNoError(t, c.SaveSource(path, SourceRuntime))
	if got, _ := os.ReadFile(path); !strings.Contains(string(got), "big = 9223372036854775807\n") {
		t.Errorf("the largest TOML integer saved as %q", got)
	}
	mustNoError(t, c.Set("big", uint64(1<<63)))
	for name, err := range map[string]error{"Persist": c.Persist(m), "Persist to the file": c.Persist(FileStore{Path: path}), "Save": c.Save(path), "SaveSource": c.SaveSource(path, SourceRuntime), "Dump": c.Dump()} {
		placed := name == "Persist" || name == "Dump" || strings.HasPrefix(fmt.Sprint(err), `config file "`+path+`": big: `)
		if key, ok := errors.AsType[*KeyError](err); !ok || key.Path != "big" || !errors.Is(err, ErrFileFormat) || !placed || strings.Contains(fmt.Sprint(err), "922337") {
			t.Errorf("%s of an unsigned value past int64: %v", name, err)
		}
	}
}

// A document is judged by its types and the validators alone, over the
// defaults: a required path only another source sets fails neither an Upgrade
// nor a Persist, and its value stays out of the file
func TestDocumentsAreJudgedApartFromRequiredPaths(t *testing.T) {
	type C struct {
		Token string `toml:"token" env:"DOC_TOKEN" required:"true"`
		Level string `toml:"level"`
	}
	t.Setenv("DOC_TOKEN", "secret")
	c, err := NewBuilder().WithTarget(&C{Level: "info"}).WithArgs(nil).Build()
	mustNoError(t, err)
	if out, changes, err := c.Upgrade([]byte("level = \"debug\"\n")); err != nil || changes != nil || string(out) != "level = \"debug\"\n" {
		t.Errorf("Upgrade: %q, %v, %v", out, changes, err)
	}
	m := holding("level = \"debug\"\n")
	mustNoError(t, c.Set("level", "warn"))
	if err := c.Persist(m); err != nil || string(m.data) != "level = \"warn\"\n" {
		t.Errorf("Persist: %q, %v", m.data, err)
	}
}

// A value set again while a Persist stores stays owed, so the next Persist
// writes it; and a store may read and set its Config, which holds no lock of
// its own while the store runs
func TestPersistUnmarksOnlyWhatDidNotMove(t *testing.T) {
	c, m := documentConfig(t), &memStore{}
	mustNoError(t, c.SetAll(SourceRuntime, map[string]any{"cell": 1.0, "play.sfx": false}))
	m.storing = func() error {
		if cell, _ := c.Get("cell"); cell != 1.0 {
			return fmt.Errorf("the store reads cell %v", cell)
		}
		return c.Set("cell", 2.0)
	}
	mustNoError(t, c.Persist(m))
	if !strings.Contains(string(m.data), "cell = 1.0\n") || !strings.Contains(string(m.data), "sfx = false\n") {
		t.Fatalf("the first Persist stored\n%s", m.data)
	}
	m.storing = nil
	mustNoError(t, c.Persist(m))
	loads := m.loads
	mustNoError(t, c.Persist(m))
	if !strings.Contains(string(m.data), "cell = 2.0\n") || m.stores != 2 || m.loads != loads {
		t.Errorf("after the value moved: %d stores, %d loads since\n%s", m.stores, m.loads-loads, m.data)
	}
}

// Past the edit budget, toml's parses and finds of the document, Upgrade, Persist
// and Save refuse at once instead of running long; an edit within it is made
func TestEditBudgetRefusesInsteadOfRunningLong(t *testing.T) {
	const keys = 80
	var doc strings.Builder
	c := New()
	values := make(map[string]any)
	for i := range keys { // each refused by its type, which an upgrade resets a round apiece
		fmt.Fprintf(&doc, "known%d = \"x\"\n", i)
		mustNoError(t, c.Register(fmt.Sprint("known", i), 0))
		values[fmt.Sprint("known", i)] = 1
	}
	filler := strings.Repeat("# "+strings.Repeat("x", 1021)+"\n", 1<<10)
	doc.WriteString(filler)
	mustNoError(t, c.SetAll(SourceRuntime, values))
	path := filepath.Join(t.TempDir(), "c.toml")
	writeTestFile(t, path, []byte(doc.String()), 0600)
	start := time.Now()
	_, _, upgradeErr := c.Upgrade([]byte(doc.String()))
	for name, err := range map[string]error{"Upgrade": upgradeErr, "Persist": c.Persist(FileStore{Path: path}), "Save": c.Save(path)} {
		if !errors.Is(err, ErrFileFormat) || !strings.HasSuffix(fmt.Sprint(err), "the document needs more edits than its size allows") {
			t.Errorf("%s past the budget: %v", name, err)
		}
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the refusals took %v", took)
	}
	if held, _ := os.ReadFile(path); string(held) != doc.String() {
		t.Error("a refused edit wrote the file")
	}
	// Keys no path takes go in one edit, whatever their number: 3000 over 1 MiB
	strays := strings.Builder{}
	strays.WriteString(filler + "\n")
	for i := range 3000 {
		fmt.Fprintf(&strays, "stray%d = 1\n", i)
	}
	if out, changes, err := New().Upgrade([]byte(strays.String())); err != nil || len(changes) != 3000 || strings.Contains(string(out), "stray") {
		t.Errorf("3000 keys no path takes: %d changes, %v", len(changes), err)
	}
	// A list's tables that read the same cost nothing, a nil field being no key: one
	// port of 300 tables is written
	type route struct {
		Name string `toml:"name"`
		Port int    `toml:"port"`
		Opt  *int   `toml:"opt"`
	}
	l, list := New(), filepath.Join(t.TempDir(), "l.toml")
	mustNoError(t, l.Register("routes", []route{}))
	var routes []route
	var text strings.Builder
	for i := range 300 {
		routes = append(routes, route{fmt.Sprintf("%08000d", i), i, nil})
		fmt.Fprintf(&text, "[[routes]]\nname = %q\nport = %d\n\n", routes[i].Name, i)
	}
	writeTestFile(t, list, []byte(text.String()), 0600)
	mustNoError(t, l.LoadFile(list))
	routes[150].Port = 9
	mustNoError(t, l.Set("routes", routes))
	if err := l.Persist(FileStore{Path: list}); err != nil {
		t.Errorf("one port of 300 tables: %v", err)
	}
	if got, _ := os.ReadFile(list); string(got) != strings.Replace(text.String(), "port = 150\n", "port = 9\n", 1) {
		t.Errorf("one port of 300 tables wrote\n%s", got)
	}
	// Each costs past the budget, the costliest path named: 80 keys of a table dropped
	// over 1 MiB; 12000 keys of a map walked to, one value changed; 2000 keys added to a
	// held table, each a parse of the text as it grows, or 200 after a 1 MiB each beside a
	// macro, which toml writes first; 24 tables over 1 MiB, each parsed again, a value written and a
	// table added in it; 2990 of 3000 tables dropped, each a parse
	type part struct {
		K int     `toml:"k"`
		L []route `toml:"l"`
	}
	big, labels, parts := map[string]string{}, map[string]string{}, map[string]any{}
	macro, plain, kept := map[string]string{"macro": "x"}, map[string]string{}, []route(nil)
	var metaText, bigText, partsText, routesText strings.Builder
	metaText.WriteString(doc.String() + "[meta]\n")
	for i := range keys {
		fmt.Fprintf(&metaText, "k%d = \"v\"\n", i)
	}
	for i := range 12000 {
		big[fmt.Sprint("k", i)] = "v"
		fmt.Fprintf(&bigText, "k%d = \"v\"\n", i)
	}
	big["k0"] = "changed"
	for i := range 2000 {
		labels[fmt.Sprint("l", i)] = strings.Repeat("x", 40)
	}
	for i := range 200 {
		macro[fmt.Sprint("a", i)], plain[fmt.Sprint("a", i)] = "x", "x"
	}
	macro["each"], plain["each"] = strings.Repeat("x", 1<<20), strings.Repeat("x", 1<<20)
	partsText.WriteString(doc.String())
	for i := range 24 {
		parts[fmt.Sprintf("t%02d", i)] = part{2, []route{{Name: "a"}, {Name: "b"}}}
		fmt.Fprintf(&partsText, "[t%02d]\nk = 1\n\n[[t%02d.l]]\nname = \"a\"\nport = 0\n\n", i, i)
	}
	for i := range 3000 {
		fmt.Fprintf(&routesText, "[[routes]]\nname = \"%d\"\nport = %d\n\n", i, i)
		if i < 10 {
			kept = append(kept, route{fmt.Sprint(i), i, nil})
		}
	}
	persist := func(held string, values map[string]any) (time.Duration, string, error) {
		r, file := New(), filepath.Join(t.TempDir(), "r.toml")
		writeTestFile(t, file, []byte(held), 0600)
		for path, value := range values {
			mustNoError(t, r.Register(path, value))
		}
		mustNoError(t, r.LoadFile(file))
		mustNoError(t, r.SetAll(SourceRuntime, values))
		start := time.Now()
		err := r.Persist(FileStore{Path: file})
		after, _ := os.ReadFile(file)
		return time.Since(start), string(after), err
	}
	for _, tc := range []struct {
		held, costliest string
		values          map[string]any
	}{
		{metaText.String(), "meta", map[string]any{"meta": map[string]string{"mine": "1"}}},
		{"[big]\n" + bigText.String(), "big", map[string]any{"big": big}},
		{"[labels]\nl0 = \"x\"\n", "labels", map[string]any{"a": 1, "labels": labels}},
		{"[labels]\nl0 = \"x\"\n", "labels", map[string]any{"labels": macro}},
		{partsText.String(), "", parts}, // as costly each
		{routesText.String(), "routes", map[string]any{"routes": kept}},
	} {
		if took, after, err := persist(tc.held, tc.values); !strings.HasSuffix(fmt.Sprint(err), tc.costliest+": the document needs more edits than its size allows") || took > time.Second || after != tc.held {
			t.Errorf("%v past the budget: %v in %v", slices.Sorted(maps.Keys(tc.values)), err, took)
		}
	}
	// Without a macro, toml writes each in its sorted place, after the 200: made
	if _, _, err := persist("[labels]\nl0 = \"x\"\n", map[string]any{"labels": plain}); err != nil {
		t.Errorf("200 keys, then a 1 MiB each: %v", err)
	}
}

// Upgrade keeps what it should, over generated documents: each known key's
// valid value and the comments that are its own stay as written, each unknown
// key and refused value goes with its own, the changes name every one, and the
// result loads under StrictKeys as the values expected and upgrades to itself
func TestUpgradeKeepsWhatItShould(t *testing.T) {
	c, strict := documentConfig(t), documentConfig(t, (*Builder).WithStrictKeys)
	type known struct {
		table, key, standard string
		valid, refused       []string // texts its type takes, and texts it refuses
	}
	keys := []known{
		{"", "cell", "0", []string{"12", "1.5"}, []string{"true", `"wide"`}},
		{"paths", "root", `""`, []string{`"/data"`, `"~/x"`}, []string{"[1]"}},
		{"audio", "buffer_ms", "50", []string{"20", "100"}, []string{`"fifty"`, "true"}},
		{"play", "sfx", "true", []string{"false", "true"}, []string{"1", `"maybe"`}},
		{"play", "sfx_volume", "0.5", []string{"0.25", "1", "7.5"}, []string{`"loud"`}},
		{"play", "slowest", "7", []string{"5", "20", "30"}, []string{`"slow"`}},
		{"play", "fastest", "27", []string{"10", "35", "45"}, []string{"[2]"}},
	}
	marks := regexp.MustCompile(`(c|zz|q\.z|tt)\d+`)
	for seed := range uint64(400) {
		r := rand.New(rand.NewPCG(seed, 5))
		var (
			text                  strings.Builder
			dropped, reset, added []string
			n                     int
		)
		held := make(map[string]string)    // by path, the text of each value its type takes
		lines := make(map[string][]string) // by path, the lines that are its own; "" for those that stay whatever happens
		mark := func(kind string) string { n++; return fmt.Sprintf("%s%d", kind, n) }
		// write puts a statement under an optional comment of its own, with another on its line
		write := func(path, statement string) {
			if r.IntN(3) == 0 {
				text.WriteString("\n")
			}
			if r.IntN(2) == 0 {
				statement = "# " + mark("c") + "\n" + statement
			}
			if r.IntN(2) == 0 && !strings.HasSuffix(statement, "]") {
				statement += " # " + mark("c")
			}
			text.WriteString(statement + "\n")
			lines[path] = slices.AppendSeq(lines[path], strings.Lines(statement+"\n"))
		}
		var headed []func()
		for _, table := range []string{"", "paths", "audio", "play"} {
			var entries []func() (path, statement string)
			for _, k := range keys {
				if k.table != table || r.IntN(4) == 0 {
					continue
				}
				entries = append(entries, func() (string, string) {
					path := strings.TrimPrefix(k.table+"."+k.key, ".")
					if r.IntN(4) == 0 {
						reset = append(reset, path)
						return path, k.key + " = " + k.refused[r.IntN(len(k.refused))]
					}
					held[path] = k.valid[r.IntN(len(k.valid))]
					return path, k.key + " = " + held[path]
				})
			}
			for range r.IntN(3) {
				entries = append(entries, func() (string, string) {
					name := mark("zz")
					if r.IntN(4) == 0 {
						name = `"` + mark("q.z") + `"`
					}
					dropped = append(dropped, strings.TrimPrefix(table+"."+name, "."))
					return "gone", name + " = " + []string{"1", `"x"`, "[1, 2]", "{ a = 1 }"}[r.IntN(4)]
				})
			}
			r.Shuffle(len(entries), func(i, j int) { entries[i], entries[j] = entries[j], entries[i] })
			switch form := r.IntN(6); {
			case table == "":
				for _, entry := range entries {
					write(entry())
				}
			case form == 0: // not there
			case form == 1: // a value where the table belongs
				reset = append(reset, table)
				write("gone", table+" = 5")
			case form == 2: // written inline, where a key has no comment of its own
				var parts []string
				for _, entry := range entries {
					_, statement := entry()
					parts = append(parts, statement)
				}
				lines[""] = append(lines[""], "# "+mark("c")+"\n")
				text.WriteString(lines[""][len(lines[""])-1] + table + " = { " + strings.Join(parts, ", ") + " }\n")
			default:
				headed = append(headed, func() {
					write("", "["+table+"]")
					for _, entry := range entries {
						write(entry())
					}
				})
			}
		}
		for range r.IntN(3) {
			headed = append(headed, func() {
				name := mark("tt")
				dropped = append(dropped, name)
				write("gone", "["+name+"]")
				write("gone", "x = 1")
				if r.IntN(2) == 0 {
					write("gone", "["+name+".sub]")
				}
			})
		}
		r.Shuffle(len(headed), func(i, j int) { headed[i], headed[j] = headed[j], headed[i] })
		for _, table := range headed {
			table()
		}
		doc := text.String()
		// The rules, as checkDocSettings has them, over what the types left
		number := func(k known) float64 {
			v, err := strconv.ParseFloat(held[k.table+"."+k.key], 64)
			if err != nil {
				v, _ = strconv.ParseFloat(k.standard, 64)
			}
			return v
		}
		refuse := func(when bool, paths ...string) {
			for _, path := range paths {
				if _, has := held[path]; has && when {
					reset = append(reset, path)
					delete(held, path)
				}
			}
		}
		slowest, fastest := number(keys[5]), number(keys[6])
		refuse(number(keys[4]) > 1, "play.sfx_volume")
		refuse(slowest > fastest || fastest > 40, "play.slowest", "play.fastest")
		expect := ""
		for i, k := range keys {
			path := strings.TrimPrefix(k.table+"."+k.key, ".")
			if !strings.Contains(doc, k.key+" = ") && !slices.Contains(reset, k.table) {
				added = append(added, path)
			}
			if i > 0 && k.table != keys[i-1].table {
				expect += "[" + k.table + "]\n"
			}
			if value, has := held[path]; has {
				expect += k.key + " = " + value + "\n"
			} else {
				expect += k.key + " = " + k.standard + "\n"
				lines["gone"] = append(lines["gone"], lines[path]...)
				delete(lines, path)
			}
		}
		var want docSettings
		mustNoError(t, toml.Unmarshal([]byte(expect), &want))

		out, changes, err := c.Upgrade([]byte(doc))
		if err != nil {
			t.Fatalf("seed %d: %v\n%s", seed, err, doc)
		}
		got := map[ChangeKind][]string{}
		for i, change := range changes {
			got[change.Kind] = append(got[change.Kind], change.Path)
			if i > 0 && change.Kind != changes[i-1].Kind && (change.Kind == ChangeDropped || changes[i-1].Kind == ChangeAdded) {
				t.Errorf("seed %d: the changes are not dropped, reset, added: %v", seed, changes)
			}
		}
		for kind, want := range map[ChangeKind][]string{ChangeDropped: dropped, ChangeReset: reset, ChangeAdded: added} {
			if kind != ChangeDropped && !slices.IsSorted(got[kind]) {
				t.Errorf("seed %d: %s out of path order: %v", seed, kind, got[kind])
			}
			slices.Sort(want)
			slices.Sort(got[kind])
			if !slices.Equal(got[kind], want) {
				t.Errorf("seed %d: %s %q, want %q\n%s\nupgraded\n%s", seed, kind, got[kind], want, doc, out)
			}
		}
		for path, own := range lines {
			for _, line := range own {
				if path != "gone" && !strings.Contains(string(out), line) {
					t.Errorf("seed %d: lost %q of\n%s\nupgraded\n%s", seed, line, doc, out)
				}
				for _, mark := range marks.FindAllString(line, -1) {
					if path == "gone" && regexp.MustCompile(regexp.QuoteMeta(mark)+`\b`).Match(out) {
						t.Errorf("seed %d: kept %q of\n%s\nupgraded\n%s", seed, mark, doc, out)
					}
				}
			}
		}
		if again, more, err := c.Upgrade(out); err != nil || more != nil || string(again) != string(out) {
			t.Errorf("seed %d: upgraded again, %v, %v:\n%s\nfrom\n%s", seed, more, err, again, out)
		}
		if err := strict.LoadStore(holding(string(out))); err != nil {
			t.Fatalf("seed %d: the upgraded document does not load: %v\n%s", seed, err, out)
		}
		if loaded, _ := strict.AsStruct(); !reflect.DeepEqual(loaded, &want) {
			t.Errorf("seed %d: loaded %+v, want %+v from\n%s\nupgraded\n%s", seed, loaded, want, doc, out)
		}
	}
}

// Persist and Save leave a marked path's one value as the file wrote it while
// it reads the same, at a key of a table of lists too, and write a value they
// must write as a list; Upgrade resets no such value; and a template's is its
// path's default, as the list
func TestDocumentsKeepOneValueAsWritten(t *testing.T) {
	doc := "# mine\ncopy = \"alt+c\" # one\nports = 80\n\n[keys]\ncopy = \"alt+c\"\nquit = [\"q\", \"ctrl+q\"]\n"
	c, m := markConfig(t), holding(doc)
	mustNoError(t, c.LoadStore(m))
	mustNoError(t, c.SetAll(SourceRuntime, map[string]any{"copy": []string{"alt+c"}, "ports": 80, "keys": map[string][]string{"copy": {"alt+c"}}}))
	if err := c.Persist(m); err != nil || m.stores != 0 {
		t.Fatalf("values that read the same were stored, %v:\n%s", err, m.data)
	}
	mustNoError(t, c.SetAll(SourceRuntime, map[string]any{"ports": []int{80, 81}, "keys": map[string]any{"copy": "alt+c", "quit": "q", "zoom": "z"}}))
	mustNoError(t, c.Persist(m))
	if want := strings.NewReplacer("ports = 80", "ports = [80, 81]", `quit = ["q", "ctrl+q"]`, "quit = [\"q\"]\nzoom = [\"z\"]").Replace(doc); string(m.data) != want {
		t.Errorf("persisted\n%s\nwant\n%s", m.data, want)
	}
	path := filepath.Join(t.TempDir(), "c.toml")
	writeTestFile(t, path, []byte(doc), 0600)
	mustNoError(t, c.Set("ports", 80))
	mustNoError(t, c.Save(path))
	want := "# mine\ncopy = \"alt+c\" # one\nports = 80\nmeta = { m = \"M\" }\nnames = { a = \"A\", b = \"B\" }\ntags = []\n\n" +
		"[keys]\ncopy = \"alt+c\"\nquit = [\"q\"]\npaste = [\"ctrl+v\", \"shift+ins\"]\nzoom = [\"z\"]\n"
	if got, _ := os.ReadFile(path); string(got) != want {
		t.Errorf("saved\n%s\nwant\n%s", got, want)
	}
	old := "copy = \"x\"\nports = 7\ntags = \"y\"\n[keys]\na = \"b\"\n"
	out, changes, err := c.Upgrade([]byte(old))
	if err != nil || string(out) != strings.Replace(old, "tags = \"y\"\n", "", 1) || len(changes) != 1 || fmt.Sprint(changes[0]) != "{reset tags takes a list }" {
		t.Errorf("upgraded, %v, %v:\n%s", changes, err, out)
	}
	shipped := markConfig(t, func(b *Builder) *Builder {
		return b.WithTemplate([]byte("copy = \"alt+c\"\nports = 7\n[keys]\ncopy = \"x\"\n"))
	})
	checkEqual(t, shipped.GetRegisteredPathsWithDefaults("")["copy"], any([]string{"alt+c"}))
	checkEqual(t, shipped.GetRegisteredPathsWithDefaults("")["ports"], any([]int{7}))
	checkEqual(t, shipped.GetRegisteredPathsWithDefaults("")["keys"], any(map[string][]string{"copy": {"x"}}))
}

// Persist writes a table marked overlay as the document's own keys with the
// runtime's laid over them, never the default's, so a start from the store
// reads the same table; Save writes the effective table; Upgrade judges the
// table as any, whole, and key by key where it is an open table too
func TestPersistLaysAnOverlayOverTheDocumentsOwnKeys(t *testing.T) {
	c, m := markConfig(t), holding("[names]\nb = \"mine\" # kept\nc = \"C\"\n\n[meta]\nold = \"1\"\n")
	mustNoError(t, c.LoadStore(m))
	set := map[string]any{"names": map[string]string{"c": "set", "d": "D"}, "meta": map[string]string{"x": "X"}}
	mustNoError(t, c.SetAll(SourceRuntime, set))
	mustNoError(t, c.Persist(m))
	if want := "[names]\nb = \"mine\" # kept\nc = \"set\"\nd = \"D\"\n\n[meta]\nx = \"X\"\n"; string(m.data) != want {
		t.Errorf("persisted\n%s\nwant\n%s", m.data, want)
	}
	next := markConfig(t)
	mustNoError(t, next.LoadStore(m))
	was, _ := GetTyped[map[string]string](c, "names")
	now, _ := GetTyped[map[string]string](next, "names")
	if want := map[string]string{"a": "A", "b": "mine", "c": "set", "d": "D"}; !maps.Equal(was, want) || !maps.Equal(now, want) {
		t.Errorf("names read %v, and %v from the store", was, now)
	}
	fresh := &memStore{}
	mustNoError(t, c.SetAll(SourceRuntime, set))
	mustNoError(t, c.Persist(fresh))
	if want := "[meta]\nx = \"X\"\n\n[names]\nc = \"set\"\nd = \"D\"\n"; string(fresh.data) != want {
		t.Errorf("a new store holds %q, want %q", fresh.data, want)
	}
	path := filepath.Join(t.TempDir(), "c.toml")
	mustNoError(t, c.Save(path))
	if got, _ := os.ReadFile(path); !strings.Contains(string(got), "[names]\na = \"A\"\nb = \"mine\"\nc = \"set\"\nd = \"D\"\n") {
		t.Errorf("saved\n%s", got)
	}
	// A key whose value has no TOML form is not written, and takes none away
	two, counts := 2, holding("[counts]\nk = 1\n")
	mustNoError(t, c.Register("counts", map[string]*int{}))
	mustNoError(t, c.SetOverlay("counts"))
	mustNoError(t, c.Set("counts", map[string]*int{"k": nil, "j": &two}))
	if err := c.Persist(counts); err != nil || string(counts.data) != "[counts]\nk = 1\nj = 2\n" {
		t.Errorf("a key with no value persisted as %q, %v", counts.data, err)
	}
	// Under an open table's key function, a key written takes the place of the
	// document's other spelling of it, and a start reads back what the program set
	lower := func(b *Builder) *Builder {
		return b.WithOpenTable("names", func(k string) (string, bool) { return strings.ToLower(k), true })
	}
	named, spelled := markConfig(t, lower), holding("[names]\nB = \"mine\" # gone with its key\nC = \"C\"\n")
	mustNoError(t, named.LoadStore(spelled))
	mustNoError(t, named.Set("names", map[string]string{"b": "set"}))
	mustNoError(t, named.Persist(spelled))
	restarted := markConfig(t, lower)
	mustNoError(t, restarted.LoadStore(spelled))
	was, _ = GetTyped[map[string]string](named, "names")
	now, _ = GetTyped[map[string]string](restarted, "names")
	if want := map[string]string{"a": "A", "b": "set", "C": "C"}; !maps.Equal(was, want) || !maps.Equal(now, want) || string(spelled.data) != "[names]\nC = \"C\"\nb = \"set\"\n" {
		t.Errorf("names read %v, and %v from the store, which holds\n%s", was, now, spelled.data)
	}
	old := "[names]\nb = 5\nc = \"C\"\n"
	open := markConfig(t, func(b *Builder) *Builder { return b.WithOpenTable("names", nil) })
	for name, tc := range map[string]struct {
		c    *Config
		want string
	}{
		"a table":     {c, "[{reset names b: takes text }], <nil>: "},
		"an open one": {open, "[{dropped names.b takes text }], <nil>: [names]\nc = \"C\"\n"},
	} {
		out, changes, err := tc.c.Upgrade([]byte(old))
		if got := fmt.Sprintf("%v, %v: %s", changes, err, out); got != tc.want {
			t.Errorf("%s upgrades to %q, want %q", name, got, tc.want)
		}
	}
}

// markKinds are the types a markShape's paths take: text and a whole number,
// lists of them, tables of them and a table of lists
var markKinds = []struct {
	zero        any
	list, table bool // it takes a list, at each key where it is a table too
	whole       bool // its elements are whole numbers, else text
	read        func(c *Config, path string) (any, error)
}{
	{"", false, false, false, func(c *Config, path string) (any, error) { return GetTyped[string](c, path) }},
	{0, false, false, true, func(c *Config, path string) (any, error) { return GetTyped[int](c, path) }},
	{[]string{}, true, false, false, func(c *Config, path string) (any, error) { return GetTyped[[]string](c, path) }},
	{[]int{}, true, false, true, func(c *Config, path string) (any, error) { return GetTyped[[]int](c, path) }},
	{map[string]string{}, false, true, false, func(c *Config, path string) (any, error) { return GetTyped[map[string]string](c, path) }},
	{map[string]int{}, false, true, true, func(c *Config, path string) (any, error) { return GetTyped[map[string]int](c, path) }},
	{map[string][]string{}, true, true, false, func(c *Config, path string) (any, error) { return GetTyped[map[string][]string](c, path) }},
}

// markShape is a random small schema for the properties of the marks: two to
// six paths, some in one table, each marked as its type allows and a coin says
type markShape struct {
	r     *rand.Rand
	paths []markPath
}

type markPath struct {
	name            string
	kind            int
	single, overlay bool
	standard        any // its default, as value gives one
}

func newMarkShape(r *rand.Rand) *markShape {
	s := &markShape{r: r}
	for i := range 2 + r.IntN(5) {
		p := markPath{name: fmt.Sprintf("p%d", i), kind: r.IntN(len(markKinds))}
		if r.IntN(3) == 0 {
			p.name = "g." + p.name
		}
		p.single, p.overlay = markKinds[p.kind].list && r.IntN(3) > 0, markKinds[p.kind].table && r.IntN(3) > 0
		p.standard = s.value(p)
		s.paths = append(s.paths, p)
	}
	return s
}

// value is a random value for p as a file holds one, a source is given one and
// a default is set: one value for a list where p is marked single and a coin says
func (s *markShape) value(p markPath) any {
	kind, r := markKinds[p.kind], s.r
	element := func() any {
		if kind.whole {
			return int64(r.IntN(10))
		}
		return fmt.Sprintf("v%d", r.IntN(10))
	}
	one := func() any {
		if !kind.list || p.single && r.IntN(2) == 0 {
			return element()
		}
		list := make([]any, r.IntN(4))
		for i := range list {
			list[i] = element()
		}
		return list
	}
	if !kind.table {
		return one()
	}
	table := map[string]any{}
	for range r.IntN(4) {
		table[string(rune('a'+r.IntN(5)))] = one()
	}
	return table
}

// document is a random document of the shape: each path set or left out
func (s *markShape) document(t testing.TB) string {
	values := map[string]any{}
	for _, p := range s.paths {
		if s.r.IntN(3) > 0 {
			values[p.name] = s.value(p)
		}
	}
	doc, err := marshalSaved(values)
	mustNoError(t, err)
	return string(doc)
}

// config is a new Config of the shape: its paths, their marks and defaults
func (s *markShape) config(t testing.TB) *Config {
	c := New()
	for _, p := range s.paths {
		mustNoError(t, c.Register(p.name, markKinds[p.kind].zero))
		if p.single {
			mustNoError(t, c.SetSingle(p.name))
		}
		if p.overlay {
			mustNoError(t, c.SetOverlay(p.name))
		}
		mustNoError(t, c.SetSource(SourceDefault, p.name, p.standard))
	}
	return c
}

// differ lists each path that a and b read otherwise, in its type
func (s *markShape) differ(a, b *Config) (text string) {
	for _, p := range s.paths {
		was, err := markKinds[p.kind].read(a, p.name)
		now, failed := markKinds[p.kind].read(b, p.name)
		if err != nil || failed != nil || !reflect.DeepEqual(was, now) {
			text += fmt.Sprintf("%s (single %v, overlay %v) read %#v, %v and reads %#v, %v\n", p.name, p.single, p.overlay, was, err, now, failed)
		}
	}
	return text
}

// What Persist stored, a start reads back: over random schemas, documents and
// runtime values, a new Config of the same registration that loads the store
// reads every path as the one that persisted does
func TestAStartReadsWhatPersistStored(t *testing.T) {
	for seed := range uint64(300) {
		shape := newMarkShape(rand.New(rand.NewPCG(seed, 11)))
		c, next, m := shape.config(t), shape.config(t), &Memory{}
		doc := shape.document(t)
		if mustNoError(t, m.Store([]byte(doc))); doc != "" {
			mustNoError(t, c.LoadStore(m))
		}
		set := map[string]any{}
		for _, p := range shape.paths {
			if shape.r.IntN(2) == 0 {
				set[p.name] = shape.value(p)
			}
		}
		mustNoError(t, c.SetAll(SourceRuntime, set))
		if err := c.Persist(m); err != nil {
			t.Fatalf("seed %d: Persist of %v over\n%s%v", seed, set, doc, err)
		}
		stored, err := m.Load()
		if err == nil {
			err = next.LoadStore(m)
		} else if errors.Is(err, ErrConfigNotFound) {
			err = nil
		}
		if differ := shape.differ(c, next); err != nil || differ != "" {
			t.Fatalf("seed %d: %v\n%sover\n%s\nset %v\nstored\n%s", seed, err, differ, doc, set, stored)
		}
	}
}

// What Save wrote loads back the same: over random schemas, values in every
// source and precedences, into a file that holds a random document or none, a
// new Config of the same registration that loads the file reads every path as
// the one that saved does
func TestASavedDocumentLoadsBackTheSame(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.toml")
	sources := []Source{SourceDefault, SourceFile, SourceEnv, SourceCLI, SourceRuntime}
	for seed := range uint64(300) {
		shape := newMarkShape(rand.New(rand.NewPCG(seed, 13)))
		c, next, r := shape.config(t), shape.config(t), shape.r
		doc, held := shape.document(t), ""
		if doc != "" {
			mustNoError(t, c.LoadStore(holding(doc)))
		}
		set := ""
		for _, source := range slots[1:] {
			for _, p := range shape.paths {
				if r.IntN(3) == 0 {
					value := shape.value(p)
					set += fmt.Sprintf("%s %s = %#v\n", source, p.name, value)
					mustNoError(t, c.SetSource(source, p.name, value))
				}
			}
		}
		r.Shuffle(len(sources), func(i, j int) { sources[i], sources[j] = sources[j], sources[i] })
		mustNoError(t, c.SetPrecedence(sources[:r.IntN(len(sources)+1)]...))
		mustNoError(t, os.RemoveAll(path))
		if r.IntN(3) > 0 {
			held = shape.document(t)
			writeTestFile(t, path, []byte(held), 0600)
		}
		if err := c.Save(path); err != nil {
			t.Fatalf("seed %d: Save over\n%s%v", seed, held, err)
		}
		saved, _ := os.ReadFile(path)
		err := next.LoadFile(path)
		if differ := shape.differ(c, next); err != nil || differ != "" {
			t.Fatalf("seed %d, under %v: %v\n%sloaded\n%s\n%sover\n%s\nsaved\n%s", seed, c.GetPrecedence(), err, differ, doc, set, held, saved)
		}
	}
}
