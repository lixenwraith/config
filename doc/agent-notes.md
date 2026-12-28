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
  bound, and a call that spends it whole takes 0.6 to 3.5 s. Count edits before
  adding one to those paths.
- file.go's `align`, `kin`, `alike` and `work` mirror toml v0.14.0's pairing of a
  list's tables and what its edits cost; a toml bump re-checks them against its
  `align`, `kin`, `same`, `order`, `setTable` and `setTables`. `remove` charges
  what its `Delete` costs: two parses for any number of keys. `covered` and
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
  for a program that has the type. Check with `go tool nm` on the probes.
- An item's `currentValue` is set by whatever writes the item (`put`, `set`,
  `register`, `merge`, a struct's staging, `Reset`, `alone`, `setMark`), and
  `rank` sets all after a change of precedence: a new writer that skips it
  publishes a stale value, and one that takes `item.first` alone publishes a
  table marked overlay as its top source's keys (`effective`, `rank` and
  `admission.replace` lay it over). A state's `tables` and `marks` are copied on
  a candidate's first write.
- `admitValue`, `typedValue` and `converted` are the state's because they read
  the path's marks: a judgment that decodes a held value by another route
  refuses a marked path's one value. A typed read wraps by `oneList` first.
  `GetTyped`'s decode of what is no scalar asks `Config.marked`, an atomic that
  mirrors the state's single marks, so its scalar read pays nothing: a new
  writer of marks goes through `candidate.mark`, or the flag misses it.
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
