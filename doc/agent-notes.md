# Agent notes

What earlier agents learned that neither `AGENTS.md` nor the docs state.

- logwisp is config's main user. A change is checked against it with a `go.work`
  outside both trees (`use <logwisp>`, `replace github.com/lixenwraith/config vX =>
  <this checkout>`, vX the version logwisp's `go.mod` names), given by `GOWORK=` on
  each command; logwisp's newer go directive makes the toolchain fetch itself. Its
  gates there: `go build ./...`, `go test ./...` and
  `GOOS=freebsd GOARCH=amd64 go build ./cmd/lw`.
- `go.mod` once named toml v0.1.3 while logwisp linked v0.10.0: minimal version
  selection hands users the newer codec, so config's tests ran on one nobody
  linked. Keep the toml in `go.mod` at the newest tag logwisp requires.
- FuzzLoadFile saves each file it loads, an fsync apiece, and the fuzzer minimizes
  every input that finds new coverage for up to `-fuzzminimizetime` (60 s), its runs
  uncounted: the progress line then sits at `0/sec`, which is no hang.
  `-fuzzminimizetime=50x` keeps a short run exploring.
