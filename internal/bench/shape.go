// Package bench holds the shapes config's benchmarks and probes measure: a
// terminal's settings of forty paths with their file, and a struct of any
// number of paths with its file, variables and arguments.
package bench

import (
	"bytes"
	"fmt"
	"reflect"
	"strings"
	"time"
)

// Segment is one table of a strip's list
type Segment[D any] struct {
	Text  string `toml:"text"`
	Every D      `toml:"every"`
}

// Terminal is a terminal's settings as config reads them
type Terminal = Settings[time.Duration]

// Settings is forty paths of a terminal's kind: tables, lists and maps. D is a
// duration, or text for a decoder that takes none.
type Settings[D any] struct {
	Shell    string            `toml:"shell"`
	Args     []string          `toml:"args"`
	Term     string            `toml:"term"`
	Frontend string            `toml:"frontend"`
	History  int               `toml:"history"`
	Env      map[string]string `toml:"env"`
	Keys     map[string]string `toml:"keys"`
	Font     struct {
		Family     string   `toml:"family"`
		Size       float64  `toml:"size"`
		Bold       bool     `toml:"bold"`
		Ligatures  bool     `toml:"ligatures"`
		Fallback   []string `toml:"fallback"`
		LineHeight float64  `toml:"line-height"`
	} `toml:"font"`
	Window struct {
		Columns     int     `toml:"columns"`
		Rows        int     `toml:"rows"`
		Padding     int     `toml:"padding"`
		Opacity     float64 `toml:"opacity"`
		Title       string  `toml:"title"`
		Fullscreen  bool    `toml:"fullscreen"`
		Decorations bool    `toml:"decorations"`
	} `toml:"window"`
	Cursor struct {
		Shape string `toml:"shape"`
		Blink bool   `toml:"blink"`
		Every D      `toml:"every"`
		Color string `toml:"color"`
	} `toml:"cursor"`
	Colors struct {
		Foreground string   `toml:"foreground"`
		Background string   `toml:"background"`
		Selection  string   `toml:"selection"`
		Palette    []string `toml:"palette"`
	} `toml:"colors"`
	Bell struct {
		Audible bool `toml:"audible"`
		Visual  bool `toml:"visual"`
		Length  D    `toml:"length"`
	} `toml:"bell"`
	Scroll struct {
		Lines      int     `toml:"lines"`
		Multiplier float64 `toml:"multiplier"`
		OnOutput   bool    `toml:"on-output"`
		OnKey      bool    `toml:"on-key"`
	} `toml:"scroll"`
	Strip struct {
		Show     bool         `toml:"show"`
		Position string       `toml:"position"`
		Left     []Segment[D] `toml:"left"`
		Right    []Segment[D] `toml:"right"`
		Every    D            `toml:"every"`
	} `toml:"strip"`
}

// Defaults is a Terminal as a program ships it
func Defaults() *Terminal {
	t := &Terminal{Shell: "/bin/sh", Args: []string{"-l"}, Term: "xterm-256color", Frontend: "auto", History: 10000}
	t.Env = map[string]string{"COLORTERM": "truecolor"}
	t.Keys = map[string]string{"ctrl+shift+c": "copy", "ctrl+shift+v": "paste"}
	t.Font.Family, t.Font.Size, t.Font.LineHeight, t.Font.Fallback = "monospace", 12, 1.2, []string{"emoji"}
	t.Window.Columns, t.Window.Rows, t.Window.Opacity, t.Window.Title, t.Window.Decorations = 80, 24, 1, "terminal", true
	t.Cursor.Shape, t.Cursor.Blink, t.Cursor.Every, t.Cursor.Color = "block", true, 500*time.Millisecond, "#ffffff"
	t.Colors.Foreground, t.Colors.Background, t.Colors.Selection = "#d0d0d0", "#101010", "#404040"
	t.Colors.Palette = []string{"#000000", "#cc0000", "#00cc00", "#cccc00", "#0000cc", "#cc00cc", "#00cccc", "#cccccc"}
	t.Bell.Visual, t.Bell.Length = true, 100*time.Millisecond
	t.Scroll.Lines, t.Scroll.Multiplier, t.Scroll.OnKey = 3, 1, true
	t.Strip.Show, t.Strip.Position, t.Strip.Every = true, "top", time.Second
	t.Strip.Left = []Segment[time.Duration]{{Text: "{group}"}}
	return t
}

// File is a terminal's settings file, 1 KB
const File = `# terminal settings
shell = "/bin/zsh"
args = ["-l", "-i"]
term = "xterm-256color"
frontend = "nested"
history = 100000

[env]
COLORTERM = "truecolor"
EDITOR = "vi"

[keys]
"ctrl+shift+c" = "copy"
"ctrl+shift+v" = "paste"
"ctrl+shift+t" = "tab-new"
"ctrl+shift+w" = "tab-close"

[font]
family = "Iosevka"
size = 13.5
ligatures = true
fallback = ["Noto Sans Mono", "Noto Color Emoji"]
line-height = 1.15

[window]
columns = 120
rows = 40
padding = 2
opacity = 0.95
title = "alt"

[cursor]
shape = "bar"
blink = false
every = "600ms"
color = "#ffcc00"

[colors]
foreground = "#c5c8c6"
background = "#1d1f21"
selection = "#373b41"
palette = ["#1d1f21", "#cc6666", "#b5bd68", "#f0c674", "#81a2be", "#b294bb", "#8abeb7", "#c5c8c6"]

[bell]
audible = false
visual = true
length = "80ms"

[scroll]
lines = 5
multiplier = 1.5
on-output = false
on-key = true

[strip]
show = true
position = "bottom"
every = "2s"

[[strip.left]]
text = "{group}"

[[strip.left]]
text = "{clock}"
every = "1s"

[[strip.right]]
text = "{host}"
`

