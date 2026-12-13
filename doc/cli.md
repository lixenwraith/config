# Command-line arguments

`LoadCLI(args)` replaces the whole command-line source: an omitted flag loses its
override, and an empty list clears the source. Its errors match `ErrCLIParse` and
name the `--key`. The Builder reads `os.Args[1:]`; `WithArgs(nil)` reads none.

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
- Values remain strings, checked against the registered types before publication;
  a list or array path splits them at commas.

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

```go
fs := flag.NewFlagSet("app", flag.ContinueOnError)
fs.Int("p", 8080, "listening port")
verbose := fs.Bool("v", false, "the program's own flag, bound to no path")
if err := fs.Parse(os.Args[1:]); err != nil {
	return err
}
if err := cfg.BindFlags(fs, map[string]string{"p": "server.port"}); err != nil {
	return err
}
log.Print(*verbose, cfg.Args())
```

- `BindFlags(fs, names)` replaces the command-line source with the flags fs
  parsed, those given alone. A flag sets the path `names` maps its name to, else
  the path of its own name; a flag that names no path is the program's own and is
  skipped.
- A mapped path that is not registered is an error, whether its flag was given or
  not, as are two given flags mapped to one path with different text. Errors read
  `flag -p: ...` and match `ErrCLIParse`.
- `Args()` is then the flag set's own; the flags have no unknown keys.
- Builder `WithFlags(fs, names)` binds the set inside Build, in place of the
  arguments; fs may be parsed any time before Build.
- `GenerateFlags()` returns a flag set with a flag per registered path.
