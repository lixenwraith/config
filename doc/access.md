# Access and conversion

## Reading

- `Get(path)`: a detached raw effective value, and whether the path is registered
- `GetSource(path, source)`: a source's value; `SourceDefault` gives the default
- `GetSources(path)`: the values of the sources that hold one
- `SourceOf(path)`: the source that supplies the effective value, `SourceDefault`
  when none holds one
- `GetTyped[T](cfg, path)`: checked conversion to T
- `GetTypedWithDefault[T]`: registers the default only when the path is absent; an
  existing value's conversion error is returned
- `Scan(&target, optionalPath)`, `ScanSource(source, &target, optionalPath)`,
  `ScanTyped[T]`: decode the effective values, one source's, or into a new T
- `ScanMap(values, &target)`: the same decoder, without a Config
- `AsStruct()`: a new copy of the target type
- `GetRegisteredPaths`, `GetRegisteredPathsWithDefaults`, `GetPrecedence`: the
  schema and the order
- `Marked(path)`: whether the path is [marked](#marks) single, and overlay
- `Dump()` writes the effective values to stdout as TOML; `Debug()` lists every
  source's values, unredacted

## Writing

Each is one publication: checked whole, then visible, or refused with the prior
state kept ([validation](validator.md)).

- `Set(path, value)`: the runtime value, which outranks every load by default and
  which no load replaces. A string is one value, never split at commas.
- `SetSource(source, path, value)`: a value in one source; a string given to the
  environment or command-line source for a list path splits as its load's would
- `SetAll(source, values)`: several paths at once, all admitted or none, so values
  that pass only together can be set
- A nil value takes the source's value away, exposing the next source. A default
  is never taken away: nil makes it the type's zero.
- `Reset()` clears every source but the defaults, `ResetSource(source)` one; both
  return an error, as a required path may then be unset. Resetting the file source
  drops its [document](document.md).
- `SetPrecedence(sources...)` and `SetLoadOptions(options)` reorder the sources and
  recompute every value; a name that is no source is an error. `NewWithOptions`,
  having no error to return, panics on one.
- `Register`, `RegisterStruct`, `RegisterRequired`, `RegisterWithEnv`,
  `Unregister`, `SetSingle`, `SetOverlay`, `Unmark`: the schema and its
  [marks](#marks). A path registered after a load does not receive what that
  load held until the next one.
- An accepted runtime value is owed to the store until `Persist` writes it.
  `Clone()` copies paths, values, options and validators, and owes nothing.

## Marks

A mark changes how one registered path takes or gives its value. A struct
field's tag sets it, or the call for a path registered without a struct. Both
refuse a type that does not take the mark (`ErrTypeMismatch`), the call a path
that is not registered too (`ErrPathNotRegistered`), and mark nothing where one
is refused. A mark stays until `Unmark(paths...)` takes it off or a registration
gives its path a type that does not take it; `RegisterStruct` over a path sets
its marks to the field's tags.

- `single:"true"`, `SetSingle(paths...)`, on a list (a slice or an array, not a
  `net.IP`) or a map of lists: one value reads as the list of that one, in a
  file, a template and a store's document as in a `Set`, at the path or at a
  key of the map. `copy = "ctrl+c"` reads as `copy = ["ctrl+c"]`.
  - A source keeps the value as written, which `Get`, `GetSource` and
    `GetSources` give. Every typed read gives the list (`Scan`, `ScanSource`,
    `AsStruct`, a typed validator, `GetTyped`), and a type that takes no list
    is refused there as at any list. `ExportEnv` gives the list's text.
    A default is the path's type: one value given for it is held as the list.
  - A table is no value there (`copy: takes a list`), and a path not marked
    refuses one value as before.
- `overlay:"true"`, `SetOverlay(paths...)`, on a map with string keys: the
  effective value is the default's keys with each source's laid over them, the
  lowest in precedence first, a key's value taken whole. A map not marked is
  its highest source's alone.
  - Every reader of the effective value sees that table (`Get`, `GetTyped`,
    `Scan`, `AsStruct`, the validators, `Dump`, `Save`). `GetSource` and
    `GetSources` give each source its own keys, `SourceOf` the highest source
    that holds any.
  - No source takes a key away: an empty value is the program's to read as none.
  - At an [open table](document.md#open-tables) whose key function names its
    keys, a key is laid over the key of the same name: the table keeps the
    spelling of the highest source that holds the name, of two spellings in
    one table the last in key order, and a key the function refuses as it is
    spelled. The default alone, no source holding a table, is the default as
    registered.
- Both on a map of lists: each key's value is one value or a list.

`Unmark(paths...)` takes both marks off its paths in one publication; a path
keeps its registration, its variable and whether it is required. A value a
source holds must then be one its load takes at the path not marked, the
file's by its TOML type: one value held for a list refuses the unmark
(`ports: takes a list`, `ErrTypeMismatch`), and none of the paths loses a mark.
A table no longer laid over is its highest source's whole.

## Conversion

Raw environment and command-line values are strings, a list path's strings or a
bare switch's true; TOML integers are int64, defaults keep their declared types:
use typed access instead of assuming a raw type. Matching uses `toml` tags, then
case-sensitive Go field names; a tag with an empty name uses the field name and
`-` skips a field. Unknown input fields and unexported destination fields are
ignored. Maps and slices replace existing containers, fixed arrays require exact
lengths, missing struct fields remain as the caller provided and a present nil
clears its destination.

Numbers, floats, booleans, strings, slices, arrays, string-keyed maps, structs
and pointers convert. Durations, time.Time, net.IP, net.IPNet and url.URL are
single values, pointer forms included, taken as their native types or as text;
net's and net/url's are told by their names, so config imports neither.
No integer is truncated and none loses precision as a float; float narrowing may
round within range; NaN, Inf and unsupported object graphs are refused. A failed
decode leaves the destination unchanged and matches `ErrDecode`.

A Config owns accepted values: changing a Get result, a default after
registration, a clone or an AsStruct copy changes nothing stored. Do not mutate an
argument while a call reads it.