// Sized is File grown to size bytes by keys of its [keys] table, a comment each
func Sized(size int) []byte {
	head, tail, _ := strings.Cut(File, "\n[font]")
	var b bytes.Buffer
	b.WriteString(head)
	for i := 0; b.Len()+len(tail)+7 < size; i++ {
		fmt.Fprintf(&b, "\"ctrl+alt+k%06d\" = \"command-%06d\" # bound %d\n", i, i, i)
	}
	b.WriteString("\n[font]" + tail)
	return b.Bytes()
}

// TerminalEnv is a terminal's variables under the prefix TERMINAL_
var TerminalEnv = []string{"TERMINAL_SHELL=/bin/bash", "TERMINAL_HISTORY=5000", "TERMINAL_FONT_SIZE=14", "TERMINAL_FONT_FALLBACK=Symbols,Emoji", "TERMINAL_WINDOW_FULLSCREEN=true", "TERMINAL_CURSOR_EVERY=400ms"}

// TerminalArgs is a terminal's command line
var TerminalArgs = []string{"--shell=/bin/fish", "--window.columns", "132", "--window.fullscreen", "--font.fallback=Symbols,Emoji", "--bell.length=50ms", "--", "-c", "true"}

// kinds are a generated table's ten fields, a default and a file's text each
var kinds = [10]struct {
	value any
	text  string
}{
	{"value", `"file"`}, {int(1), "7"}, {true, "false"}, {1.5, "2.5"}, {time.Second, `"30s"`},
	{[]string{"a", "b"}, `["x", "y", "z"]`}, {map[string]string{"k": "v"}, `{ k = "w", l = "x" }`},
	{int64(2), "9"}, {uint16(3), "80"}, {"text", `"other"`},
}

// Shape is a pointer to a struct of n paths with their defaults: tables t000,
// t001, ... of ten fields f0 to f9, one of each kind
func Shape(n int) any { return shape(n, false) }

// Plain is Shape with text in place of each duration, for a decoder that takes none
func Plain(n int) any { return shape(n, true) }

func shape(n int, plain bool) any {
	kinds := kinds
	if plain {
		kinds[4].value = "1s"
	}
	var tables []reflect.StructField
	for t := 0; t*10 < n; t++ {
		var fields []reflect.StructField
		for f := 0; f < 10 && t*10+f < n; f++ {
			fields = append(fields, reflect.StructField{Name: fmt.Sprintf("F%d", f), Type: reflect.TypeOf(kinds[f].value), Tag: reflect.StructTag(fmt.Sprintf(`toml:"f%d"`, f))})
		}
		tables = append(tables, reflect.StructField{Name: fmt.Sprintf("T%03d", t), Type: reflect.StructOf(fields), Tag: reflect.StructTag(fmt.Sprintf(`toml:"t%03d"`, t))})
	}
	v := reflect.New(reflect.StructOf(tables))
	for t := range tables {
		for f := 0; f < v.Elem().Field(t).NumField(); f++ {
			v.Elem().Field(t).Field(f).Set(reflect.ValueOf(kinds[f].value))
		}
	}
	return v.Interface()
}

// each calls line for every path of Shape(n): its table, its field and its kind
func each(n int, line func(table string, field int)) {
	for i := 0; i < n; i++ {
		line(fmt.Sprintf("t%03d", i/10), i%10)
	}
}

// ShapeFile is a file that sets every path of Shape(n)
func ShapeFile(n int) []byte {
	var b bytes.Buffer
	each(n, func(table string, field int) {
		if field == 0 {
			fmt.Fprintf(&b, "\n[%s]\n", table)
		}
		fmt.Fprintf(&b, "f%d = %s\n", field, kinds[field].text)
	})
	return b.Bytes()
}

// ShapeEnv is the variables, under the prefix SHAPE_, of four paths in ten of Shape(n)
func ShapeEnv(n int) []string {
	var env []string
	each(n, func(table string, field int) {
		if text := [10]string{0: "env", 1: "5", 2: "false", 5: "p,q"}[field]; text != "" {
			env = append(env, fmt.Sprintf("SHAPE_%s_F%d=%s", strings.ToUpper(table), field, text))
		}
	})
	return env
}

// ShapeArgs is a command line that sets four paths in ten of Shape(n)
func ShapeArgs(n int) []string {
	var args []string
	each(n, func(table string, field int) {
		switch key := fmt.Sprintf("--%s.f%d", table, field); field {
		case 0:
			args = append(args, key+"=arg")
		case 1:
			args = append(args, key, "6")
		case 2:
			args = append(args, key)
		case 5:
			args = append(args, key+"=p,q")
		}
	})
	return args
}
