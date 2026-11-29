package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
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

	t.Run("InvalidTOMLFile", func(t *testing.T) {
		configFile := filepath.Join(tmpDir, "invalid.toml")
		writeTestFile(t, configFile, []byte(`invalid = toml content`), 0644)

		cfg := New()
		err := cfg.LoadFile(configFile)
		checkErrorContains(t, err, "failed to parse TOML")
	})

	t.Run("NonExistentFile", func(t *testing.T) {
		cfg := New()
		err := cfg.LoadFile("/non/existent/file.toml")
		if err == nil {
			t.Errorf("expected an error")
		}
		if err := err; !errors.Is(err, ErrConfigNotFound) {
			t.Errorf("error = %v, want errors.Is(_, %v)", err, ErrConfigNotFound)
		}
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

		err := cfg.loadWithOptions("", nil, opts)
		mustNoError(t, err)

		host, _ := cfg.Get("db.host")
		checkEqual(t, host, "customhost")
	})

	t.Run("EnvWhitelist", func(t *testing.T) {
		cfg := New()
		cfg.Register("allowed.path", "default1")
		cfg.Register("blocked.path", "default2")

		t.Setenv("ALLOWED_PATH", "env1")
		t.Setenv("BLOCKED_PATH", "env2")

		opts := LoadOptions{
			Sources:      []Source{SourceEnv, SourceDefault},
			EnvWhitelist: map[string]bool{"allowed.path": true},
		}

		err := cfg.loadWithOptions("", nil, opts)
		mustNoError(t, err)

		allowed, _ := cfg.Get("allowed.path")
		checkEqual(t, allowed, "env1")

		blocked, _ := cfg.Get("blocked.path")
		checkEqual(t, blocked, "default2") // Should not load from env
	})

	t.Run("DiscoverEnv", func(t *testing.T) {
		cfg := New()
		cfg.Register("test.one", "")
		cfg.Register("test.two", "")
		cfg.Register("other.value", "")

		t.Setenv("PREFIX_TEST_ONE", "value1")
		t.Setenv("PREFIX_TEST_TWO", "value2")
		t.Setenv("PREFIX_OTHER_VALUE", "value3")
		t.Setenv("UNRELATED_VAR", "ignored")

		discovered := cfg.DiscoverEnv("PREFIX_")
		if got := len(discovered); got != 3 {
			t.Errorf("length = %d, want %d", got, 3)
		}
		checkEqual(t, discovered["test.one"], "PREFIX_TEST_ONE")
		checkEqual(t, discovered["test.two"], "PREFIX_TEST_TWO")
		checkEqual(t, discovered["other.value"], "PREFIX_OTHER_VALUE")
	})
}

func TestCLIParsing(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		expected map[string]any
	}{
		{
			name: "KeyValueWithEquals",
			args: []string{"--server.host=example.com", "--server.port=9000"},
			expected: map[string]any{
				"server.host": "example.com",
				"server.port": "9000",
			},
		},
		{
			name: "KeyValueWithSpace",
			args: []string{"--server.host", "example.com", "--server.port", "9000"},
			expected: map[string]any{
				"server.host": "example.com",
				"server.port": "9000",
			},
		},
		{
			name: "BooleanFlags",
			args: []string{"--enable.debug", "--disable.cache", "false"},
			expected: map[string]any{
				"enable.debug":  true,
				"disable.cache": "false",
			},
		},
		{
			name: "MixedFormats",
			args: []string{
				"--server.host=localhost",
				"--server.port", "8080",
				"--enable.tls",
				"--database.pool.size=10",
			},
			expected: map[string]any{
				"server.host":        "localhost",
				"server.port":        "8080",
				"enable.tls":         true,
				"database.pool.size": "10",
			},
		},
		{
			name: "EmptyAndInvalidArgs",
			args: []string{"", "--", "---", "--=value"},
			expected: map[string]any{
				"": "value",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := New()

			// Register expected paths with their type: a bare flag needs a bool path
			for path, want := range tt.expected {
				if path != "" { // Skip empty path
					cfg.Register(path, reflect.Zero(reflect.TypeOf(want)).Interface())
				}
			}

			err := cfg.LoadCLI(tt.args)
			mustNoError(t, err)

			for path, expected := range tt.expected {
				if path != "" {
					val, exists := cfg.Get(path)
					if !exists {
						t.Errorf("exists should be true: %s", fmt.Sprintf("Path %s should exist", path))
					}
					checkEqual(t, val, expected)
				}
			}
		})
	}

	t.Run("InvalidKeySegment", func(t *testing.T) {
		result, _, err := parseArgs([]string{"--invalid!key=value"})
		if !errors.Is(err, ErrInvalidPath) {
			t.Errorf("err = %v, want ErrInvalidPath", err)
		}
		if got := result; got != nil {
			t.Errorf("got %v, want nil", got)
		}
	})
}

func TestLoadWithOptions(t *testing.T) {
	tmpDir := t.TempDir()
	configFile := filepath.Join(tmpDir, "config.toml")
	writeTestFile(t, configFile, []byte(`
[server]
host = "filehost"
port = 8080
`), 0644)

	t.Setenv("TEST_SERVER_HOST", "envhost")
	t.Setenv("TEST_SERVER_PORT", "9090")

	cfg := New()
	cfg.Register("server.host", "defaulthost")
	cfg.Register("server.port", 3000)

	args := []string{"--server.port=7070"}

	opts := LoadOptions{
		Sources:   []Source{SourceCLI, SourceEnv, SourceFile, SourceDefault},
		EnvPrefix: "TEST_",
	}

	err := cfg.loadWithOptions(configFile, args, opts)
	mustNoError(t, err)

	port, _ := cfg.Get("server.port")
	checkEqual(t, port, "7070")

	host, _ := cfg.Get("server.host")
	checkEqual(t, host, "envhost")

	sources := cfg.GetSources("server.port")
	checkEqual(t, sources[SourceCLI], "7070")
	checkEqual(t, sources[SourceEnv], "9090")
	checkEqual(t, sources[SourceFile], int64(8080))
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
// such text, a table, a list element holding a comma or an empty text, is left out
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
	}
	_, network, _ := net.ParseCIDR("10.0.0.0/8")
	endpoint, _ := url.Parse("https://example.com/a?b=c")
	c := New()
	mustNoError(t, c.RegisterStruct("", C{Note: "x"}))
	for path, value := range map[string]any{"host": "h", "port": 9090, "on": true, "ratio": 0.1,
		"wait": "90s", "when": "2026-01-02T03:04:05.000000006Z", "ip": "::1", "net": *network,
		"url": *endpoint, "tags": []string{"a", "b"}, "ids": [2]int{7, 8}, "key": []byte{1, 255},
		"meta": map[string]string{"k": "v"}, "pairs": []string{"a,b"}, "note": "", "same": 0} {
		mustNoError(t, c.Set(path, value))
	}
	exports := c.ExportEnv("RB_")
	for _, name := range []string{"RB_META", "RB_PAIRS", "RB_NOTE", "RB_SAME"} {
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
	got.Meta, got.Pairs, want.Meta, want.Pairs, want.Note = nil, nil, nil, nil, "x"
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("read back %+v, want %+v (exports %q)", got, want, exports)
	}
}
