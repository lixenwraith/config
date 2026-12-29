# Errors

Match with `errors.Is` and `errors.As`, never by text.

## Kinds

An error has one kind, the one that says what failed.

- `ErrConfigNotFound`: the file, or a store's document, is not there
- `ErrFileAccess`: a file that cannot be read or written, or that a check refuses:
  unreadable, not regular, too large, a climbing path. Three narrower errors each
  match it too:
  - `ErrFileOwner`: the file belongs to another user but root
    (EnforceFileOwnership), or a store would follow a link of another owner than
    what it names, or one another user may have put in its way, or write over a
    file it cannot leave its owner's
  - `ErrFileMode`: its group or others may write it (EnforceFileOwnership), or
    it holds a permission bit `RefusePerm` names
  - `ErrStoreBusy`: the store's lock stayed held by another writer
  - `ErrStoreChanged`: another writer changed the file as it was read, or
    replaced it between an update's read and its write each of the three times
    it tried
- `ErrFileFormat`: a `.json`, `.yaml` or `.yml` name, values TOML cannot hold, a
  document past the edit budget
- `ErrDecode`: TOML that does not parse, and a read's conversion: a `Scan`,
  `ScanMap`, `AsStruct` or `GetTyped` destination that cannot take the stored value
- `ErrTypeMismatch`: a value refused at a path on its way in, a mark for a path
  whose type does not take it, and an `Unmark` of a path a source holds one
  value for; `ErrValueSize` matches too for a string over
  MaxValueSize (1 MiB)
- `ErrValidation`: a validator's refusal, a required path no source sets, a key
  StrictKeys refuses
- The call's own mistakes: `ErrPathNotRegistered` (Set, SetSingle, SetOverlay,
  Unmark, Unregister, a whitelist, a flag's mapping, a template's key, a rename's path),
  `ErrPathNotFound` (a typed read),
  `ErrInvalidPath` (key syntax, an overlap), `ErrNotConfigured` (a setup that is
  lacking or contradicts itself: AsStruct or a typed validator without a target, a
  second Build, a nil store or flag set, a `names` key or discovery flag the flag
  set does not define, WithStore beside WithSecurityOptions, an open table whose
  path registers no map)

## Origins

Beside its kind, every error of an environment load matches `ErrEnvParse`, and
every error of a command-line load or of bound flags `ErrCLIParse`, a validator's
refusal inside that load included. A file or store load carries no origin, nor
does an error of Build's joint judgment.

## Paths and keys

- `*KeyError{Path, Key, Line, Err}`: a value refused at a registered path, from
  a type or from a validator, or at an open table's key.
  - `Path` is the registered path: what `errors.As` callers, Upgrade's resets
    and validators go by.
  - `Key` is what is refused, spelled as `UnknownKeys` spells a key: the path,
    or an element of its value (`strip.left[1].every`).
  - `Line` is the line of the document that wrote `Key`, from 1; 0 where the
    source is no document (the environment, the command line, a `Set`) or the
    document does not write it.
  - `Err` is the reason alone. The text is `key: reason`, and `key, line N:
    reason` where a line is known; one built with no `Key` reads by its `Path`.
  - A validator's `KeyError`, returned alone or joined, comes back from a
    document's load (a file's or a store's, LoadUpgraded, a watcher's reload,
    Persist's judgment) as a copy with `Key` its `Path` and the line the
    document writes it on, where the file supplies that path; `errors.Is`
    still matches the validator's own value, which is never written.
- `*UnknownKeysError{Source, Keys, Lines}`: the load StrictKeys refused, with
  the keys as `UnknownKeys` lists them and, for a document, the line of each
  (0 for none; nil for the command line). It matches `ErrValidation`.

## Text

config's own errors are one line and start with where the failure is, as the user
wrote it: the file a Config's load or save names (then the directory or the link
that refused it, if one did), the variable, the `--key`, the flag. Control runes in
a name are escaped; a backslash and a quote stay as written. A `FileStore` called
directly gives the system's error or its own refusal, any name in them unescaped;
another store's errors carry no place, nor does a nil store's or flag set's error
or a required path's refusal, and a validator's text is its own.

```
config file "app.toml" not found
config file "app.toml": failed to parse TOML: unexpected value token Newline at line 2
config file "app.toml": server.port, line 3: takes a whole number from 0 to 65535
config file "app.toml": server, line 1: takes a table
config file "app.toml": hosts[1].name, line 9: takes text
config file "app.toml": unknown key "prot", line 7
config file "app.toml": unknown keys "hosts[0].nmae" (line 3), "prot" (line 7)
template: play.sfx_volume, line 12: takes a number
config file "app.toml": write /etc/app: permission denied
APP_SERVER_PORT: takes a whole number from 0 to 65535
--server.port: takes a whole number from 0 to 65535
--server.port needs a value
--prot, --zz: unknown keys
flag -p: takes a whole number from 0 to 65535
server.port: must be 1024 or above
```

- A value of another kind or out of range reads by what its path takes, never
  by the value or a Go type: `takes true or false`, `takes a whole number` (with
  the range of a sized type, or `, 0 or more`), `takes a number`, `takes text`,
  `takes a list`, `takes a table`. Refused text reads `invalid duration: want a
  number and a unit, as 30s`, `invalid time: want RFC 3339`, `invalid URL`,
  `invalid IP address`. A document's refusal, a `Set`'s and a save's name the
  element in the key (`links[1]: invalid URL`, `limits."q.r".n: takes a whole
  number`); the environment and the command line name it in the reason
  (`APP_LINKS: index 1: invalid URL`), as a read's conversion does. One value
  written at a path marked `single` is refused at the path, never at `[0]`.
- A read's conversion names no path in `GetTyped`, and the fields in `Scan`.
- Build joins the environment's and the command line's errors, a line each.
