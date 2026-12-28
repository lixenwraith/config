# Live reconfiguration

`AutoUpdate` starts a watcher of the file the file source's `FileStore` names;
`Watch` starts it if necessary and returns a subscription. A Config that follows
no file, or another kind of store, starts none and `Watch` returns a closed
channel. A file named at Build and not there yet is followed, and loads when it
appears. One the precedence leaves out at Build is neither read nor followed: a
later precedence that reads the file source needs a `LoadFile` first (under
discovery the file is then lost, until the `Store()` item of [to do](todo.md)),
and a file once loaded is followed whatever the precedence.

- Options (`WatchOptions`, the `...WithOptions` variants): the poll interval
  (1 s, at least 100 ms), the debounce (500 ms), the subscriber limit (100), the
  reload timeout (5 s), the mode check (on) and how a poll tells a change
  (`Check`: `CheckStat`, or `CheckContent`). While a watcher runs, a further
  call subscribes to it and its options are ignored: stop and start to change
  them.
- `Unwatch(ch)` ends and closes one subscription; `StopAutoUpdate` stops the
  watcher and closes them all, at once. A later `Watch` starts a new watcher.
  `IsWatching` and `WatcherCount` report the watcher and its subscriptions. A
  watched Config is freed only after `StopAutoUpdate`.
- `WatchFile(path)` loads another file and watches it with the running options; a
  failed load leaves the prior watcher and values. Loading another file directly
  stops the watcher; a load of the watched file by the same path, as written,
  keeps it and its subscriptions.

## What a poll does

One worker polls the file. By `CheckStat`, the default, a poll of a file at rest
is one stat: the file is read and fingerprinted only when its stat moved (another
file at the path, its size, mode, owner or modification time, and on Unix the
time its inode last changed, which no writer can put back), and until the
watcher has itself seen that stat stand for two seconds, since an edit inside
the file system's timestamp grain of the last would move nothing. By
`CheckContent` every poll reads and fingerprints it. What was read is judged by
its bytes either way, so a touch tells nothing, and a replacement by rename, a
deletion and a mode change are told alike. A new observation must stay unchanged
for the debounce interval. The reload is then a publication like any other:
types, required paths and validators judge it, and a refusal keeps the prior
state.

- `CheckStat` sees an edit that keeps the size and the times only at the file's
  next change: a writer that puts the modification time back on a host that
  tells no change time (Windows), or a file system's clock set back, which can
  date a later edit as an earlier one. `CheckContent` sees it at the next poll.
- A file at rest is not judged again: a read that would now fail, or that
  `EnforceFileOwnership` would now refuse because the program changed its user,
  is told when the file next changes.
- After a watcher starts, and after each change, the polls of the next two
  seconds read the file. Only a stat the watcher has itself seen stand that long
  is trusted, by its own clock, so a file's date and a file system's clock that
  differs from the program's change nothing. On a network file system a change
  shows when the stat the system caches expires. On Windows a poll at rest also
  opens the file, to tell that it is the same one.

- The bytes a load last applied are not judged again, nor bytes it refused until
  another version, a failed read or a deletion comes between: a watcher started
  right after a load, and the program's own `LoadFile` or `LoadUpgraded`, cause
  no second reload. What `Persist` wrote is reloaded like any edit and, masked
  by the runtime values, changes nothing. The watcher loads a file as written,
  never upgraded.
- The reload timeout covers the wait for other publications and the validators. A
  reload that outlasts it does not publish and is tried again at later polls. It
  cannot interrupt a read the system is blocked in.
- A stopped or superseded watcher cannot publish. Reads hold no Config lock.

## Events

A subscription receives strings; the constants are `EventFileDeleted` and its
neighbors.

- a registered path: its effective value changed in a reload. A file value masked
  by a higher source does not notify.
- `reload_error:<detail>`: the file could not be read or parsed, or its values
  were refused. The detail is `LoadFile`'s error on one line, a validator's line
  breaks as `; `. Told once, until another version, a failed read or a deletion
  comes between.
- `reload_timeout`: told once per observation, retried all the same.
- `file_deleted`: the file went; only once a file had been applied. The last
  state stays; a file created again is judged afresh, even bytes refused before,
  but not the bytes last applied.
- `permissions_changed`: with the mode check, the group's or others' permission
  bits changed since the last read. The content applies in the same pass. Where
  EnforceFileOwnership refuses the new mode the read fails, a `reload_error`.
- `precedence:<path>`: `SetPrecedence` changed the path's effective value.

`Set` and the other calls of the program send no event. A subscription buffers at
least 10 events and at least one per path registered when it subscribed, plus two,
so one reload fits whole; past that events are dropped, never blocked on: treat
them as hints and read the latest state. A `Watch` past the subscriber limit gets a
closed channel.
