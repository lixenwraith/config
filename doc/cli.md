# Command-line arguments

`LoadCLI` accepts `--server.port=9000`, `--server.port 9000`, and bare boolean flags
such as `--debug`. A bare flag is the boolean true, so on a path that is not
boolean (`--dir --debug`) it fails with "--dir needs a value". Arguments after `--`
are positional and are not parsed. There is no short-flag parser; use Go's flag
package when that interface is needed. A key is a path as Register takes one, its
syntax and depth: any other, `--=x` too, fails the load. Each key is its own, so
`--a=x` neither replaces nor drops `--a.b=1`; the last of a repeated key wins.

Values remain strings and are validated against registered types before publication;
a slice or array path splits them at commas. Each successful call replaces the
complete CLI source, including an empty argument list. Omitted flags lose their
previous overrides. Unknown paths are recorded in `UnknownCLIKeys` in sorted order,
followed by the arguments before `--` that are no `--` flag (a positional word, a
`-q`), and are not registered. The returned list is a copy, which only a CLI load
or a reset changes.

`GenerateFlags` creates a flag.FlagSet from defaults. `BindFlags` atomically replaces
the CLI source with explicitly visited flags, rejects unregistered flags, and uses
the same checked conversions. Repeated flags resolve to the last value. Invalid
values leave the prior CLI source and unknown-key list intact.

The Builder reads os.Args by default. Use `WithArgs(nil)` to disable CLI loading for
that build or supply an explicit argument slice for deterministic initialization.
