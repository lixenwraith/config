package config

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/config/internal/bench"
	"github.com/lixenwraith/toml"
)

// benchShape is a schema Build is measured over: its defaults, a target, the
// file, variables and arguments that set it
type benchShape struct {
	name     string
	make     func() any
	file     []byte
	env      []string
	args     []string
	prefix   string
	plain    any // the shape as toml alone decodes it
	defaults any
	target   any
	path     string
}

func benchShapes(b *testing.B) []*benchShape {
	shapes := []*benchShape{{name: "terminal", make: func() any { return bench.Defaults() }, file: []byte(bench.File), env: bench.TerminalEnv, args: bench.TerminalArgs, prefix: "TERMINAL_", plain: new(bench.Settings[string])}}
	for _, n := range []int{10, 40, 200, 1000} {
		shapes = append(shapes, &benchShape{name: fmt.Sprintf("paths=%d", n), make: func() any { return bench.Shape(n) }, file: bench.ShapeFile(n), env: bench.ShapeEnv(n), args: bench.ShapeArgs(n), prefix: "SHAPE_", plain: bench.Plain(n)})
	}
	dir := b.TempDir()
	for _, s := range shapes {
		s.defaults, s.target, s.path = s.make(), s.make(), filepath.Join(dir, s.name+".toml")
		writeTestFile(b, s.path, s.file, 0o644)
	}
	return shapes
}

// builder is a Builder of the shape that reads no source yet
func (s *benchShape) builder() *Builder {
	return NewBuilder().WithDefaults(s.defaults).WithTarget(s.target).WithArgs(nil)
}

