# config

Thread-safe configuration from TOML files, environment variables, command-line
arguments and registered defaults. Requires Go 1.27.1. The only runtime dependency
is [lixenwraith/toml](https://github.com/lixenwraith/toml).

```go
package main

import (
    "log"
    "time"
    "github.com/lixenwraith/config"
)

type Settings struct {
    Port uint16 `toml:"port"`
    Timeout time.Duration `toml:"timeout"`
}

func main() {
    initial := Settings{Port: 8080, Timeout: 5 * time.Second}
    cfg, err := config.NewBuilder().
        WithTarget(&initial).
        WithFile("config.toml").
        WithEnvPrefix("APP_").
        WithArgs([]string{"--port=9090"}).
        Build()
    if err != nil { log.Fatal(err) }
    latest, err := cfg.AsStruct()
    if err != nil { log.Fatal(err) }
    log.Printf("%+v", latest.(*Settings))
}
```

```toml
# Service settings
timeout = "10s"
port = 8080
```

Precedence is CLI > environment > file > default. Register paths with `Register`
or structs with `RegisterStruct`; defaults define the types used to validate new
values. `LoadFile`, `LoadEnv` and `LoadCLI` replace their complete source. A failed
source load keeps its previous values. Removing an environment variable, CLI flag
or file key removes the old override on the next load.

`Get` returns a detached raw source value: environment and CLI values remain
strings, TOML integers are int64. `GetTyped[T]`, `Scan`, `ScanSource`, `ScanTyped[T]`
and `ScanMap` provide checked conversions. Errors leave destinations unchanged;
missing struct fields retain their existing values. `AsStruct` returns a detached
snapshot on every call. Build fills `WithTarget` once; subsequent reloads never
mutate that caller-owned object.

## Values

- Only TOML files and `toml` tags. Paths are dot-separated TOML bare keys, at most
  128 deep; numeric segments and overlapping registrations (`server` beside
  `server.port`) are refused. Embedded fields are not promoted, and recursive
  struct schemas are unsupported.
- A value converts to its path's default type or is refused at once: overflow,
  negative unsigned input, fractional integers, non-finite floats and
  integer-to-float precision loss fail, while float64 to float32 may round within
  range. A uint64 above MaxInt64 is held but cannot be saved.
- Strings take decimal numbers, booleans, durations, RFC 3339 times, IP addresses,
  CIDR networks and URLs. For a list path, environment and command-line text
  splits at commas; a string from a file, `Set` or `ScanMap` is one element, as
  those have native arrays and a pattern may hold a comma. There are no decode
  hooks and no `encoding.TextUnmarshaler` calls.
- Errors name the path, never the value, and quote the text they echo. Untyped nil
  defaults leave the type open; typed nil pointers keep theirs. Cyclic, deep or
  unsupported graphs are refused when admitted.
- Every value, default, option and clone owns its containers; `AsStruct` returns
  snapshots, never live objects.
- A file is read up to MaxFileSize, DefaultMaxFileSize (10 MiB) unless set. A save
  writes only registered paths, dropping the keys no registration names, edits the
  loaded file's text in place to keep the rest's comments and layout, keeps the
  file's mode (0600 for a new one), and writes nothing its own load would refuse.

## Watching

```go
changes := cfg.WatchWithOptions(config.DefaultWatchOptions())
defer cfg.StopAutoUpdate()
for event := range changes {
    // Events are hints; always read the latest complete state.
    log.Print(event)
    latest, err := cfg.AsStruct()
    if err != nil { log.Print(err); continue }
    _ = latest.(*Settings)
}
```

The watcher fingerprints file contents, waits for a quiet debounce interval, then
validates and publishes. Invalid edits, timeouts, deletion and a permission change,
reported once before the next edit applies, retain the last valid state. Cancelled,
expired or superseded reloads cannot publish. Stop closes subscriptions
synchronously; a new Watch call can restart watching. Notifications are buffered and
best effort.

## Documentation

- [Quick start](doc/quick-start.md), [builder](doc/builder.md), [access](doc/access.md)
- [Files and saving](doc/file.md), [environment](doc/env.md), [CLI](doc/cli.md)
- [Live reconfiguration](doc/reconfiguration.md), [validation](doc/validator.md)
- [Architecture](doc/architecture.md)

Run `go test -race ./...` and `go vet ./...`. CI also executes the 386 suite,
cross-compiles for Windows and runs bounded numeric conversion fuzzing.

BSD-3-Clause; see LICENSE.
