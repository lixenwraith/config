// Package flags gives config the standard library's flag sets: Of reads a
// parsed one for BindFlags and WithFlags, Generate makes one of a Config's
// paths. config imports no flag, so a program that parses none links none.
package flags

import (
	"flag"
	"fmt"

	"github.com/lixenwraith/config"
)

// Of is fs as config reads a flag set, nil for a nil one, which config refuses.
// A flag's text is its Value's String: a flag.Func or BoolFunc gives none, and
// a list flag's String must join its elements with commas.
func Of(fs *flag.FlagSet) config.Flags {
	if fs == nil {
		return nil
	}
	return flagSet{fs}
}

type flagSet struct{ fs *flag.FlagSet }

func (s flagSet) Defined(name string) bool { return s.fs.Lookup(name) != nil }
func (s flagSet) Args() []string           { return s.fs.Args() }
func (s flagSet) Each(set func(name, value string)) {
	s.fs.Visit(func(f *flag.Flag) { set(f.Name, f.Value.String()) })
}

// Generate returns a flag set with a flag per registered path, its default the
// path's. A path that starts with a dash has none: flag takes no such name.
func Generate(c *config.Config) *flag.FlagSet {
	fs := flag.NewFlagSet("config", flag.ContinueOnError)
	for path, value := range c.GetRegisteredPathsWithDefaults() {
		if path[0] == '-' {
			continue
		}
		usage := "Config: " + path
		switch v := value.(type) {
		case bool:
			fs.Bool(path, v, usage)
		case int64:
			fs.Int64(path, v, usage)
		case int:
			fs.Int(path, v, usage)
		case float64:
			fs.Float64(path, v, usage)
		case string:
			fs.String(path, v, usage)
		default:
			fs.String(path, fmt.Sprintf("%v", v), usage)
		}
	}
	return fs
}
