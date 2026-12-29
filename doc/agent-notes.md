# Agent notes

What earlier agents learned that neither `AGENTS.md` nor the docs state.

- logwisp is config's main user. A change is checked against it with a `go.work`
  outside both trees (`use <logwisp>`, `replace github.com/lixenwraith/config vX =>
  <this checkout>`, vX the version logwisp's `go.mod` names, or the replace is not
  applied), given by `GOWORK=` on each command; logwisp's newer go directive makes
  the toolchain fetch itself. Its gates there: `go build ./...`, `go test ./...`
  and `GOOS=freebsd GOARCH=amd64 go build ./cmd/lw`.
- logwisp's tests pin none of the rules it runs on here, so they pass over a
  behavior change. What shows one is a transcript: a script that feeds `lw --check`
  a fixed list of failures (a file that does not parse, a wrong type, an unknown
  key, a value for a table, a missing file, a FIFO, an oversize file, a `.json`
  name, a climbing path, a bad variable, a bad flag, a found file of mode 0664 and
  one of another user), prints each answer with its exit code, and is diffed
  before and after the change.
- `go.mod` once named toml v0.1.3 while logwisp linked v0.10.0: minimal version
  selection hands users the newer codec, so config's tests ran on one nobody
  linked. Keep the toml in `go.mod` at the newest tag logwisp requires.
- Lock order is `pub`, `mutex`, then the struct cache's or the watcher's mutex,
  and `pub` is held while validators run. A test whose validator publishes to its
  own Config hangs by design: bound it with a timeout. `Update`'s process mutex is
  not reentrant either.
- toml's Document reparses the whole text per edit, so Upgrade, Persist and Save
  are quadratic in a hostile document; the edit budget (64 MiB of parsing) is the
  bound, and a call that spends it whole takes 0.6 to 3.5 s over a document of
  a megabyte (2.8 s on renames at the worst) and up to 4.5 s over one of 10 MiB
  that is a single table. Count edits before adding one to those paths.
- file.go's `align`, `kin`, `alike` and `work` mirror toml v0.14.0's pairing of a
  list's tables and what its edits cost; a toml bump re-checks them against its
  `align`, `kin`, `same`, `order`, `setTable` and `setTables`. `remove` charges
  what its `Delete` costs: two parses for any number of keys. `renameKeys`
  charges a rename `renameCost` parses of the text, seven: toml v0.17.0's
  `Rename` parses what it writes once, and its passes beside take up to 5.3
  parses more, the most where an inline table is written again. A toml bump that
  touches `Rename` measures it again: a table of thousands of keys into an
  inline table, and one key into an inline table that holds an array of a
  million booleans. `heldAt` reads through tables alone: a key under an array of
  tables is never asked of toml, which would rename it in each. `covered` and
  `keyPaths` mirror its Fill (`holds`, `fillInside`): an upgrade skips the fill
  only where Fill would add nothing. `work` charges a find a sixteenth of a
  parse, which v0.14.0 does in a fiftieth: high, never low.
- A refusal's words are held once, in sized types
  (TestARefusalSaysWhatThePathTakes): an `int` path's carry its range where an
  int is 32 bits, so a test of one builds its text from `wholeInt`.
- The ownership rules differ for root. Run the tests both ways from a root shell:
  `go test -c -o <dir>/config.test .`, then, in a directory uid 65534 can enter,
  `TMPDIR=<dir>/tmp HOME=<dir>/tmp setpriv --reuid 65534 --regid 65534
  --clear-groups <dir>/config.test`.
- The two-process tests (TestUpdateLosesNoWriteBetweenProcesses and its
  neighbors) run the test binary again as the other writer, and skip on a host
  that locks no directory.
- FileStore's walk (`target`) goes by the path while only root and the writer can
  change the names on it (`holds`), and from the first directory another user can,
  opens each directory inside the one before (`os.Root`, `name + "/."`, SameFile
  against its Lstat): there a walk by text writes, after a swap between two calls,
  in another directory, which a SameFile on the last cannot tell. A climb above a
  held directory is held too (its text goes back through the cwd); a directory a
  writer but root may not read is walked by text (todo.md). The three-user rules
  run only as root (TestStoreKeepsToOneOwner), the group rule as a writer but root
  through holds() on a stand-in FileInfo. A race shows only in a probe: strace's
  `-e inject=<syscall>:delay_enter=2s` holds the window while the other user's
  `setpriv --reuid` process swaps names, or a loop does.
