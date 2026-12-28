package flags

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/lixenwraith/config"
)

func registered(t *testing.T, defaults map[string]any) *config.Config {
	t.Helper()
	c := config.New()
	for path, value := range defaults {
		if err := c.Register(path, value); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func parsed(t *testing.T, args ...string) *flag.FlagSet {
	t.Helper()
	fs := flag.NewFlagSet("app", flag.ContinueOnError)
	fs.String("p", "8080", "")
	fs.String("name", "", "")
	fs.String("c", "", "")
	fs.Bool("v", false, "")
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	return fs
}

// A generated flag carries its path's default as text, a typed flag where the
// default has one, and the set parses and binds back to the paths it was made
// of; a path no flag can be named for has none
func TestGenerateMakesAFlagPerPath(t *testing.T) {
	c := registered(t, map[string]any{
		"server.host": "localhost", "server.port": 8080, "limit": int64(1) << 40,
		"debug.enabled": false, "timeout": 30.5, "complex": map[string]any{"key": "value"}, "-dry": true,
	})
	fs := Generate(c)
	if n := 0; fs.Lookup("-dry") != nil || fs.Lookup("dry") != nil {
		t.Error("a path that starts with a dash got a flag")
	} else if fs.VisitAll(func(*flag.Flag) { n++ }); n != 6 {
		t.Errorf("%d flags, want 6", n)
	}
	for name, want := range map[string]string{
		"server.host": "localhost", "server.port": "8080", "limit": "1099511627776",
		"debug.enabled": "false", "timeout": "30.5", "complex": "map[key:value]",
	} {
		if f := fs.Lookup(name); f == nil || f.DefValue != want || f.Usage != "Config: "+name {
			t.Errorf("flag %s = %+v, want the default %q", name, f, want)
		}
	}
	if fs.SetOutput(io.Discard); fs.Parse([]string{"-server.port=x"}) == nil {
		t.Error("an int path's flag took text")
	}
	fs = Generate(c)
	if err := fs.Parse([]string{"-server.port=9090", "-debug.enabled", "word"}); err != nil {
		t.Fatal(err)
	}
	if err := c.BindFlags(Of(fs), nil); err != nil {
		t.Fatal(err)
	}
	port, _ := c.GetSource("server.port", config.SourceCLI)
	debug, _ := c.GetSource("debug.enabled", config.SourceCLI)
	_, host := c.GetSource("server.host", config.SourceCLI)
	if got := fmt.Sprintln(port, debug, host, c.Args()); got != "9090 true false [word]\n" {
		t.Errorf("bound %s", got)
	}
}

// Of gives config what the set parsed: the flags given, each by its Value's
// text, whether the set defines a name, and the words it left; a nil set is no
// set, which BindFlags and Build refuse
func TestOfIsTheSetConfigReads(t *testing.T) {
	names := map[string]string{"p": "server.port"}
	c := registered(t, map[string]any{"server.port": int64(80), "name": ""})
	if err := c.BindFlags(Of(parsed(t, "-p", "9090", "-v", "word", "-name=x")), names); err != nil {
		t.Fatal(err)
	}
	port, _ := c.GetSource("server.port", config.SourceCLI)
	_, named := c.GetSource("name", config.SourceCLI)
	if got := fmt.Sprintln(port, named, c.Args()); got != "9090 false [word -name=x]\n" {
		t.Fatalf("bound %s", got)
	}

	file := filepath.Join(t.TempDir(), "c.toml")
	if err := os.WriteFile(file, []byte("name = \"filed\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	build := func(fs *flag.FlagSet, flagName string) error {
		type settings struct {
			Server struct {
				Port int64 `toml:"port"`
			} `toml:"server"`
			Name string `toml:"name"`
		}
		var target settings
		_, err := config.NewBuilder().WithTarget(&target).WithFlags(Of(fs), names).
			WithFileDiscovery(config.FileDiscoveryOptions{CLIFlag: flagName}).Build()
		if err == nil && (target.Server.Port != 9090 || target.Name != "filed") {
			err = fmt.Errorf("built %+v", target)
		}
		return err
	}
	if err := build(parsed(t, "-c", file, "-p=9090"), "-c"); err != nil {
		t.Errorf("a set with discovery's flag: %v", err)
	}
	for _, tc := range []struct {
		err  error
		kind error
		text string
	}{
		{c.BindFlags(Of(parsed(t, "-p=x")), names), config.ErrTypeMismatch, "flag -p: takes a whole number"},
		{c.BindFlags(Of(parsed(t)), map[string]string{"q": "name"}), config.ErrNotConfigured, "flag -q: no such flag"},
		{c.BindFlags(Of(nil), nil), config.ErrNotConfigured, "nil flag set"},
		{build(nil, "-c"), config.ErrNotConfigured, "nil flag set"},
		{build(parsed(t), "-cfg"), config.ErrNotConfigured, "WithFileDiscovery: the flag set defines no flag -cfg"},
	} {
		if !errors.Is(tc.err, tc.kind) || fmt.Sprint(tc.err) != tc.text {
			t.Errorf("err = %v, want %q under %v", tc.err, tc.text, tc.kind)
		}
	}
}
