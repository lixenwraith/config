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
EnforceFileOwnership refuses, on Unix, a file another user owns, and one its group
or every user can write; it fails on other platforms. PreventPathTraversal reads the
path text only: it refuses a relative path climbing through `..`, not a symlink or
an absolute path.

`Save(path)` writes effective values; `SaveSource(path, source)` writes one source,
SourceDefault the registered defaults. Each writes a temporary file in the
destination directory, syncs it and renames it over the destination, keeping an
existing file's permission bits, 0600 for a new one; neither promises the directory
entry survives power loss. A save never writes what its own load refuses: output
over the size limit, or a value TOML cannot hold, fails before the destination
changes.

A save writes the registered paths and nothing else, so a key an older schema left
in the file is dropped. With a file loaded, it edits that file's text: a key no
registration names goes with its comments, each registered path the saved values
hold is set where it stands, a value that reads the same left as written, and added
to its table when missing, and one they lack is deleted. Every other comment, blank
line and spelling stays as written. With none loaded, a save writes the values as
Marshal lays them out. Values are written in their defaults' types, so the text
`9090` from the command line saves as a number. A comment holding a rune that can
hide text, a bidirectional override or isolate or a line break other than LF, fails
the save, as toml's Format refuses it. A save edits the text of the last load,
merging no edit made outside Config since, and does not switch the watched path.

Durations and time and network values are saved as strings and decoded back to
their registered types; a nil IP and a zero CIDR are left out. time.Time uses
RFC3339Nano; native TOML datetimes are unsupported. Integers in files have signed
64-bit range: a uint64 above MaxInt64 can be held but not saved. Unsupported syntax
and the numeric-key restriction follow the [toml package](https://github.com/lixenwraith/toml).