- Discovery tests isolate HOME, XDG_CONFIG_HOME, XDG_CONFIG_DIRS and
  XDGSystemPaths (isolateDiscovery) and name the app `zzdisc`, so the host's own
  `/etc` never matches. A FIFO in a test comes from the mkfifo helper, which
  skips where the system call is missing.
- FuzzLoadFile saves over each file it loads, an fsync apiece, and the fuzzer
  minimizes every input that finds new coverage for up to `-fuzzminimizetime`
  (60 s), its runs uncounted: the progress line then sits at `0/sec`, which is no
  hang. `-fuzzminimizetime=50x` keeps a short run exploring. FuzzUpgrade is the
  target for a change to the unknown-key walk, Upgrade or the judgment Persist
  shares with it; FuzzLoadCLI for the argument grammar.
- Benchmarks are `bench_test.go` over the shapes of `internal/bench`; what a
  benchmark cannot count is `internal/bench/measure.sh`. A timed loop checks its
  errors inline: a helper that calls `t.Helper` walks the stack, 130 ns a call,
  which was most of a read's row. `b.ReportMetric` goes after the loop. Compare
  two trees in rotated rounds on one pinned core, and run a second copy of the
  older tree as control: two builds of one source read 1 to 3% apart.
- What a program does not use it must not link. Code only an option needs is
  reached from Build through a func value the option sets (`discover`,
  `readFlags`, `bindFlags`, the template's): a direct call links it into every
  program. One reachable `strings.Replacer.Replace` links 20 KB. `net/url` is not
  imported: `urlNamed` tells its types by name, and a URL is parsed and written
  through `encoding.BinaryUnmarshaler` and `fmt.Stringer`, which the linker keeps
  for a program that has the type. `net` is not imported either: `netNamed`
  tells `net.IP` and `net.IPNet` by name, they are written through
  `fmt.Stringer` and read by network.go's parser, which
  TestNetTextIsReadAsNetReadsIt and FuzzNetText hold to `net.ParseIP` and
  `net.ParseCIDR`. Reading an address through `encoding.TextUnmarshaler` would
  be the package's first call of `UnmarshalText`, and the linker then keeps that
  method of every type a program holds in an interface: 2.9 to 16 KB in every
  program. `flag`, `regexp` and net's validators are imported by `flags`,
  `pattern` and `address` alone, which the package's own tests cannot import (a
  cycle): a test hands a flag set over through test_helpers_test.go's `flagSet`.
  Check with `go tool nm` on the probes and with `go list -deps .`.
- `flags.Generate` gives a path that starts with a dash no flag, where v0.9.1's
  method of the Config panicked: package flag takes no such name.
- An item's `currentValue` is set by whatever writes the item (`put`, `set`,
  `register`, `merge`, a struct's staging, `Reset`, `alone`, `setMark`), and
  `rank` sets all after a change of precedence: a new writer that skips it
  publishes a stale value, and one that takes `item.first` alone publishes a
  marked path's value as its top source wrote it: where a state has marks,
  `underMarks` (asked by `effective`, `rank` and `admission.replace`) lays a
  table marked overlay over, by its key function's names, and makes one value at
  a path marked single the list. A state's `tables` and `marks` are copied on a
  candidate's first write.
- `admitValue`, `typedValue` and `converted` are the state's because they read
  the path's marks: a judgment that decodes a held value by another route
  refuses a marked path's one value. An item's effective value at a path marked
  single is the list already, so `GetTyped` asks no mark and its scalar read
  pays nothing; `Get`, `Debug` and the events of a reload read it as written
  (`written`), and only where `state.singles` says a path is so marked: a new
  writer of marks goes through `candidate.mark`, or the flag misses it.
