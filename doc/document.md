# Documents: template, upgrade, persist, save

`Document()` is the text of the file source as it was applied: nil until a load
applied one, and again once the file source is reset. Everything here edits TOML
text in place, so comments, layout and spelling survive.

[example/main.go](../example/main.go) runs the whole shape: Build with a template
and a validator, `WriteUpgrade` to mend an older file where it lies, `LoadStore`,
then `Set` and `Persist` for what the program changes.

## Template

`SetTemplate(doc)`, Builder `WithTemplate(doc)`: a TOML document the program
ships. Each value becomes its path's default, of the path's TOML type (one value
at a path marked [single](access.md#marks) the list of that one); a key no
registration takes is an error, being the program's own mistake. The document is
kept: a file not there yet starts as it, and Upgrade fills missing keys from it,
comments included. An empty doc takes the template away, the defaults staying.

## Upgrade

`Upgrade(doc)` returns doc brought up to the schema and a `[]Change`, each a
`Kind`, a `Path` spelled as `UnknownKeys` spells a key, and an `Err`. It writes
nothing and changes no source.

- `ChangeDropped`: a key no registration takes goes, with its comments; an unknown
  table is named once. Register every path first, one `GetTypedWithDefault`
  registers included, or its key goes. An [open table](#open-tables)'s refused
  key that no template value replaces goes too, Err saying why.
- `ChangeReset`: a value its type or a validator refuses goes, so the default
  stands; Err is the reason alone, matching `ErrTypeMismatch` for a type's
  refusal and `ErrValidation` for a validator's. The validators judge the document's values over
  the defaults alone, and each `*KeyError` they return resets the paths equal to,
  under or above its Path, until they pass; a refusal that names no held path
  fails Upgrade with that error. So a validator that needs another source's value
  fails `Persist`, and, naming the path, has `WriteUpgrade` remove it from the file.
- `ChangeAdded`: a key the template sets and the document lacked comes in where
  the template has it, with its comments. A table held by one registered path (a
  map) is the document's whole value and is not filled, but an open table's; an
  array of tables never is.
- Changes are ordered renamed, kept, dropped, reset, added. The result loads,
  and upgrading it again changes nothing but to tell the same keys kept. A
  document that does not parse is `ErrDecode`.
- The keys a round drops or resets go in one edit, two parses of the text
  whatever their number; a round resets what the types refuse, the first in
  path order, then what the validators name. Past the edit budget below Upgrade
  fails with `ErrFileFormat`.

`LoadUpgraded(store)` loads the store's document as Upgrade leaves it and returns
the changes; the store is not written, and one that holds nothing is the not-found
error. `WriteUpgrade(store)` stores the upgraded document by `Update` and loads
nothing; with no change, or a store that holds nothing, nothing is stored, though
a `FileStore`'s directory is made for its lock. A watcher reloads a file as
written, never upgraded.

### Upgrade options

`SetUpgradeOptions(opts)`, Builder `WithUpgradeOptions(opts)`: what Upgrade,
WriteUpgrade and LoadUpgraded do beside. The zero value is none of it, a later
call replaces the options whole, and a clone keeps them.

- `KeepUnknown`: a key no registration takes stays where it is, with its
  comments, and is told as `ChangeKept`, in `UnknownKeys`' order; a load of
  the result lists it there. A value its path refuses is still reset, and a
  key that goes with a list or a map reset whole is not told kept. Beside
  `StrictKeys` it contradicts itself: whichever is set second is refused
  (`ErrNotConfigured`).
- `Renames` maps a key the document may still hold to the registered path
  that took its place. A document that sets the key and not the path has the
  key renamed where it stands, its value's spelling and its comments kept:
  `ChangeRenamed`, `Path` the path and `From` the key. This comes before the
  drop, the judgment and the fill, so the value is judged as the path's and
  may be reset. A value where the path's table belongs is reset first.
  - A document that sets both keeps the path, and the key is one no
    registration takes: dropped, or kept under `KeepUnknown`, where it takes
    the path's place in the same Upgrade if the path's own value is reset.
  - A key that moves out of a table leaves the table standing, which is then
    dropped, or kept, as any key no path takes.
  - Where LoadUpgraded's publication refuses the renamed value, the refusal
    tells the line the store writes the old key on.
  - A table bound for a table the document writes inline is written into it,
    `limits = { rate = 1, labels.a = "1" }`, an array of tables under it as an
    array of inline tables. Its comments, as those of a key that moves into
    such a table, become lines above that table's line, and stay there if the
    value is then reset.
  - Where toml refuses a rename the key is one no registration takes, and the
    change that tells what became of it carries toml's reason in `Err`
    (`ErrFileFormat`). It refuses a result it would not read: a value as deep
    as it reads, 1000 levels, bound for an inline table, or one table more
    than the 65536 a document may hold.
  - A key in the tables of a list (`[[old]]`, each with `addr`) is
    `old[0].addr`, not `old.addr`: no rename names it, and it goes or stays
    with `old`.
- A rename is checked when the options are set, at Build too: its path is
  registered (`ErrPathNotRegistered`); its key is a path that is not
  registered, lies under none, holds none and is renamed to no other
  (`ErrInvalidPath`). One refused sets nothing.
- A rename is charged, of the edit budget, seven parses of the text, the text
  the rename leaves where that is longer: toml parses what it writes once,
  whatever moves, and writing it costs up to five parses more where a table
  the document writes inline is written again.

### Open tables

`WithOpenTable(path, key)` marks a map an open table, upgraded key by key. Its
effective value stays the document's whole table. A table also marked
[overlay](access.md#marks) is laid over its default by the names the key
function gives, so two spellings of a key are one there too.

- `key(k)` names the key the spelling k stands for, so two spellings are one, and
  returns false for a key the table does not take; nil takes each as spelled. A
  key it refuses is unknown: listed by `UnknownKeys`, never applied, refused under
  StrictKeys and dropped by Upgrade.
- A value its type refuses, or one a validator names below the path, spelled as
  `UnknownKeys` spells a key (`keys."/"`), goes alone, the rest of the table
  staying: `ChangeReset` where the fill brings the template's value of that key
  back, in any spelling, else `ChangeDropped` with Err. A refusal of the path
  itself, or of a key the table does not hold, resets the table whole.
- Each key of the template's table that the document's holds in no spelling comes
  in, with its comments; one written inline joins its line.

## Persist

`Persist(store)` writes what the program changed, and nothing else.

- An accepted `Set`, `SetAll` or `SetSource` to `SourceRuntime` marks its path as
  owed; a nil value, `ResetSource(SourceRuntime)`, `Reset` and `Unregister` unmark
  it.
- With nothing owed it returns nil and touches no store. Else, in one `Update`,
  the store's document gets each owed path set to its runtime value, a value that
  already reads the same left as written. A store that holds nothing starts as
  the template, else as the values alone.
- A table marked [overlay](access.md#marks) is written as the document's own
  keys with the runtime's laid over them, never the default's, so a start from
  the store reads the same table. Under an open table's key function the
  document's other spellings of a key written go with it.
- One value the file wrote at a path marked [single](access.md#marks) stays as
  written while it reads the same; a value that must be written is a list.
- The document's values over the defaults must pass the types and the validators,
  or nothing is stored and the error returns, a refusal telling the line the
  store's own document writes its key on. Persist therefore fails over a file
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
  takes and values that read the same stay as written, a list's tables as below.
- A file not there starts as the template (Save alone), else holds the values as
  toml lays them out.
- A destination that does not parse is refused, not replaced (`ErrDecode`), as is
  a comment that can hide text, output over the size limit (`ErrFileAccess`) and
  a value TOML cannot hold (`ErrFileFormat`).
- They write through `FileStore` under the Config's security options, with its
  [refusals](file.md), and do not change the file source or the watched path.
- Save writes the command line's and the environment's values into the file;
  `Persist` is the call that keeps them out.

Persist and Save on one Config run one at a time, and both edit a list of tables
thus:

- A table keeps the keys no path takes of the held one whose values read the
  same, the one at its place first; else, between two such in order, of the one
  toml pairs it with, only one sharing half its values where the counts differ,
  and with no longest run where those tables' keys, times the larger count, pass
  262144. A held table none pairs with goes with its own.
- toml writes no nil field. It keeps a held table's text and comments for the
  table it pairs it with, in order: those that read the same at either end, their
  longest run between while held times wanted is at most 4096, likewise those
  sharing half their values, the rest by place, which keeps only the held one's
  comments where the counts differ. A table moved is written anew.
- toml parses the whole text again, as its edits grow it, for each key it
  writes, adds or drops, each table it drops and once for those it adds, and
  walks it, a sixteenth of a parse, for each key of a table it sets. A call past
  64 MiB of parsing fails with `ErrFileFormat`, naming its costliest path,
  instead of running for minutes.
