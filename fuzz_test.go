package config

import (
	"os"
	"path/filepath"
	"reflect"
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
		Level string `toml:"level"`
	} `toml:"sub"`
	Items []struct {
		Name string `toml:"name"`
		N    int64  `toml:"n"`
	} `toml:"items"`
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

// File contents never panic the loader, what LoadFile accepts decodes, and its
// save, unless a comment can hide text, holds only registered keys and loads back
// as the same values
func FuzzLoadFile(f *testing.F) {
	for _, s := range []string{"name = \"x\"\nport = 1", "tags = \"a,b\"\n[sub]\nlevel = \"debug\"", "ids = [1, 2]\n[meta]\nk = \"v\"", "on = true # c\r\n",
		"# head\n\nport = 1.0 # one\nx.y = 2\nsub = { level = \"a\" }\n\n[meta]\n\"q k\" = \"v\"\n",
		"# first\n[[items]]\nname = \"a\" # a\nn = 1\n\n[[items]]\nname = \"b\"\nextra = true\n",
		"# keep\nname = \"x\"\n# stale\nold = 1\nsub = { level = \"a\", gone = 2 }\n\n[retired]\nk = 1\n\"a.b\" = 3\n"} {
		f.Add([]byte(s))
	}
	// One file and one Config per worker: each LoadFile replaces the file source
	dir := f.TempDir()
	path, out := filepath.Join(dir, "c.toml"), filepath.Join(dir, "out.toml")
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
		if err := cfg.Save(out); err != nil {
			t.Fatalf("loaded %q, then its save: %v", data, err)
		}
		saved, _ := os.ReadFile(out)
		if tree, err := toml.NewParser(saved).Parse(); err != nil || len(toml.Unmapped(tree, &fuzzTarget{})) != 0 {
			t.Fatalf("saved %q as %q, keys no field takes: %v", data, saved, toml.Unmapped(tree, &fuzzTarget{}))
		}
		if err := back.LoadFile(out); err != nil {
			t.Fatalf("saved %q, then its load: %v", data, err)
		}
		if again, _ := back.AsStruct(); !reflect.DeepEqual(again, loaded) {
			t.Fatalf("saved %q reads %+v, not %+v", data, again, loaded)
		}
	})
}