- A file's list, table or pointer value is converted once: where a struct will
  be filled of the candidate (a typed validator's, Build's target), admission
  converts it into the field its path names in a struct of that type (`place`,
  `placed`), at the depth a fill decodes that field, and the fill sets it
  (`sourceTables.takes`): the last struct takes the value, one before it a copy.
  What does not fit (a scalar, a text source's value, a table laid over, a type
  with no nil, a field behind a pointer or of another type) is admitted and
  decoded as before.
- A whole item used after a map lookup is copied out of the map every time, even
  where only a rare branch uses it. What a rare branch needs it looks up again
  (`takes`, `getWritten`), and what few fills have is asked behind one flag
  (`sourceTables.few`).
- A place travels up from the decoder as `inside` (a key or an index), never
  as text; `keyError` spells it into `KeyError.Key` and keeps the chain, which
  Upgrade reads for an open table's key and for `Change.Err`, whose text must
  not move. A read's error is the chain's own text. A KeyError a load makes
  itself gets its line in place; a validator's is copied, since a validator may
  return one value from every call and callers match it with `errors.Is`.
- What a func value is handed is the heap's: escape analysis does not follow an
  indirect call, and results by value are heavy at the call. An option's code
  that needs working state gets one struct that only its own branch allocates.
  Config stands at the edge of its allocation class: one field more anywhere
  moves the bytes of every Build by 32, so a new field needs a byte freed.
- A row of a few tens of nanoseconds moves with the layout alone: the same
  source shifted by 32, 64 and 96 bytes of padding functions read
  Read/GetTyped/duration 73 to 79 ns. A move inside that band is no finding:
  compare the means of shifted builds, or read the function's code
  (`go tool objdump -s`).
- A load's own tree is held uncopied (`admitValue` with copies false), so no
  reader may hand a held container out and nothing may write one; a held text
  keeps the block of up to 1 KB toml cut it from.
- A slice stored through a pointer receiver has its backing on the heap (a
  struct's staging passes its position by value for that); copying a whole item
  out of the map costs a typed read 4 ns, so `GetTyped` reads one field.
- A change to how values are read, admitted or written is checked against the
  last release as an oracle, outside the tree: both versions of config and toml
  copied under two import paths into one module, one adapter instantiated per
  side, and seeded scenarios (schemas, sources, operations, documents) whose
  every result and error text must agree; mutations of the new copy prove it
  sees. It found what the tests did not: a struct copied as one block carrying
  its `toml:"-"` fields. Run as root it must keep generated file names inside
  its own directory: a climbing name once wrote under `/etc`. Since refusals
  name elements and lines, its texts are compared as v0.8.1 worded them (an
  element back as `index n: ` and `key: `, lines off), and a declaration a
  version adds must be let through its pin of the exported names.
- A timing on a shared machine reads 3% apart for one binary. Instructions do
  not: `GODEBUG=asyncpreemptoff=1 GOGC=off GOMAXPROCS=1 valgrind --tool=callgrind
  <test binary> -test.bench <row> -test.benchtime <n>x`, at two counts, the
  difference over the difference; map order leaves 0.3%.
- A watcher with a Notifier (`notified`, watch.go) starts it anew before every
  poll and stops the one before: that is why a Notifier neither follows a
  replaced file nor drains anything, and why a late report wakes nobody (each
  instance has its own channel). The default loop is the one above it: keep new
  work out of it, every watching program links it. The system's reports are
  linked through `SystemNotify` alone (`internal/bench/measure.sh size` counts
  their symbols). watch_kqueue.go was cross-compiled and vetted and never run.
- Linux takes 12 to 24 ms to close an inotify instance that holds a watch (5 us
  with none): nothing a poll, a stop or a caller waits for may close one, so the
  loop hands every Notifier's stop to a goroutine. Run the watcher's tests with
  `GOMAXPROCS=1` too: one P showed that wait every time where four hid it.
- A test of the watcher waits for what must happen with a generous bound
  (`notifyWait`) and never takes a quiet spell for a rest: the loop says when it
  rests (`watcher.beneath`). Only "nothing happens" is timed. Tests count polls
  in a wrapping Notifier (`notifiedWatcher`, `rested`) and script reports with
  `scripted`.
