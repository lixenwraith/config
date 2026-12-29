package config

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/lixenwraith/toml"
)

type fuzzTarget struct {
	Name  string            `toml:"name"`
	Port  int64             `toml:"port"`
	Ratio float64           `toml:"ratio"`
	On    bool              `toml:"on"`
	Tags  []string          `toml:"tags"`
	IDs   []uint16          `toml:"ids"`
	Meta  map[string]string `toml:"meta"`
	Sub   struct {
		Level string            `toml:"level"`
		Notes map[string]string `toml:"notes"`
	} `toml:"sub"`
	Items []struct {
		Name string `toml:"name"`
		N    int64  `toml:"n"`
	} `toml:"items"`
	Hosts []string            `toml:"hosts" single:"true"`
	Keys  map[string][]string `toml:"keys" single:"true" overlay:"true"`
}

// Arguments never panic the parser, and what a load accepts decodes
func FuzzLoadCLI(f *testing.F) {
	for _, s := range []string{"--name=x", "--port\x009000", "--on\x00--tags=a,b", "-q\x00x\x00--\x00--name", "--sub.level\x00--on", "--ids=1,65536"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		cfg, err := NewBuilder().WithTarget(&fuzzTarget{}).WithArgs(strings.Split(s, "\x00")).Build()
		if err != nil {
			return
		}
		if _, err := cfg.AsStruct(); err != nil {
			t.Fatalf("accepted %q, then: %v", s, err)
		}
	})
}

// An address's and a network's text is read as net reads it
func FuzzNetText(f *testing.F) {
	for _, s := range netTexts {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) { checkNetText(t, s) })
}

// File contents never panic the loader, what LoadFile accepts decodes, and its
// save over the file, unless a comment can hide text, loads back as the same
// values with every key no field takes still there
func FuzzLoadFile(f *testing.F) {
	for _, s := range fuzzDocuments {
		f.Add([]byte(s))
	}
	// One file and one Config per worker: each LoadFile replaces the file source
	path := filepath.Join(f.TempDir(), "c.toml")
	cfg, err := NewBuilder().WithTarget(&fuzzTarget{}).WithArgs(nil).Build()
	if err != nil {
		f.Fatal(err)
	}
	back, err := NewBuilder().WithTarget(&fuzzTarget{}).WithArgs(nil).Build()
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if cfg.LoadFile(path) != nil {
			return
		}
		loaded, err := cfg.AsStruct()
		if err != nil {
			t.Fatalf("accepted %q, then: %v", data, err)
		}
		if _, err := toml.Format(data); err != nil {
			return
		}
		if err := cfg.Save(path); err != nil {
			t.Fatalf("loaded %q, then its save: %v", data, err)
		}
		saved, _ := os.ReadFile(path)
		if err := back.LoadFile(path); err != nil {
			t.Fatalf("saved %q as %q, then its load: %v", data, saved, err)
		}
		if again, _ := back.AsStruct(); !reflect.DeepEqual(again, loaded) {
			t.Fatalf("saved %q as %q, which reads %+v, not %+v", data, saved, again, loaded)
		}
		if was, now := cfg.UnknownKeys(SourceFile), back.UnknownKeys(SourceFile); !slices.Equal(was, now) {
			t.Fatalf("saved %q as %q: the keys no field takes were %q and are %q", data, saved, was, now)
		}
	})
}

var fuzzDocuments = []string{"name = \"x\"\nport = 1", "tags = \"a,b\"\n[sub]\nlevel = \"debug\"", "ids = [1, 2]\n[meta]\nk = \"v\"", "on = true # c\r\n",
	"# head\n\nport = 1.0 # one\nx.y = 2\nsub = { level = \"a\" }\n\n[meta]\n\"q k\" = \"v\"\n",
	"# first\n[[items]]\nname = \"a\" # a\nn = 1\n\n[[items]]\nname = \"b\"\nextra = true\n",
	"# keep\nname = \"x\"\n# stale\nold = 1\nsub = { level = \"a\", gone = 2 }\n\n[retired]\nk = 1\n\"a.b\" = 3\n",
	"name = \"info\"\nport = 70000 # high\nratio = 2\ntags = [\"a\", \"b\", \"c\", \"d\"]\nsub = 5\n[meta]\nbad = \"x\"\n",
	"items = [{ name = \"a\", n = -1, more = [{ x = 1 }] }]\nmeta = { k = \"v\", q = { r = 1 } }\n[sub]\n# level\nlevel = \"x\"\nlevle = 1\n",
	"hosts = \"a\" # one\n[keys]\ncopy = \"x\"\npaste = [\"y\", \"z\"]\nquit = 5\n", "hosts = 1\nkeys = { a = \"b\", c = { d = 1 } }\n"}

