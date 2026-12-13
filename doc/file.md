# Files and stores

The file source is one TOML document, held by a `Store`. `LoadFile(path)` is
`LoadStore` of the `FileStore` at path under the Config's security options.

## Loading

- A load parses and checks before it publishes: a syntax error, a refused value,
  an unknown key under strict keys, a required path or a validator's refusal, and
  a failed read all leave the prior values, document and store.
- Only registered paths are applied; a registered map takes a whole table. A value
  where registered paths need a table is refused at that key (`server: not a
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
- `LoadStore(s)` makes s's document the file source; `WithStore(s)` does so in a
  Builder. Errors of a store that is no FileStore carry no place.
- `Update(s, edit)` owns a read-modify-write: one at a time in the process, under
  s's lock when it offers one, it loads (`old` is nil when s holds nothing), calls
  `edit(old)` and stores the result only when it differs from old. No Config lock
  is held meanwhile, so a store may read its Config. `edit` must not call Update.
- `Persist`, `WriteUpgrade` and `Save` write through Update
  ([documents](document.md)).

## FileStore

`FileStore{Path, Security, Mode, LockWait}` is the one hardened file reader and
writer.

- `Load` reads a regular file, checked on the opened descriptor, without blocking
  on a FIFO, up to the size limit. Its errors keep the os error
  (`errors.Is(err, fs.ErrNotExist)`). Where there is no file system, in a page,
  every file reads as not found.
- `Store` writes a temporary file in the file's directory, syncs it, renames it
  over the file and syncs the directory. A file there keeps its mode, its owner
  and, as far as the writer may, its group; a new one gets `Mode`, 0600 when zero,
  and missing directories are made 0755.
- `Store` writes the file a link names and leaves the link, but only when every
  link and the file have one owner, else `ErrFileOwner`. It refuses a link to
  nothing, what is no regular file, a file no one may write, a directory the
  writer may not write, another user's file the writer cannot leave its owner's,
  data over the size limit and every path its Load refuses.
- `Writable()` reports each refusal Store makes before it writes, and writes
  nothing.
- `Lock` takes an exclusive lock on the file's directory, making it first, trying
  every 10 ms up to `LockWait` (a second when zero), then fails with
  `ErrStoreBusy`. The lock is the system's advisory directory lock on Linux,
  macOS and the BSDs: it holds between processes that update through config.
  Elsewhere, and on a file system without it, an update goes on unlocked, guarded
  within the process alone.

## Security options

None is on unless set, and a file named explicitly is read whoever owns it.

- `MaxFileSize`: bytes read or written, DefaultMaxFileSize (10 MiB) when zero.
- `EnforceFileOwnership`: on Unix, refuses a file of another user but root
  (`ErrFileOwner`) and one its group or others may write (`ErrFileMode`), for a
  write as for a read; it fails on other platforms.
- `PreventPathTraversal`: reads the path text only. It refuses a relative path
  climbing through `..`, not a link or an absolute path.
- `SetSecurityOptions` sets what the next `LoadFile` and `Save` give their file.
  The file already loaded, and its watcher, keep the options of its load: load it
  again to apply new ones.
