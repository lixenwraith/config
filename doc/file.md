# TOML files and saves

`LoadFile(path)` parses TOML whatever the extension, refusing only JSON and YAML
names. Only registered paths are applied; a registered map takes a whole table. A
scalar over a registered parent table is an error. A missing key removes that
source's value, exposing the next source or the default.

Loads parse and validate before publication: syntax errors, incompatible values,
overflow and read failures leave the prior values, comments and loaded path intact.
The file must be regular, checked on the opened descriptor. The open does not block,
so a FIFO swapped in after the path's check fails at once, and a file whose reads
would block fails its read. A file holds at most MaxFileSize bytes, or
DefaultMaxFileSize (10 MiB) when that is zero, checked before and during the read.
EnforceFileOwnership refuses, on Unix, a file another user owns or its group or
every user can write, and fails on other platforms. PreventPathTraversal reads the
path text only: it refuses a relative path climbing through `..`, not a symlink or
an absolute path.

`Save(path)` writes effective values; `SaveSource(path, source)` writes one source,
SourceDefault the registered defaults. Each writes a temporary file in the
destination directory, syncs it and renames it over the destination, keeping an
existing file's permission bits, 0600 for a new one; neither promises the directory
entry survives power loss. A save never writes what its own load refuses: output
over the size limit, or a value TOML cannot hold, fails before the destination
changes.

Loaded comment text, inline comments included, is kept as a preamble; a hash inside
a string is no comment. A comment holding a rune that can hide text, a bidirectional
override or isolate or a line break other than LF, fails the save, as toml's Format
refuses it. Formatting and comment positions are standardized, and unregistered keys
are omitted. A save merges no edit made outside Config since the last load, and does
not switch the watched path.

Durations and time and network values are saved as strings and decoded back to
their registered types; a nil IP and a zero CIDR are left out. time.Time uses
RFC3339Nano; native TOML datetimes are unsupported. Integers in files have signed
64-bit range: a uint64 above MaxInt64 can be held but not saved. Unsupported syntax
and the numeric-key restriction follow the [toml package](https://github.com/lixenwraith/toml).