// fuzzTemplate ships fuzzTarget's defaults, and fuzzRules refuses, each at its
// key: a port out of range, a ratio above 1, a name that is the level, more
// than three tags, a meta key "bad" and an item counting below zero
const fuzzTemplate = "# the name\nname = \"x\"\nport = 80 # http\nratio = 0.5\non = false\ntags = [\"a\"]\nids = [1]\n\n# labels\n[meta]\nk = \"v\"\n\n" +
	"[sub]\n# how much is logged\nlevel = \"info\"\n\n[[items]]\nname = \"a\"\nn = 1\n"

func fuzzRules(c *fuzzTarget) error {
	var refused []error
	refuse := func(when bool, paths ...string) {
		for _, path := range paths {
			if when {
				refused = append(refused, &KeyError{Path: path, Err: errors.New("refused")})
			}
		}
	}
	refuse(c.Port < 0 || c.Port > 65535, "port")
	refuse(c.Ratio > 1, "ratio")
	refuse(c.Name == c.Sub.Level, "name", "sub.level")
	refuse(len(c.Tags) > 3, "tags")
	_, bad := c.Meta["bad"]
	refuse(bad, "meta.bad")
	for i, item := range c.Items {
		refuse(item.N < 0, fmt.Sprintf("items[%d].n", i))
	}
	return errors.Join(refused...)
}

// fuzzRenames are keys fuzzDocuments hold that no path takes, each to a path:
// notes, a table, to one in sub, which a document may write inline
var fuzzRenames = map[string]string{"old": "port", "retired": "meta", "x.y": "ratio", "sub.levle": "sub.level", "extra": "on", "quit": "hosts", "notes": "sub.notes"}

// Upgrade never panics, refuses only what does not parse, and leaves a document
// that loads under StrictKeys and upgrades to itself; one that loaded as it was
// keeps every value and has none reset. meta is an open table, a key in either
// case one and one starting with x none it takes: its text the rules take stays,
// and it gains the template's k where it held k in no spelling. Under upgrade
// options the document draws, what is kept stays and is kept again, and a
// renamed key's value stands at its path unless a change there says otherwise.
func FuzzUpgrade(f *testing.F) {
	for _, s := range fuzzDocuments {
		f.Add([]byte(s))
	}
	f.Add([]byte("[meta]\nK = \"v\"\nbad = \"x\"\nxa = \"1\"\nt = [1]\n\"a.b\" = \"2\"\n"))
	f.Add([]byte("port = 70000\nold = 81 # was\nextra = \"no\"\nquit = \"h\"\n[sub]\nlevle = \"warn\"\n[retired]\nxq = \"1\"\nK = \"w\"\n"))
	f.Add([]byte("# s\nsub = { level = \"a\" } # t\n\n# was\n[notes] # n\nk = \"v\" # c\n"))
	f.Add([]byte("sub = { levle = \"a\" }\nnotes.a = \"1\"\n\n[[notes.l]]\nx = 1\n\n[[notes.l]]\ny = [{ z = 2 }]\n"))
	build := func(strict bool, opts UpgradeOptions) *Config {
		b := NewBuilder().WithTarget(&fuzzTarget{}).WithTemplate([]byte(fuzzTemplate)).WithTypedValidator(fuzzRules).WithArgs(nil).WithUpgradeOptions(opts).
			WithOpenTable("meta", func(k string) (string, bool) { return strings.ToLower(k), !strings.HasPrefix(k, "x") })
		if strict {
			b.WithStrictKeys()
		}
		cfg, err := b.Build()
		if err != nil {
			f.Fatal(err)
		}
		return cfg
	}
	cfg, strict, m := build(false, UpgradeOptions{}), build(true, UpgradeOptions{}), &memStore{}
	optioned := [4]*Config{1: build(false, UpgradeOptions{KeepUnknown: true}), 2: build(false, UpgradeOptions{Renames: fuzzRenames}), 3: build(false, UpgradeOptions{KeepUnknown: true, Renames: fuzzRenames})}
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzUpgradeOptions(t, optioned, strict, data)
		out, changes, err := cfg.Upgrade(data)
		tree, syntax := toml.NewParser(data).Parse()
		if syntax != nil {
			if !errors.Is(err, ErrDecode) || out != nil {
				t.Fatalf("%q does not parse (%v) and upgrades to %q, %v", data, syntax, out, err)
			}
			return
		}
		if err != nil {
			t.Fatalf("upgrade of %q: %v", data, err)
		}
		if again, more, err := cfg.Upgrade(out); err != nil || len(more) != 0 || !bytes.Equal(again, out) {
			t.Fatalf("%q upgrades to %q, and that to %q with %v, %v", data, out, again, more, err)
		}
		upgraded, _ := toml.NewParser(out).Parse()
		meta, _ := upgraded["meta"].(map[string]any)
		if held, ok := tree["meta"].(map[string]any); ok {
			for k, v := range held {
				if text, ok := v.(string); ok && k != "bad" && !strings.HasPrefix(k, "x") && meta[k] != text {
					t.Fatalf("%q upgrades to %q, losing meta's %q", data, out, k)
				}
			}
		}
		m.data, m.held = out, true
		if err := strict.LoadStore(m); err != nil {
			t.Fatalf("%q upgrades to %q, which does not load: %v", data, out, err)
		}
		if m.data = data; cfg.LoadStore(m) != nil {
			return
		}
		was, _ := cfg.AsStruct()
		now, _ := strict.AsStruct()
		if w := was.(*fuzzTarget); !slices.ContainsFunc(slices.Collect(maps.Keys(w.Meta)), func(k string) bool { return strings.ToLower(k) == "k" }) {
			w.Meta["k"] = "v"
		}
		if !reflect.DeepEqual(was, now) || slices.ContainsFunc(changes, func(c Change) bool { return c.Kind == ChangeReset }) {
			t.Fatalf("%q loads as %+v and upgrades to %q, which loads as %+v, with %v", data, was, out, now, changes)
		}
	})
}

