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
- file.go's `align`, `kin`, `alike` and `work` mirror toml v0.13.0's pairing of a
  list's tables and what its edits cost; a toml bump re-checks them against its
  `align`, `kin`, `same`, `order`, `setTable` and `setTables`. `remove` charges
  what its `Delete` costs: two parses for any number of keys.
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
