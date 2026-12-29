# Builder

`NewBuilder` collects a schema, its sources and its validators for one `Build`.
Use it from one goroutine; a second Build on one builder is an error.

- Schema
  - `WithTarget(&value)`: the struct Build fills and `AsStruct` copies; its values
    are the defaults. A field's tags `single:"true"` and `overlay:"true"`
    [mark](access.md#marks) its path; on a type that takes none the struct is
    refused
  - `WithDefaults(value)`: defaults in place of the target's values, of the same
    struct type
  - `WithPrefix("section")`: puts the registered paths, and the target's section,
    under a prefix
  - `WithTemplate(doc)`: a TOML [template](document.md) whose values replace the
    struct's defaults
  - `WithUpgradeOptions(opts)`: what an Upgrade keeps and renames
    ([documents](document.md#upgrade-options)), set once the schema is registered
  - `WithOpenTable(path, key)`: a map, registered now or later, that `Upgrade`
    judges and fills [key by key](document.md#open-tables); another type at the
    path is a Build or registration error
- Sources
  - `WithFile(path)` or `WithStore(store)`: the file source, the later call
    winning. A missing file is kept, so a watcher finds it later; one the
    precedence leaves out is [neither read nor followed](reconfiguration.md). A
    store carries its own checks: beside `WithSecurityOptions` it is a Build
    error, as is a nil one.
  - `WithFileDiscovery(options)`: has Build pick the file, see below
  - `WithEnvPrefix`, `WithEnvTransform`, `WithEnvWhitelist`: the
    [environment](env.md)'s names
  - `WithArgs(args)`: the [command line](cli.md), `os.Args[1:]` by default; nil
    reads none
  - `WithFlags(set, names)`: a parsed [flag set](cli.md#flags), `flags.Of` of a
    `flag.FlagSet`, in place of the arguments
  - `WithSources(...)`: the precedence, first wins; `SourceRuntime` goes first and
    `SourceDefault` last when the list lacks them
  - `WithStrictKeys()`: an unknown file or command-line key fails Build and each
    later load
  - `WithSecurityOptions(options)`: the checks of the file `WithFile` names
- [Validators](validator.md): `WithValidator(func(*Config) error)` and
  `WithTypedValidator(func(*T) error)`, which needs `WithTarget`. A nil one is
  ignored; a typed one of another signature is a Build error.

## Build

Build is one publication. It registers the defaults, admits the file, the
environment and the command line into one state, and judges that state once:
required paths, typed validators, then the other validators. Sources that are
valid only together therefore load.

- Its error is, in this order: a failing file's alone (anything but a missing
  one); the environment's and the command line's, a line each; the refusal of a
  required path or a validator. Each returns no Config.
- A missing file is returned with the Config when nothing else failed.
- The target is filled in place once the state passed; a field that is no setting
  (unexported, or tagged `toml:"-"`) keeps what the caller set. A list or a map of
  structs is one setting, so its elements are made anew; a pointer field is filled
  into a new struct, and a nil pointer to a table comes back allocated.
- After Build, every change runs the same checks; nothing writes the target again.

## File discovery

`WithFileDiscovery(FileDiscoveryOptions)` runs in Build, whatever the order of
the builder calls, and what it picks replaces `WithFile`'s file and `WithStore`'s
store; when it picks none they stand.

1. The flag `CLIFlag` names: `--config value` or `--config=value` in the
   arguments, the last repeat winning, taken out of the command line; with
   `WithFlags`, the set's flag of that name. A flag without a value fails Build,
   as do a one-dash name without `WithFlags` and a name the set does not define.
2. Else the variable `EnvVar`, when set.
3. Else the first regular file `Name` with one of `Extensions`
   (DefaultConfigExtensions when empty), a link followed, searched in
   - each of `Paths`
   - the working directory, only with `UseCurrentDir`
   - with `UseXDG`, the directory `Name` under `os.UserConfigDir` (on Unix but
     macOS, `$HOME/.config` when `XDG_CONFIG_HOME` is relative), then, on Unix,
     under each absolute `XDG_CONFIG_DIRS` entry, `/usr/local/etc` and `/etc`

A file the flag or the variable names is `WithFile` of that path: missing, Build
returns `config file "<path>" not found` with the Config.
`DefaultDiscoveryOptions(name)` reads `--config`, then the variable `<NAME>_CONFIG`
(the name in upper case), then searches with `UseXDG`, never the working
directory.
