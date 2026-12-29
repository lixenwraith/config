# Command-line arguments

`LoadCLI(args)` replaces the whole command-line source: an omitted flag loses its
override, and an empty list clears the source. Its errors match `ErrCLIParse` and,
but for a required path's or a validator's refusal, name the `--key`. The Builder
reads `os.Args[1:]`; `WithArgs(nil)` reads none.

## Grammar

The registered paths decide how an argument is read.

- `--server.port=9000` sets a path.
- `--server.port 9000` takes the next word only for a registered path that is no
  boolean, and never a word starting with `--`: `--dir --debug` fails with
  `--dir needs a value`, while `--offset -5` is -5.
- A bare `--debug` is true on a `bool` or `*bool` path, and takes no word:
  `--debug false` is true and the word `false`. False is `--debug=false`. A path
  registered without a type is no boolean, and needs a value.
- The last repeat of a key wins. Each key is its own: `--a=x` neither replaces nor
  drops `--a.b=1`.
- Everything after `--`, and every argument that is no `--` flag (a word, a
  `-q`), is a word: `Args()` lists them in order. There is no short-flag parser.
- A key is a path as Register takes one; any other (`--=x`, `--a..b`) fails the
  load.
- A value is held raw: a string, a list or array path's strings split at commas,
  a bare switch's true. It is checked against the registered types before
  publication.

## Unknown keys

- `UnknownKeys(SourceCLI)`: the keys of the last load that no registration takes,
  sorted, without their dashes. An unknown key's `=value` is dropped and its next
  word stays a word.
- `UnknownKeys(SourceFile)` and `UnknownKeys(SourceEnv)` answer the same for the
  [file](file.md) and the [environment](env.md).
- `LoadOptions.StrictKeys` (`WithStrictKeys`): an unknown command-line or file key
  fails its load before anything is published, with a `*UnknownKeysError`
  (`--prot: unknown key`). Off by default; a variable and a word are never
  refused so.

## Flags

For short flags, usage text or aliases, parse a `flag.FlagSet` and bind it.
`config/flags` reads the set for config, which imports no `flag` itself.

```go
fs := flag.NewFlagSet("app", flag.ContinueOnError)
fs.Int("p", 8080, "listening port")
verbose := fs.Bool("v", false, "the program's own flag, bound to no path")
if err := fs.Parse(os.Args[1:]); err != nil {
	return err
}
if err := cfg.BindFlags(flags.Of(fs), map[string]string{"p": "server.port"}); err != nil {
	return err
}
log.Print(*verbose, cfg.Args())
```

- `flags.Of(fs)` is the set as config reads one, a `config.Flags`: whether it
  defines a name, each flag given with its text, the words left. A nil set
  gives nil, which is refused. A program with a parser of its own implements
  the three methods.
- `BindFlags(set, names)` replaces the command-line source with the flags the set
  parsed, those given alone. A flag sets the path `names` maps its name to, else
  the path of its own name; a flag that names no path is the program's own and is
  skipped.
- A flag's text is its Value's `String()`: a `flag.Func` or `BoolFunc` flag has
  none, and a list flag's `String` must join its elements with commas.
- A name in `names` the set does not define (`flag -conifg: no such flag`,
  `ErrNotConfigured`), or whose path is not registered (`ErrPathNotRegistered`),
  is an error, whether its flag was given or not, as are two given flags mapped to
  one path with different text. Errors match `ErrCLIParse` and, but for a nil set
  and a required path's or a validator's refusal, read `flag -p: ...`.
- `Args()` is then the flag set's own; the flags have no unknown keys.
- Builder `WithFlags(set, names)` binds the set inside Build, in place of the
  arguments; it may be parsed any time before Build.
- `flags.Generate(cfg)` returns a `flag.FlagSet` with a flag per registered
  path, but one that starts with a dash, a name no flag can have.
