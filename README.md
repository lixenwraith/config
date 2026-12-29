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
  runtime > command line > environment > file > default; a map marked `overlay`
  is its default's keys with each source's laid over them
  ([marks](doc/access.md#marks)). `Set` writes the runtime
  source, which no load replaces. `LoadFile`, `LoadEnv` and `LoadCLI` replace
  their whole source: a key, variable or flag that is gone takes its override away.
- Publication: every change is checked whole before readers see it, each value
  against its path's default type, then the required paths and the validators.
  A refused change returns the error and leaves the prior state.
- Reads: `Get` returns a detached raw value (environment and command-line values
  are strings, a list path's strings or a bare switch's true; TOML integers are
  int64). `GetTyped[T]`, `Scan` and `AsStruct` convert, and a failed conversion
  leaves its destination unchanged. Build fills `WithTarget` once; later states
  come from `AsStruct`, a new copy at every call.
- Errors: `errors.Is` gives the kind, `errors.As` a `*KeyError` its path, and a
  load's text starts with the place (the file, the variable, the `--key`, the
  flag), but for a nil store or flag set and a required path's or a validator's
  refusal.

## Values

- Only TOML documents and `toml` tags. Paths are dot-separated TOML bare keys, at
  most 128 deep; a numeric segment and overlapping registrations (`server` beside
  `server.port`) are refused. Embedded fields are not promoted. `RegisterStruct`
  refuses a tag holding a dot, a type that contains itself, a `single` or
  `overlay` tag on a type that takes none, and a field whose struct type has no
  exported field unless it is tagged `toml:"-"`.
- A value converts to its path's default type or is refused at its path:
  overflow, negative unsigned input, fractional integers, non-finite floats and
  integer-to-float precision loss fail, while float64 to float32 may round within
  range. A `time.Duration` takes a number with a unit (`"30s"`), never a bare
  number. A uint64 above MaxInt64 is held but cannot be saved.
- Strings take decimal numbers, booleans, durations, RFC 3339 times, IP addresses,
  CIDR networks and URLs. For a list path, environment and command-line text
  splits at commas, a string from `Set` or `ScanMap` is one element, and a file's
  string is refused: a file writes a list, unless the path is marked `single`,
  where one value is the list of that one. There are no decode hooks and no
  `encoding.TextUnmarshaler` calls.
- A conversion error names the path, never the value; a text an error does echo
  is quoted, its control runes escaped. Untyped nil defaults leave the type open;
  typed nil pointers keep theirs.
- Every value, default, option and clone owns its containers.
- A file is read up to `SecurityOptions.MaxFileSize`, DefaultMaxFileSize (10 MiB)
  when zero. A write replaces the file by rename, keeping its mode and owner
  (0600 for a new one), and never writes text that does not parse or that the
  store refuses (size, path). Save keeps the keys no path takes, but in a
  list's table none pairs with ([documents](doc/document.md)), so a
  `StrictKeys` load may still refuse what it wrote.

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
the reload as any other change. `WatchOptions.Notify = config.SystemNotify` has
the system wake it in place of the poll interval ([live
reconfiguration](doc/reconfiguration.md)). An edit that fails to parse, a value
or a state that is refused, a timeout and a deletion keep the last valid state
and are told as events. `Unwatch` ends one subscription, `StopAutoUpdate` all of
them.

## Cost

For a program of forty paths and a 1 KB file, on linux/amd64
([performance](doc/performance.md) has every row, how it was taken and what is
left of each):

```
                           time      bytes   allocations
Build with the file       57 us     23,506       238      toml alone, read and decode: 23 us, 105
Build with no source      17 us     10,152       129
Get of a number           21 ns          0         0      GetTyped: 36 ns, 0
Scan into the struct     5.5 us      1,480        14      AsStruct: 3.2 us, 12
Set                      2.2 us      5,352         7
a Config at rest                    14,513
```

A stripped binary grows by 397 KB over one that decodes the file by toml alone,
by 381 KB where the program links `net`, `flag`, `regexp` and `context` anyway:
config imports none of the first three, and a program gets them with
`config/address`, `config/flags` and `config/pattern` when it uses those.
Nothing of config's own runs before `main`. A watcher's poll of a file at rest
is one stat, and one the system wakes (`Notify: config.SystemNotify`) polls once
a minute at rest.

## Moving from v0.9.1

- `flag`, `regexp` and `net` are no longer imported. A flag set is read through
  the `Flags` interface: `cfg.BindFlags(flags.Of(fs), names)`,
  `builder.WithFlags(flags.Of(fs), names)`, and `GenerateFlags()` is
  `flags.Generate(cfg)`, of `github.com/lixenwraith/config/flags`.
- `Pattern(expr)` is `pattern.Match(expr)`; `IPAddress`, `IPv4Address`,
  `IPv6Address`, `IPv4Any` and `IPv6Any` are `address.IP`, `address.IPv4`,
  `address.IPv6`, `address.IPv4Any` and `address.IPv6Any`.
- `WatchOptions.Notify = config.SystemNotify` wakes the watcher on the system's
  reports (inotify, kqueue) in place of the poll at rest; `WatchOptions` no
  longer compares with `==`. The kqueue side is compiled for its hosts and was
  not run by this release's tests.
- A typed read of a path marked `single` sees the list: `GetTyped` of a scalar
  there is refused, as a `Scan` into such a field is.
- An open table marked `overlay` is laid over, and persisted, by the names its
  key function gives, no longer by its keys as spelled.
- New: `Unmark`, `Marked`. toml v0.17.0: an upgrade's rename into a table
  written inline is made.

## Moving from v0.8.1

- A refusal names what it refuses and where: `KeyError` gains `Key`, the
  element as `UnknownKeys` spells one, and `Line`, and `UnknownKeysError` gains
  `Lines`. A document's refusal reads `config file "app.toml": hosts[1].name,
  line 9: takes text`, where v0.8.1 read `hosts: index 1: name: takes text`.
  `KeyError.Path` is the registered path as before: match by kind and by
  `Path`, never by text.
- The watcher tells a change by the file's stat by default (`CheckStat`): a file
  at rest is not read. `WatchOptions.Check = CheckContent` reads and
  fingerprints it at every poll, as v0.8.1 did
  ([live reconfiguration](doc/reconfiguration.md)).
- An upgrade of a document that already holds every key the template sets cuts
  and fills nothing: a template toml cannot cut no longer fails such an upgrade,
  and an open table's key function is not called there for the template's keys.
- `Save` reads a document's comments alone to refuse one that can hide text,
  where it formatted the whole document and refused whatever the formatter did.
- A registration that overlaps others names the first of them in path order,
  where v0.8.1 named any.
- A document is told changed by a 128-bit fingerprint keyed per process, no
  longer by its SHA-256.
- A store call asks the system who it runs as once, where each check asked.
- New: the marks `single` and `overlay` (`SetSingle`, `SetOverlay` and the field
  tags of those names, [marks](doc/access.md#marks)); `UpgradeOptions`, by
  which an upgrade keeps the keys it does not know and renames an old key to
  the path that took its place ([documents](doc/document.md#upgrade-options)),
  with `ChangeKept`, `ChangeRenamed` and `Change.From`; `WatchCheck`.
- toml v0.16.0.

## Moving from v0.5.0

- A value of another kind reads by what its path takes, no longer in Go's types:
  `port: takes a whole number from 0 to 65535`, `on: takes true or false`,
  `server: takes a table`. Match a refusal by its kind, never by its text.
- `Update` reads and edits again, twice, when its store's document was replaced
  between the read and the write, so `edit` may run three times; then it fails
  with `ErrStoreChanged`, which v0.5.0 returned unnamed. It takes the store's
  lock before its turn in the process, so a store's `Lock` may run while another
  store's update does.
- An upgrade drops any number of keys for two parses: a document of thousands of
  keys no path takes upgrades, where v0.5.0 refused it past the edit budget.
- toml v0.11.0: a file that opens with a byte order mark loads, and a save that
  changes a file writes LF line ends throughout, the mark and CRLF ends gone.
- New: `SecurityOptions.RefusePerm`, `FileStore.DirMode`, `Memory`, and a
  `Change.Err` that matches `ErrTypeMismatch` or `ErrValidation`.

## Moving from v0.4.0

- New refusals:
  - A `names` key the flag set does not define, given or not, fails `BindFlags`
    and Build with `ErrNotConfigured`; so does, with `WithFlags`, a discovery
    `CLIFlag` the set lacks, `DefaultDiscoveryOptions`' `--config` included.
  - Links of another user on a store's path are judged, not the file's alone;
    see [files](doc/file.md). Root's or the writer's own link is refused in a
    directory another user, or a group not the writer's own, may write (for
    root, any group), and in a sticky one such as /tmp: place such a link where
    only root and the writer write. Where one other user alone may write, it
    leads only to what that user owns. Root's store through a directory it may
    not read, where another user or a group may change a name, is refused.
  - On Unix, a `..` after a directory not yet made is refused, as the system
    refuses it, and nothing is made.
  - Under EnforceFileOwnership, a new file whose `Mode` lets its group or others
    write it fails with `ErrFileMode`, and one where owners cannot be checked is
    refused, as a load there is.
  - `Update` over a `FileStore`, and the saves through it, refuse a file made,
    replaced or removed between their read and their write ("the file was
    replaced while it was checked").
  - A `WithStore(nil)` nothing later replaces fails Build, and a nil
    `*FileStore` given to a Config fails, with `ErrNotConfigured`, where v0.4.0
    built on the defaults or panicked.
  - An `Upgrade`, `Persist` or `Save` that would pass the edit budget fails at
    once with `ErrFileFormat`, where v0.4.0 might finish it slowly.
- Errors match a kind beside their origin: `--key needs a value` and two flags
  that disagree `ErrTypeMismatch`, a variable two paths share `ErrInvalidPath`, a
  nil flag set `ErrNotConfigured`. An unsigned value TOML cannot hold is a
  `*KeyError` at its path, its value no longer in the text. A save's error names
  the directory or link that refused it; control runes in variable and flag
  names are escaped.
- A save keeps a list table's keys no path takes, where it pairs with a held
  one, when other tables are added or removed; v0.4.0 dropped them.
- Discovery searches `$HOME/.config` when `XDG_CONFIG_HOME` is relative.
- `UnknownKeys(SourceEnv)` leaves out discovery's `EnvVar`, and `ExportEnv` a
  variable two paths share.
- The watcher:
  - follows no file the precedence leaves out at Build, and follows the file as
    loaded, not a `*FileStore` changed after
  - tells refused bytes again when they come back after another version, a
    failed read or a deletion
  - tells a mode change from 0000
  - writes each line break of a validator's text, U+2028 and the like, as `; `

## Documentation

- [Quick start](doc/quick-start.md), [builder](doc/builder.md), [access](doc/access.md)
- [Files and stores](doc/file.md), [documents](doc/document.md),
  [environment](doc/env.md), [command line](doc/cli.md)
- [Validation](doc/validator.md), [errors](doc/error.md),
  [live reconfiguration](doc/reconfiguration.md)
- [Architecture](doc/architecture.md), [performance](doc/performance.md),
  [to do](doc/todo.md)

`go doc -all .` is the reference. Run `go test ./...` and `go vet ./...`; CI adds
the race detector, the 386 suite, a Windows cross-compile, a js/wasm build, a
check that crypto/tls, net/http, os/exec, os/signal, flag, regexp and net stay
out of the package's imports, and a fuzz target.

BSD-3-Clause; see LICENSE.
