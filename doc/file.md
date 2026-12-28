# Files and stores

The file source is one TOML document, held by a `Store`. `LoadFile(path)` is
`LoadStore` of the `FileStore` at path under the Config's security options.

## Loading

- A load parses and checks before it publishes: a syntax error, a refused value,
  an unknown key under strict keys, a required path or a validator's refusal, and
  a failed read all leave the prior values, document and store.
- Only registered paths are applied; a registered map takes a whole table, less
  the keys an [open table](document.md#open-tables) does not take, which lies
  over its default where the map is marked [overlay](access.md#marks). A value
  where registered paths need a table is refused at that key (`server: takes a
  table`). A key the document lacks takes the file's value away, exposing the next
  source.
- A name ending `.json`, `.yaml` or `.yml` is refused; any other extension is
  read as TOML.
- A load never locks or writes. Its errors start `config file "<path>": ...`, the
  path as given; a missing file is `config file "<path>" not found`.
- `UnknownKeys(SourceFile)` lists the keys of the applied document that no
  registration takes, table by table, a list's element by its index:
  `pipelines[0].sinks[1].confg`. A key under a registered map is taken; inside a
  registered struct or list of tables the element type's fields decide. With
  StrictKeys they fail the load (`unknown key "prot"`), before any value is judged.
- A value keeps its TOML type: a text path takes a string, a whole number an
  integer, a number an integer or a float, true or false a boolean, a list an
  array and a table a table. `port = "8080"` is refused (`port: takes a whole
  number`), as are `name = 3` and `port = 80.0`; the template's values too.
- Durations and time and network values are strings in the file. time.Time is RFC
  3339 text; native TOML datetimes are unsupported. Integers have signed 64-bit
  range. Syntax limits are the [toml package](https://github.com/lixenwraith/toml)'s.

## Store

```go
type Store interface {
	Load() ([]byte, error)
	Store(data []byte) error
}
```

- `Load` of a store that holds nothing returns an error matching
  `ErrConfigNotFound`. A store may also offer `Lock() (unlock func(), err error)`.
- `Memory` is a store in memory, for a test or a host with no file system: its
  zero value is ready, it holds nothing while its document is empty, it hands
  out and keeps copies, and it is safe for concurrent use.
- `LoadStore(s)` makes s's document the file source; `WithStore(s)` does so in a
  Builder. Errors of a store that is no FileStore carry no place.
- `Update(s, edit)` owns a read-modify-write: under s's lock when it offers one,
  then one at a time in the process, it loads (`old` is nil when s holds
  nothing), calls `edit(old)` and stores the result only when it differs from
  old, a FileStore's only over the file it loaded. A file changed as it is read,
  or made, replaced or removed between the read and the write, is read and
  edited again, twice, so
  `edit` may run three times; then Update fails with `ErrStoreChanged` (`the file
  was replaced while it was checked`), which another store's `Store` may return
  to ask the same. The lock is taken before the process's turn: a wait for
  another process's hold delays no other store's update. No Config lock is held
  meanwhile, so a store may read its Config. `edit`, the store's own methods and
  the validators `Persist` and `WriteUpgrade` run must not call `Update`, nor
  `Save`, `SaveSource`, `Persist` or `WriteUpgrade` of any Config: that waits for
  good.
- `Persist`, `WriteUpgrade` and `Save` write through Update
  ([documents](document.md)).

## FileStore

`FileStore{Path, Security, Mode, DirMode, LockWait}` is the one hardened file
reader and writer.

- `Load` reads a regular file, checked on the opened descriptor, without blocking
  on a FIFO, up to the size limit. Its errors keep the os error
  (`errors.Is(err, fs.ErrNotExist)`). Where there is no file system, in a page,
  every file reads as not found.
- `Store` writes a temporary file in the file's directory, syncs it, renames it
  over the file and syncs the directory. A file there keeps its mode, its owner
  and, as far as the writer may, its group; a new one gets `Mode`, 0600 when zero,
  and missing directories are made `DirMode`, 0755 when zero.
- `Store` writes the file a link names and leaves the link. It walks the path a
  name at a time, as the system resolves it, and writes in the directory reached:
  - Where only root and the writer may change a name (their directory no other
    user may write, or a sticky one and a name of theirs that is no link), it goes
    by the path and follows their links.
  - From the first directory another user may change, it holds each directory
    open in the one before, so none swapped in after its check is used. There it
    follows only that user's links, root's and the writer's as that user's where
    that user alone may change a name (Android's /data/user/0), and anyone's but
    root's and the writer's where anyone may write.
  - Through a directory it may not read, a writer but root goes on by the path,
    judging each link as it reads it: there a swap by that directory's owner, or by
    one who may change a name above it, can send the write into any directory the
    writer may write, under the file's name. Root is refused there. The file's
    directory needs read permission.
  - A link of another user leads only to what that user owns. A link refused is
    `ErrFileOwner`, naming it.
  - A group that may write a directory counts as another user, but for a writer,
    not root, whose own group it is.
  - On Windows and other hosts without Unix owners the system resolves the links
    on the way, junctions too, and the file's link is followed: no owner is judged,
    and a `..` climbs by the text, as the host reads it. Under Node.js a `..` after
    a link names another file than a load reads: give such a path without the link.
  - It refuses a link to nothing or past 40 links, on Unix a `..` after a
    directory not made yet (making none), what is no regular file, a file no one
    may write, a directory the writer may not write, another user's file the writer
    cannot leave its owner's, data over the size limit and every path its Load
    refuses.
- `Writable()` reports each refusal Store makes before it writes, and writes
  nothing.
- `Lock` takes an exclusive lock on the file's directory, made first as `Store`
  makes it (nothing is made on a path `Store` refuses), trying every 10 ms up to
  `LockWait` (a second when zero), then fails with `ErrStoreBusy`. The lock is
  the system's advisory directory lock on Linux, macOS and the BSDs: it holds
  between processes that update through config. Elsewhere, and on a file system
  without it, an update goes on unlocked, guarded within the process alone.
- A call asks the system who it runs as once, at its first check of an owner,
  and judges every directory, link and file of that call as that user. Nothing
  is kept for the next call: a program that drops privileges is judged as what
  it has become. An `Update` is three such calls: its lock, its load and its
  store.

## Security options

None is on unless set, and a file named explicitly is read whoever owns it.

- `MaxFileSize`: bytes read or written, DefaultMaxFileSize (10 MiB) when zero.
- `EnforceFileOwnership`: on Unix, refuses a file of another user but root
  (`ErrFileOwner`) and one its group or others may write (`ErrFileMode`), for a
  write as for a read, a new file's `Mode` included; it fails on other platforms.
- `RefusePerm`: on Unix, refuses a file holding any of these permission bits of
  its group or others (`ErrFileMode`, saying who may do what: `others may read
  it`), checked on the opened descriptor, for a write as for a read, a new
  file's `Mode` included: 0o077 for a file of its owner alone, 0o004 for one
  others may not read. It fails on other platforms.
- `PreventPathTraversal`: reads the path text only. It refuses a relative path
  climbing through `..`, not a link or an absolute path.
- `SetSecurityOptions` sets what the next `LoadFile` and `Save` give their file.
  The file already loaded, and its watcher, keep the options of its load: load it
  again to apply new ones.
