# Documents: template, upgrade, persist, save

`Document()` is the text of the file source as it was applied: nil until a load
applied one, and again once the file source is reset. Everything here edits TOML
text in place, so comments, layout and spelling survive.

[example/main.go](../example/main.go) runs the whole shape: Build with a template
and a validator, `WriteUpgrade` to mend an older file where it lies, `LoadStore`,
then `Set` and `Persist` for what the program changes.

## Template

`SetTemplate(doc)`, Builder `WithTemplate(doc)`: a TOML document the program
ships. Each value becomes its path's default, which it must convert to; a key no
registration takes is an error, being the program's own mistake. The document is
kept: a file not there yet starts as it, and Upgrade fills missing keys from it,
comments included. An empty doc takes the template away, the defaults staying.

## Upgrade

`Upgrade(doc)` returns doc brought up to the schema and a `[]Change`, each a
`Kind`, a `Path` spelled as `UnknownKeys` spells a key, and an `Err`. It writes
nothing and changes no source.

- `ChangeDropped`: a key no registration takes goes, with its comments; an unknown
  table is named once.
- `ChangeReset`: a value its type or a validator refuses goes, so the default
  stands; Err is the reason alone. The validators judge the document's values over
  the defaults, and each `*KeyError` they return resets the paths equal to, under
  or above its Path, until they pass. A refusal that names no held path fails
  Upgrade with that error.
- `ChangeAdded`: a key the template sets and the document lacked comes in where
  the template has it, with its comments. A table held by one registered path (a
  map) is the document's whole value and is not filled; an array of tables never
  is.
- Changes are ordered dropped, reset, added. The result loads, and upgrading it
  again changes nothing. A document that does not parse is `ErrDecode`.

`LoadUpgraded(store)` loads the store's document as Upgrade leaves it and returns
the changes; the store is not written, and one that holds nothing is the not-found
error. `WriteUpgrade(store)` stores the upgraded document by `Update` and loads
nothing; with no change, or a store that holds nothing, nothing is stored. A
watcher reloads a file as written, never upgraded.

## Persist

`Persist(store)` writes what the program changed, and nothing else.

- An accepted `Set`, `SetAll` or `SetSource` to `SourceRuntime` marks its path as
  owed; a nil value, `ResetSource(SourceRuntime)`, `Reset` and `Unregister` unmark
  it.
- With nothing owed it returns nil and touches no store. Else, in one `Update`,
  the store's document gets each owed path set to its runtime value, a value that
  already reads the same left as written. A store that holds nothing starts as
  the template, else as the values alone.
- The document's values over the defaults must pass the types and the validators,
  or nothing is stored and the error returns. Persist therefore fails over a file
  whose own values are refused, until the file is mended (`WriteUpgrade`).
- On success each written path whose runtime value did not move meanwhile is no
  longer owed; on failure all stay owed, and the next call retries them whole.
- Persist changes no source and sends no event: the runtime value keeps masking
  the file's, and what another process wrote enters by a load or the watcher. A
  command-line or environment value is never written. A value with no TOML form
  (a nil pointer, an empty address) is not written and its key stays as it is.

## Save

`Save(path)` sets every registered path's effective value, in its default's type,
in the file at path; `SaveSource(path, source)` the values one source holds.

- Both edit the text the destination holds now: comments, layout, keys no path
  takes and values that read the same stay as written. No key is removed.
- A file not there starts as the template (Save alone), else holds the values as
  toml lays them out.
- A destination that does not parse is refused, not replaced (`ErrDecode`), as is
  a comment that can hide text, output over the size limit (`ErrFileAccess`) and
  a value TOML cannot hold (`ErrFileFormat`).
- They write through `FileStore` under the Config's security options, with its
  [refusals](file.md), and do not change the file source or the watched path.
- Save writes the command line's and the environment's values into the file;
  `Persist` is the call that keeps them out.

Persist and Save on one Config run one at a time. toml reparses the text per
edit, so a call whose edits times the document's length pass 64 MiB fails with
`ErrFileFormat` instead of running for minutes.
