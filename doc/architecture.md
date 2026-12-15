# Architecture

## State and publication

A Config's state is its items (per path a default, the sources' values and the
effective value picked by precedence), the load options, the file source's store,
document and digest, the template and the unknown-key lists. It is published
whole and copied on write: a published items map, and each item's values map, is
never written again.

Every change takes one path. A publication clones the items map and the values of
each item it changes, checks the candidate (types as values are admitted, then
required paths, typed validators on a struct decoded from it, the other validators
on a detached Config of it), then swaps the state under the write lock. Events go
out after the swap. Build is one publication over all its sources; a watcher's
reload is one too, with a guard at the swap that drops a stale read.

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

Values are copied on admission and never changed afterward; public reads return
copies. The decoder handles the configuration object model alone: TOML tags,
standard containers and the single-value duration, time and network types. It
leaves numeric conversion to lixenwraith/toml, takes a document's values by their
TOML type and parses environment and command-line text explicitly. A typed snapshot is cached per version behind its
own mutex; every AsStruct call returns a detached copy. Clone shares the
published maps, keeps options and validators, and takes no watcher, subscription
or owed path.

## Files

`FileStore` is the one place a file is read or written. A write is pinned: the
file's directory is opened once, what stands at the name is checked again there
to be the file whose owner and mode were judged, and the temporary file, the
rename and the sync go through that handle. The Config keeps the digest of the
bytes the store held when the file source was last applied, and of the bytes a
load last refused; the watcher marks a read with either as handled. One watcher
worker owns the fingerprint and debounce state, with no goroutine per subscriber
or per reload.

Document edits (Upgrade, Persist, Save) go through toml's Document, which
reparses the text per edit: an edit budget bounds the work. The codec owns syntax
and layout; config owns sources, precedence, publication and stores. File
discovery is a step of Build, before the reads.
