# Builder

`NewBuilder` collects defaults, an optional typed target, file, environment and CLI
settings. Build registers defaults, loads each configured source, checks required
paths, runs Config validators and then typed validators. Missing files are nonfatal
only when other loading and validation succeeds.

- `WithDefaults(value)`: explicit struct defaults
- `WithTarget(&value)`: the target type and fallback defaults; Build fills it once
- `WithPrefix("section")`: prefixes the registered paths and the snapshot's section
- `WithFile(path)`: the TOML file; a missing one can be watched for its creation
- `WithFileDiscovery(options)`: the CLI flag's file, else the variable's, else the
  first found in the directories; the flag read leaves the arguments
- `WithEnvPrefix`, `WithEnvTransform`, `WithEnvWhitelist`: environment names
- `WithArgs(args)`: explicit CLI input; nil reads none
- `WithSources(...)`: source precedence, first wins
- `WithSecurityOptions(options)`: traversal, owner and size checks
- `WithValidator(fn)`: build-time validation through Config accessors
- `WithTypedValidator(func(*T) error)`: build-time validation of the target snapshot

Use a builder from one goroutine during initialization. Runtime updates go through
Config methods. `AsStruct` returns independent snapshots and never mutates the
original target after Build. Validators run during Build, not on every later Set
or reload; later changes are always checked against registered value types.

Explicit defaults must use the same struct type as the target. `WithDefaults`
takes precedence over the initial target values. A typed nil validator is ignored;
signatures must match the target pointer and return error.
