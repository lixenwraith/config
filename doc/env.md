# Environment variables

`LoadEnv("APP_")` replaces the whole environment source with the variables set
now: one removed since the previous load loses its override. Its errors match
`ErrEnvParse` and, but for a required path's or a validator's refusal, name the
variable or the whitelist's path.

## Names

- The default rule, `EnvName(prefix, path)`: the path in upper case, each `.` and
  `-` as `_`, after the prefix. `server.log-level` under `APP_` is
  `APP_SERVER_LOG_LEVEL`.
- The rule's names are read only with a prefix or a custom transform. Without
  either, `LoadEnv("")` reads only the paths with a variable of their own, so no
  bare `PORT` or `PATH` is taken for a setting.
- `RegisterWithEnv` and a struct field's `env` tag give a path its own variable,
  read in place of the rule's name by every environment load.
- `LoadOptions.EnvTransform` (`WithEnvTransform`) names each path's variable in
  place of the rule and the prefix. It runs outside the Config's locks.
- `EnvWhitelist` limits the source to its paths; one that is not registered fails
  the load.
- A Config keeps one prefix, the one its options hold: `NewWithOptions`',
  `SetLoadOptions`', the Builder's or the last accepted `LoadEnv`'s. `DiscoverEnv`
  and `ExportEnv` use it when given none.
- Two paths whose names map to one set variable (`a.b_c` and `a-b.c`, both
  `APP_A_B_C`) fail the load.

## Values

Values are held as strings, a list or array path's (a byte list's too, `1,2,255`)
split at commas with no escape, and checked against the registered types before
any part of the replacement is published. Numbers use decimal text, durations
Go's syntax with a unit, times RFC 3339. An empty variable is unset, so a
template may leave one blank. A value, or a list's element, over MaxValueSize is
refused.

## Looking around

- `UnknownKeys(SourceEnv)`: the variables the last environment load found set
  under the prefix it read by that no path reads; discovery's `EnvVar` is left
  out. They are named as the environment holds them, unescaped, and never
  refused, strict keys or not.
- On Windows a variable is read in any case but matched as spelled: `APP_port`
  is read for `APP_PORT`, and also listed; two names that differ in case alone
  are one variable, read by both paths.
- `DiscoverEnv(prefix)`: by path, the name of each variable that is set.
- `ExportEnv(prefix)`: each effective value that differs from its default, as the
  variable `LoadEnv` reads and the text it reads back: a scalar, or a list's
  elements joined by commas. A value with no such text is left out: a table, a
  list holding a comma or a table, a list on a path whose default is untyped nil,
  an empty text, a NUL. So is a variable two paths share.
