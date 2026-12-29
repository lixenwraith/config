# Architecture

## State and publication

A Config's state is its items (per path a default, the sources' values and the
effective value picked by precedence), the tables the paths lie in, the marks of
the few paths that are required, have a variable of their own, take one value
for a list or are laid over their default, the load
options, the file source's store, document and fingerprint, the template with
the keys it sets, the upgrade options, and the unknown-key lists. It is published whole and copied on
write: a published items map, and each item's array of source values, is never
written again.

Every change takes one path. A publication clones the items map and the values of
each item it changes, checks the candidate (types as values are admitted, then
required paths, typed validators on a struct decoded from it, the other validators
on a detached Config of it), then swaps the state under the write lock. Whatever
writes an item sets its effective value there, so a publication ranks nothing
again but after a change of precedence. Events go out after the swap. Build is
one publication over all its sources; a watcher's reload is one too, with a
guard at the swap that drops a stale read.

## Locks

- `pub`: one publication at a time, held from assembly through commit, validators
  included. A validator that publishes to its own Config therefore waits for good.
- `mutex`: write-locked by a publication for the swap alone, and by the
  bookkeeping of options, the watcher, refusals and Persist's pending paths; reads
  copy under its read lock and decode after, but AsStruct, which decodes once per
  version under it and the cache's mutex. Watch, Unwatch, StopAutoUpdate and the
  counters take it alone, so a stop never waits for a validator.
- Order: `pub`, then `mutex`, then the struct cache's or the watcher's own mutex;
  `pub` is never taken with `mutex` held.
- No file or store I/O under either: a load reads first, the watcher reads first.
- `writing`: one Persist or Save at a time on a Config, from the values it takes
  to its store, so an older set of values never lands over a newer one.
- `Update` takes the store's own lock, then one process-wide mutex, and no
  Config lock: a wait for another process's hold delays no other store. The validators Upgrade and Persist run for their judgment take none
  either.

## Reads

A held value is never changed. What a caller hands over (a `Set`, a default, a
template's value) is copied on admission; what a load made itself (a parsed
document's tree, the environment's and the command line's text) is held as it
is, since nothing else can reach it. No read hands a held container out: public
reads return copies, a scalar being its own. The decoder handles the
configuration object model alone: TOML tags, standard containers and the
single-value duration, time and network types. It converts numbers itself, takes
a document's values by their TOML type and parses environment and command-line
text explicitly. A struct type's fields are read once into a table kept per type.
A typed snapshot is cached per version behind its own mutex; every AsStruct call
returns a detached copy. Clone shares the published maps, keeps options and
validators, and takes no watcher, subscription or owed path.

## Files

`FileStore` is the one place a file is read or written. A write is pinned: the
file's directory is opened once, what stands at the name is checked again there
to be the file whose owner and mode were judged, and the temporary file, the
rename and the sync go through that handle. The Config keeps a fingerprint of the
bytes the store held when the file source was last applied, and of the bytes a
load last refused; the watcher marks a read with either as handled. The
fingerprint is 128 bits of `hash/maphash` under seeds drawn per process: it tells
a changed document from an unchanged one and is no cryptographic digest. One
watcher worker owns the fingerprint and debounce state, with no goroutine per
subscriber or per reload. With a Notifier the worker starts it before each poll
and stops the one before; `SystemNotify` runs one goroutine an instance, which
calls the worker's wake-up and touches nothing else.

Document edits (Upgrade, Persist, Save) go through toml's Document, which
reparses the text per edit: an edit budget bounds the work. An upgrade of a
document that already holds every key the template sets cuts and fills nothing.
A refusal's line is asked only when the error is built: toml lexes the
document's bytes again then, so a load that passes parses once and a program
that edits no document links no Document.
The codec owns syntax and layout; config owns sources, precedence, publication
and stores. File discovery is a step of Build, before the reads.

## Cost

[performance.md](performance.md) holds the figures. What v0.8.1 was found to
pay, and the rule that replaced each:

- Registration compared each path with every other, and each publication sorted
  and ranked every path: a thousand paths took 28 ms. Registration is now linear
  in the paths, and a publication copies the items map once and works only on
  the paths it changes.
- A read went through reflection and a tree built for it. A scalar read now
  allocates nothing, a list or a map only its copy, and `Scan`, `AsStruct` and a
  typed validator decode from the items directly, a file's lists and tables as
  admission converted them where the struct is filled in the same publication.
- A load walked its document several times and copied the tree it had parsed.
  It now reads the file in one sized read, walks the tree once and keeps it.
- Code only an option needs (discovery, a flag set, a template, an upgrade's
  renames and kept keys) was linked into every program. `Build` reaches it
  through a func value the option sets, so the linker drops it where the option
  is not used. `net/url` and `net` are not imported: their types are told by
  name, written by their own `String`, a URL read by its own method and an
  address and a network by a parser of config's own that is held to
  `net.ParseIP` and `net.ParseCIDR` by test. `flag`, `regexp` and the address
  validators live in `config/flags`, `config/pattern` and `config/address`,
  which a program imports when it uses them.
- Error values and a replacer were made before `main`, and the packages a
  SHA-256 fingerprint links initialized there. Nothing of config's own runs or
  allocates there now, and of what it imports beyond toml only `context`, the
  watcher's, allocates there: once.
