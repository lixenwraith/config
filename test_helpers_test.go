package config

import (
	"errors"
	"flag"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// Container and interface comparisons must retain Go types and nil/empty distinctions.
func checkEqual(t testing.TB, got, want any, context ...string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		prefix := ""
		if len(context) > 0 {
			prefix = strings.Join(context, "; ") + ": "
		}
		t.Errorf("%sgot %#v (%T), want %#v (%T)", prefix, got, got, want, want)
	}
}

// flagSet is fs as config/flags gives it, which this package's tests cannot import
type flagSet struct{ fs *flag.FlagSet }

func (s flagSet) Defined(name string) bool { return s.fs.Lookup(name) != nil }
func (s flagSet) Args() []string           { return s.fs.Args() }
func (s flagSet) Each(set func(name, value string)) {
	s.fs.Visit(func(f *flag.Flag) { set(f.Name, f.Value.String()) })
}

func mustNoError(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func checkErrorContains(t testing.TB, err error, fragment string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), fragment) {
		t.Errorf("error = %v, want text containing %q", err, fragment)
	}
}

func mustPanic(t testing.TB, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatal("expected a panic")
		}
	}()
	fn()
}

func writeTestFile(t testing.TB, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatalf("write fixture %q: %v", path, err)
	}
}

// File-backed capture avoids pipe capacity limits and restores stdout even if
// the tested operation calls Fatal. Tests using process globals run serially.
func captureStdout(t testing.TB, fn func()) string {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "stdout-*")
	mustNoError(t, err)
	previous := os.Stdout
	t.Cleanup(func() { os.Stdout = previous; _ = file.Close() })
	os.Stdout = file
	fn()
	os.Stdout = previous
	mustNoError(t, file.Close())
	data, err := os.ReadFile(file.Name())
	mustNoError(t, err)
	return string(data)
}

func checkWatchingState(t testing.TB, cfg *Config, expected bool, context ...string) {
	t.Helper()
	// Starting and stopping publish their state synchronously.
	checkEqual(t, cfg.IsWatching(), expected, context...)
}

func receiveWatchEvent(t testing.TB, changes <-chan string) string {
	t.Helper()
	select {
	case event, ok := <-changes:
		if !ok {
			t.Fatal("watch channel closed before the expected event")
		}
		return event
	case <-time.After(testWatchTimeout):
		t.Fatal("timed out waiting for a watch event")
		return ""
	}
}

// wholeInt is what an int path's refusal says it takes, with its range where an
// int is 32 bits
var wholeInt = takes(reflect.TypeFor[int]()).Error()

// memStore is a Store in memory, which holds nothing until it is stored to; it
// counts its loads and stores, and those made outside its lock. storing, when
// set, runs before a store and may refuse it.
type memStore struct {
	data                    []byte
	held, locked            bool
	loads, stores, unlocked int
	storing                 func() error
}

func (m *memStore) Load() ([]byte, error) {
	if m.loads++; !m.locked {
		m.unlocked++
	}
	if !m.held {
		return nil, wrapError(ErrConfigNotFound, errors.New("nothing stored"))
	}
	return slices.Clone(m.data), nil
}

func (m *memStore) Store(data []byte) error {
	if !m.locked {
		m.unlocked++
	}
	if m.storing != nil {
		if err := m.storing(); err != nil {
			return err
		}
	}
	m.data, m.held, m.stores = slices.Clone(data), true, m.stores+1
	return nil
}

func (m *memStore) Lock() (func(), error) {
	m.locked = true
	return func() { m.locked = false }, nil
}

// holding is a memStore that holds text
func holding(text string) *memStore { return &memStore{data: []byte(text), held: true} }

// docSettings, docTemplate and checkDocSettings stand for a program's settings
// file in the document tests: a volume from 0 to 1 and two beats from 1 to 40,
// the slowest first, each refused at its key
type docSettings struct {
	Cell  float64 `toml:"cell"`
	Paths struct {
		Root string `toml:"root"`
	} `toml:"paths"`
	Audio struct {
		BufferMs int `toml:"buffer_ms"`
	} `toml:"audio"`
	Play struct {
		Sfx       bool    `toml:"sfx"`
		SfxVolume float64 `toml:"sfx_volume"`
		Slowest   int     `toml:"slowest"`
		Fastest   int     `toml:"fastest"`
	} `toml:"play"`
}

const docTemplate = `# settings

# zoom, 0 for the window's own
cell = 0

[paths]
# where content lives
root = ""

[audio]
# 0 or 10 to 200
buffer_ms = 50

[play]
sfx = true
# 0 to 1
sfx_volume = 0.5
# the beat range
slowest = 7
fastest = 27
`

var errBeats = errors.New("the beats are not 1 to 40, the slowest first")

func checkDocSettings(s *docSettings) error {
	var refused []error
	if v := s.Play.SfxVolume; v < 0 || v > 1 {
		refused = append(refused, &KeyError{Path: "play.sfx_volume", Err: errors.New("is not 0 to 1")})
	}
	if p := s.Play; p.Slowest < 1 || p.Slowest > p.Fastest || p.Fastest > 40 {
		refused = append(refused, &KeyError{Path: "play.slowest", Err: errBeats}, &KeyError{Path: "play.fastest", Err: errBeats})
	}
	return errors.Join(refused...)
}

// documentConfig is a Config of docSettings under its template and its rules
func documentConfig(t testing.TB, with ...func(*Builder) *Builder) *Config {
	t.Helper()
	b := NewBuilder().WithTarget(&docSettings{}).WithTemplate([]byte(docTemplate)).WithTypedValidator(checkDocSettings).WithArgs(nil)
	for _, option := range with {
		b = option(b)
	}
	c, err := b.Build()
	mustNoError(t, err)
	return c
}

// markSettings stands for a terminal's settings in the tests of the marks: a
// list and a table of lists that take one value, tables laid over their
// default, and a list and a table that are neither
type markSettings struct {
	Copy  []string            `toml:"copy" single:"true"`
	Ports []int               `toml:"ports" single:"true"`
	Keys  map[string][]string `toml:"keys" single:"true" overlay:"true"`
	Names map[string]string   `toml:"names" overlay:"true"`
	Tags  []string            `toml:"tags"`
	Meta  map[string]string   `toml:"meta"`
}

// markConfig is a Config of markSettings whose tables hold defaults
func markConfig(t testing.TB, with ...func(*Builder) *Builder) *Config {
	t.Helper()
	b := NewBuilder().WithArgs(nil).WithTarget(&markSettings{
		Keys:  map[string][]string{"copy": {"ctrl+c"}, "paste": {"ctrl+v", "shift+ins"}},
		Names: map[string]string{"a": "A", "b": "B"},
		Meta:  map[string]string{"m": "M"},
	})
	for _, option := range with {
		b = option(b)
	}
	c, err := b.Build()
	mustNoError(t, err)
	return c
}
