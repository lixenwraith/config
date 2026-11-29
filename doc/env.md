# Environment variables

`LoadEnv("APP_")` maps `server.port` to `APP_SERVER_PORT`. It replaces the complete
environment source: variables removed since the previous load lose their overrides.
Set `LoadOptions.EnvTransform` for custom names and `EnvWhitelist` to limit paths.
Options are copied. Custom transforms run outside Config locks and may inspect Config.

Environment values are stored as strings and validated against registered types
before any part of the replacement is published. Numbers use decimal text; durations
use Go duration syntax; timestamps use RFC3339Nano-compatible text. Slices and
arrays, byte lists too, use comma-separated elements without an escaping convention.
An empty variable is unset, so a template may leave one blank. Two paths whose
names map to one set variable (`a.b_c` and `a_b.c` both to `APP_A_B_C`) fail the
load. Values larger than MaxValueSize are rejected.

`RegisterWithEnv` and a struct field's `env` tag give a path its own variable,
which every environment load reads in place of the transform's name: LoadEnv,
Build and Quick. Registration reads no variable, and the whitelist still applies.

`DiscoverEnv(prefix)` returns, by path, the name of each variable that is set.
`ExportEnv(prefix)` gives each effective value that differs from its default as the
variable LoadEnv reads and the text LoadEnv reads back as that value: a scalar, or a
list's elements joined by commas. A value with no such text is left out: a table, a
list holding a comma or a table, a list on a path whose default is untyped nil, an
empty text, which reads as unset, and a NUL.
