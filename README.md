# config

Thread-safe configuration from a TOML document, environment variables,
command-line arguments, registered defaults and what the running program sets.
Requires Go 1.27.1. The only dependency is
[lixenwraith/toml](https://github.com/lixenwraith/toml).

```go
package main

import (
	"log"
	"time"

	"github.com/lixenwraith/config"
)

type Settings struct {
	Port    uint16        `toml:"port"`
	Timeout time.Duration `toml:"timeout"`
}

func main() {
	settings := Settings{Port: 8080, Timeout: 5 * time.Second}
	cfg, err := config.NewBuilder().
		WithTarget(&settings).
		WithFile("config.toml").
		WithEnvPrefix("APP_").
		WithArgs([]string{"--port=9090"}).
		Build()
	if cfg == nil {
		log.Fatal(err) // a missing file alone comes with the Config
	}
	log.Printf("%+v", settings)

	if err := cfg.Set("timeout", "30s"); err != nil {
		log.Fatal(err)
	}
	latest, err := cfg.AsStruct()
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("%+v", latest.(*Settings))
}
```

```toml
# Service settings
timeout = "10s"
port = 8080
```

## Rules

- Sources: a path's value comes from the first source that holds one, by default
  runtime > command line > environment > file > default. `Set` writes the runtime
  source, which no load replaces. `LoadFile`, `LoadEnv` and `LoadCLI` replace
  their whole source: a key, variable or flag that is gone takes its override away.
- Publication: every change is checked whole before readers see it, each value
  against its path's default type, then the required paths and the validators.
  A refused change returns the error and leaves the prior state.
- Reads: `Get` returns a detached raw value (environment and command-line values
  are strings, TOML integers int64). `GetTyped[T]`, `Scan` and `AsStruct` convert,
  and a failed conversion leaves its destination unchanged. Build fills
  `WithTarget` once; later states come from `AsStruct`, a new copy at every call.
- Errors: `errors.Is` gives the kind, `errors.As` a `*KeyError` its path, and the
  text starts with the place: the file, the variable, the `--key`.

## Values

- Only TOML documents and `toml` tags. Paths are dot-separated TOML bare keys, at
  most 128 deep; a numeric segment and overlapping registrations (`server` beside
  `server.port`) are refused. Embedded fields are not promoted. `RegisterStruct`
  refuses a tag holding a dot, a type that contains itself, and a field whose
  struct type has no exported field unless it is tagged `toml:"-"`.
- A value converts to its path's default type or is refused at its path:
  overflow, negative unsigned input, fractional integers, non-finite floats and
  integer-to-float precision loss fail, while float64 to float32 may round within
  range. A `time.Duration` takes a number with a unit (`"30s"`), never a bare
  number. A uint64 above MaxInt64 is held but cannot be saved.
- Strings take decimal numbers, booleans, durations, RFC 3339 times, IP addresses,
  CIDR networks and URLs. For a list path, environment and command-line text
  splits at commas; a string from a file, `Set` or `ScanMap` is one element. There
  are no decode hooks and no `encoding.TextUnmarshaler` calls.
- A conversion error names the path, never the value; a text an error does echo
  is quoted, its control runes escaped. Untyped nil defaults leave the type open;
  typed nil pointers keep theirs.
- Every value, default, option and clone owns its containers.
- A file is read up to `SecurityOptions.MaxFileSize`, DefaultMaxFileSize (10 MiB)
  when zero. A write replaces the file by rename, keeping its mode and owner
  (0600 for a new one), and never writes what its own load would refuse.

## Watching

```go
changes := cfg.WatchWithOptions(config.DefaultWatchOptions())
defer cfg.StopAutoUpdate()
for event := range changes {
	// Events are hints; always read the latest complete state.
	log.Print(event)
	latest, err := cfg.AsStruct()
	if err != nil {
		log.Print(err)
		continue
	}
	_ = latest.(*Settings)
}
```

The watcher polls the file, waits for a quiet debounce interval, then publishes
the reload as any other change. An edit that fails to parse, a value or a state
that is refused, a timeout and a deletion keep the last valid state and are told
as events. `Unwatch` ends one subscription, `StopAutoUpdate` all of them.

## Moving from v0.3.3

- `UnknownCLIKeys` is gone: `UnknownKeys(SourceCLI)` lists the keys, `Args` the
  words.
- `Reset`, `ResetSource` and `SetLoadOptions` return an error;
  `BindFlags(fs, names)` takes a name map, and skips a flag that names no path.
- `Set` writes the runtime source, which outranks the command line. A nil value
  takes a source's value away.
- Environment names need a prefix or a custom transform; without either only a
  path's own variable (`env` tag, `RegisterWithEnv`) is read. A `-` in a path is
  `_` in the name.
- `--key value` takes the next word only for a registered path that is no
  boolean; a bare `--key` is true only on a boolean path.
- Validators and required paths judge every change after Build, not Build alone;
  `Quick` returns no Config with a fatal error.
- An error has one kind: a file's failure is `ErrFileAccess` only when the file
  could not be read or was refused by a check.
- New refusals: a bare number on a `time.Duration` path; the three of
  `RegisterStruct` under Values (an embedded `sync.Mutex` needs `toml:"-"`); a
  second `Build`; a typed validator without `WithTarget`; an `EnvWhitelist` path
  that is not registered.
- A save removes no key, and edits the text the destination holds now.
- Discovery never probes the working directory unless `UseCurrentDir` is set.

## Documentation

- [Quick start](doc/quick-start.md), [builder](doc/builder.md), [access](doc/access.md)
- [Files and stores](doc/file.md), [documents](doc/document.md),
  [environment](doc/env.md), [command line](doc/cli.md)
- [Validation](doc/validator.md), [errors](doc/error.md),
  [live reconfiguration](doc/reconfiguration.md)
- [Architecture](doc/architecture.md), [to do](doc/todo.md)

`go doc -all .` is the reference. Run `go test ./...` and `go vet ./...`; CI adds
the race detector, the 386 suite, a Windows cross-compile and a fuzz target.

BSD-3-Clause; see LICENSE.