// BenchmarkToml is the floor a Build with a file is held to: the file read and
// decoded by toml alone
func BenchmarkToml(b *testing.B) {
	for _, s := range benchShapes(b) {
		b.Run(s.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				data, err := os.ReadFile(s.path)
				if err == nil {
					err = toml.Unmarshal(data, s.plain)
				}
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkBuild(b *testing.B) {
	for _, s := range benchShapes(b) {
		sources := []struct {
			name string
			with func() *Builder
		}{
			{"none", s.builder},
			{"file", func() *Builder { return s.builder().WithFile(s.path) }},
			{"env", func() *Builder { return s.builder().WithEnvPrefix(s.prefix) }},
			{"args", func() *Builder { return s.builder().WithArgs(s.args) }},
		}
		for _, source := range sources {
			b.Run(s.name+"/"+source.name, func(b *testing.B) {
				if source.name == "env" {
					for _, entry := range s.env {
						name, value, _ := strings.Cut(entry, "=")
						b.Setenv(name, value)
					}
				}
				b.ReportAllocs()
				for b.Loop() {
					if _, err := source.with().Build(); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

// BenchmarkTake is a start with no Builder, as a program that words its own
// refusals makes one: the paths registered on a new Config, a store's document
// loaded, the values scanned into a map and the unknown keys listed
func BenchmarkTake(b *testing.B) {
	store, defaults := &Memory{}, bench.Defaults()
	mustNoError(b, store.Store([]byte(bench.File)))
	b.ReportAllocs()
	for b.Loop() {
		cfg, tree := New(), map[string]any{}
		err := cmp.Or(cfg.RegisterStruct("", defaults), cfg.LoadStore(store), cfg.Scan(&tree))
		if err != nil || len(cfg.UnknownKeys(SourceFile)) != 0 || len(tree) == 0 {
			b.Fatal(err, tree)
		}
	}
}

// BenchmarkLoadUpgraded is a start that upgrades as it loads: a target, the
// shipped template and a typed validator built, a store's document that needs
// nothing upgraded and loaded, and the struct read
func BenchmarkLoadUpgraded(b *testing.B) {
	store, template := &Memory{}, []byte(bench.File)
	mustNoError(b, store.Store(template))
	valid := func(*bench.Terminal) error { return nil }
	b.ReportAllocs()
	for b.Loop() {
		cfg, err := NewBuilder().WithTarget(bench.Defaults()).WithTemplate(template).WithTypedValidator(valid).WithArgs(nil).Build()
		if err == nil {
			_, err = cfg.LoadUpgraded(store)
		}
		if err == nil {
			_, err = cfg.AsStruct()
		}
		if err != nil {
			b.Fatal(err)
		}
	}
}

// benchTerminal is a Config of a terminal's paths, its file loaded
func benchTerminal(b *testing.B) (*Config, string) {
	path := filepath.Join(b.TempDir(), "terminal.toml")
	writeTestFile(b, path, []byte(bench.File), 0o644)
	cfg, err := NewBuilder().WithTarget(bench.Defaults()).WithTemplate([]byte(bench.File)).WithFile(path).WithArgs(nil).Build()
	mustNoError(b, err)
	return cfg, path
}

func BenchmarkRead(b *testing.B) {
	cfg, _ := benchTerminal(b)
	reads := []struct {
		name string
		read func() error
	}{
		{"Get/int", func() error { _, _ = cfg.Get("window.columns"); return nil }},
		{"Get/string", func() error { _, _ = cfg.Get("shell"); return nil }},
		{"Get/list", func() error { _, _ = cfg.Get("colors.palette"); return nil }},
		{"Get/map", func() error { _, _ = cfg.Get("keys"); return nil }},
		{"GetTyped/int", func() error { _, err := GetTyped[int](cfg, "window.columns"); return err }},
		{"GetTyped/string", func() error { _, err := GetTyped[string](cfg, "shell"); return err }},
		{"GetTyped/duration", func() error { _, err := GetTyped[time.Duration](cfg, "cursor.every"); return err }},
		{"Scan", func() error { var t bench.Terminal; return cfg.Scan(&t) }},
		{"AsStruct", func() error { _, err := cfg.AsStruct(); return err }},
	}
	for _, r := range reads {
		b.Run(r.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if err := r.read(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkSet(b *testing.B) {
	cfg, _ := benchTerminal(b)
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		if err := cfg.Set("window.columns", 80+i%100); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLoadFile(b *testing.B) {
	for _, size := range []struct {
		name  string
		bytes int
	}{{"1KB", len(bench.File)}, {"64KB", 64 << 10}, {"1MiB", 1 << 20}} {
		b.Run(size.name, func(b *testing.B) {
			cfg, path := benchTerminal(b)
			writeTestFile(b, path, bench.Sized(size.bytes), 0o644)
			b.SetBytes(int64(size.bytes))
			b.ReportAllocs()
			for b.Loop() {
				if err := cfg.LoadFile(path); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// benchOlder is a terminal's file of an older program: keys no path takes,
// two values their types refuse and a table the template has since gained
func benchOlder() []byte {
	head, tail, _ := strings.Cut(bench.File, "\n[bell]")
	_, tail, _ = strings.Cut(tail, "\n[scroll]")
	older := head + "\n[scroll]" + tail + "\n[legacy]\nmode = \"vt100\"\nwidth = 80\nflags = [1, 2]\n"
	older = strings.Replace(older, "history = 100000", "history = \"many\"\nobsolete = true", 1)
	return []byte(strings.Replace(older, "columns = 120", "columns = \"wide\"", 1))
}

// BenchmarkDocument is the calls that edit a document's text: an upgrade, one
// of a document that needs none, and a Persist and a Save of one value set
// since the last
func BenchmarkDocument(b *testing.B) {
	older := benchOlder()
	b.Run("Upgrade", func(b *testing.B) {
		cfg, _ := benchTerminal(b)
		b.ReportAllocs()
		for b.Loop() {
			if _, changes, err := cfg.Upgrade(older); err != nil || len(changes) == 0 {
				b.Fatal(changes, err)
			}
		}
	})
	b.Run("UpgradeClean", func(b *testing.B) {
		cfg, _ := benchTerminal(b)
		clean := []byte(bench.File)
		b.ReportAllocs()
		for b.Loop() {
			if _, changes, err := cfg.Upgrade(clean); err != nil || len(changes) != 0 {
				b.Fatal(changes, err)
			}
		}
	})
	b.Run("WriteUpgrade", func(b *testing.B) {
		cfg, _ := benchTerminal(b)
		store := &Memory{}
		b.ReportAllocs()
		for b.Loop() {
			if err := store.Store(older); err != nil {
				b.Fatal(err)
			}
			if _, err := cfg.WriteUpgrade(store); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Persist", func(b *testing.B) {
		cfg, _ := benchTerminal(b)
		store := &Memory{}
		mustNoError(b, store.Store([]byte(bench.File)))
		b.ReportAllocs()
		for i := 0; b.Loop(); i++ {
			if err := cmp.Or(cfg.Set("window.columns", 80+i%100), cfg.Persist(store)); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Save", func(b *testing.B) {
		cfg, path := benchTerminal(b)
		b.ReportAllocs()
		for i := 0; b.Loop(); i++ {
			if err := cmp.Or(cfg.Set("window.columns", 80+i%100), cfg.Save(path)); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// BenchmarkRest reports the bytes a built Config holds, as B/config
func BenchmarkRest(b *testing.B) {
	for _, s := range benchShapes(b) {
		if s.name != "terminal" && s.name != "paths=40" && s.name != "paths=1000" {
			continue
		}
		b.Run(s.name, func(b *testing.B) {
			held := make([]*Config, 16)
			var before, after runtime.MemStats
			runtime.GC()
			runtime.GC()
			runtime.ReadMemStats(&before)
			for i := range held {
				cfg, err := s.builder().WithFile(s.path).Build()
				mustNoError(b, err)
				held[i] = cfg
			}
			runtime.GC()
			runtime.GC()
			runtime.ReadMemStats(&after)
			for b.Loop() {
			}
			b.ReportMetric(float64(after.HeapAlloc-before.HeapAlloc)/float64(len(held)), "B/config")
			runtime.KeepAlive(held)
		})
	}
}

// benchPoll is one poll of a watcher at rest: its file untouched, its stat seen
// to stand long enough that a poll by stat reads it only once it moved
func benchPoll(b *testing.B, check WatchCheck) {
	cfg, path := benchTerminal(b)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts := DefaultWatchOptions()
	opts.Debounce, opts.Check = 0, check
	w := &watcher{ctx: ctx, cancel: cancel, opts: normalizeWatchOptions(opts), path: path, watchers: make(map[int64]chan string), read: FileStore.read}
	cfg.mutex.Lock()
	cfg.watcher = w
	cfg.mutex.Unlock()
	w.checkAndReload(cfg)
	w.since = w.seenAt.Add(-time.Hour)
	if check == CheckContent {
		b.SetBytes(int64(len(bench.File)))
	}
	b.ReportAllocs()
	for b.Loop() {
		w.checkAndReload(cfg)
	}
}

// BenchmarkPoll is a poll that reads and fingerprints the file, CheckContent
func BenchmarkPoll(b *testing.B) { benchPoll(b, CheckContent) }

// BenchmarkPollStat is a poll by the file's stat, the default
func BenchmarkPollStat(b *testing.B) { benchPoll(b, CheckStat) }