// fuzzUpgradeOptions upgrades data under the options its bytes draw, if any
func fuzzUpgradeOptions(t *testing.T, optioned [4]*Config, strict *Config, data []byte) {
	draw := 0
	for _, b := range data {
		draw ^= int(b)
	}
	c := optioned[draw&3]
	tree, syntax := toml.NewParser(data).Parse()
	if c == nil || syntax != nil {
		return
	}
	out, changes, err := c.Upgrade(data)
	if err != nil {
		t.Fatalf("upgrade of %q under options %d: %v", data, draw&3, err)
	}
	var kept []Change
	for _, change := range changes {
		if change.Kind == ChangeKept {
			kept = append(kept, change)
		}
	}
	same := func(a, b Change) bool { return a.Kind == b.Kind && a.Path == b.Path } // a key not renamed is kept with a reason
	if again, more, err := c.Upgrade(out); err != nil || !slices.EqualFunc(more, kept, same) || !bytes.Equal(again, out) {
		t.Fatalf("under options %d %q upgrades to %q with %v, and that to %q with %v, %v", draw&3, data, out, changes, again, more, err)
	}
	loads := strict
	if draw&1 != 0 {
		loads = optioned[1]
	}
	if err := loads.LoadStore(holding(string(out))); err != nil || len(loads.UnknownKeys(SourceFile)) != len(kept) {
		t.Fatalf("under options %d %q upgrades to %q, kept %v, which loads with %v and the unknown keys %q", draw&3, data, out, kept, err, loads.UnknownKeys(SourceFile))
	}
	upgraded, _ := toml.NewParser(out).Parse()
	for _, change := range changes {
		// Another change at the path, or under it, tells what became of the value
		if change.Kind != ChangeRenamed || slices.ContainsFunc(changes, func(c Change) bool { return c != change && related(change.Path, c.Path) }) {
			continue
		}
		was, _ := heldAt(tree, change.From)
		if now, _ := heldAt(upgraded, change.Path); !reflect.DeepEqual(was, now) {
			t.Fatalf("under options %d %q upgrades to %q with %v: %s held %v and %s holds %v", draw&3, data, out, changes, change.From, was, change.Path, now)
		}
	}
}
