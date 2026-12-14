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
  `Unregister`: the schema. A path registered after a load does not receive what
  that load held until the next one.
- An accepted runtime value is owed to the store until `Persist` writes it.
  `Clone()` copies paths, values, options and validators, and owes nothing.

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
single values, pointer forms included, taken as their native types or as text.
No integer is truncated and none loses precision as a float; float narrowing may
round within range; NaN, Inf and unsupported object graphs are refused. A failed
decode leaves the destination unchanged and matches `ErrDecode`.

A Config owns accepted values: changing a Get result, a default after
registration, a clone or an AsStruct copy changes nothing stored. Do not mutate an
argument while a call reads it.
