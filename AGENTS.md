This is a contract, not a suggestion.

This file holds what agents need to know of config alone. The rules every
lixenwraith repository shares are in [AGENTS-COMMON.md](AGENTS-COMMON.md), and
they bind every repository in the task: read them before this file. Line 1 of each
copy is its version; `head -n1 ../*/AGENTS-COMMON.md` lists the copies in the
task's checkouts, and where another lixenwraith repository's copy is higher than
this one's, read that copy first. Where this file and AGENTS-COMMON.md disagree,
this file holds for config.

# config

Thread-safe configuration from TOML files, environment variables, command-line
arguments and registered defaults. [doc/architecture.md](doc/architecture.md) says
how it works.

## Scope

- The module imports the standard library and `lixenwraith/toml` alone. A change
  toml needs lands in that module, under its own rules, and config takes its tag.

## Gates

`go build ./...`, `go vet ./...`, `gofmt -l` on changed files and `go test ./...`.
- A change behind a build constraint also compiles the other side's tests:
  `GOOS=windows GOARCH=amd64 go test -c -o /dev/null .`.
- A change to code a fuzz target reads runs that target a minute
  (`go test -run '^$' -fuzz '^FuzzLoadFile$' -fuzztime=1m`).
- CI runs the `-race` tests, with the `GOARCH=386` tests and a fuzz target.
