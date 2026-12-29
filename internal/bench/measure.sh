#!/usr/bin/env bash
# What go test -bench cannot count: the bytes config adds to a stripped binary
# and which packages make them, what runs before main, a start, a store's
# system calls and a watcher's minute at rest by each of its ways. Linux, with
# strace for the calls.
#   measure.sh [size] [init] [symbols] [start] [calls] [watch]   (default: all)
#   RUNS=200 starts timed, SECONDS_AT_REST=60, CPU=2 the core they are pinned to
set -euo pipefail
cd "$(dirname "$0")/../.."
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
want=${*:-size init symbols start calls watch}
runs=${RUNS:-200} rest=${SECONDS_AT_REST:-60} cpu=${CPU:-2}
pin() { if command -v taskset >/dev/null; then taskset -c "$cpu" "$@"; else "$@"; fi; }

file=$out/terminal.toml

for kind in none toml config ops; do
	tags=probe_$kind
	CGO_ENABLED=0 go build -trimpath -tags "$tags" -ldflags='-s -w' -o "$out/$kind" ./internal/bench/probe
	CGO_ENABLED=0 go build -trimpath -tags "$tags" -o "$out/$kind.sym" ./internal/bench/probe
done
for kind in toml config; do
	CGO_ENABLED=0 go build -trimpath -tags "probe_$kind,probe_host" -ldflags='-s -w' -o "$out/$kind.host" ./internal/bench/probe
done
CGO_ENABLED=0 go build -trimpath -tags probe_ops,probe_notify -ldflags='-s -w' -o "$out/notify" ./internal/bench/probe
CGO_ENABLED=0 go build -trimpath -tags probe_ops,probe_notify -o "$out/notify.sym" ./internal/bench/probe
"$out/ops" file >"$file"

# by_package sums a binary's symbols by package: bytes, then the package
by_package() {
	go tool nm -size "$1" | awk '$3 ~ /^[TtRrDd]$/ {
		name = $4; sub(/^type:\.(eq|hash)\./, "", name); sub(/^go:itab\.\*?/, "", name); sub(/\[.*/, "", name)
		slash = match(name, /.*\//) ? RLENGTH : 0
		rest = substr(name, slash + 1); dot = index(rest, ".")
		pkg = dot ? substr(name, 1, slash + dot - 1) : "(other)"
		if ($4 ~ /^type:/) pkg = "(types)"
		else if ($4 ~ /^go:/) pkg = "(linker)"
		sum[pkg] += $2
	} END { for (p in sum) print sum[p], p }'
}

for step in $want; do
	case $step in
	size)
		echo "== stripped binary, bytes"
		none=$(stat -c %s "$out/none") toml=$(stat -c %s "$out/toml") config=$(stat -c %s "$out/config")
		printf '%-28s %9d\n' "reads the file" "$none" "toml alone" "$toml" "config" "$config"
		printf '%-28s %9d\n' "toml over reading" $((toml - none)) "config over toml" $((config - toml))
		echo "-- in a program that links net, flag, regexp and context whatever reads its settings"
		toml=$(stat -c %s "$out/toml.host") config=$(stat -c %s "$out/config.host")
		printf '%-28s %9d\n' "toml alone" "$toml" "config" "$config" "config over toml" $((config - toml))
		echo "-- a program that watches its file, and one the system wakes (SystemNotify), with the symbols of the reports in each"
		ops=$(stat -c %s "$out/ops") notify=$(stat -c %s "$out/notify")
		reports='inotify|kqueue|config\.SystemNotify|openReports|config\.\(\*reports\)'
		printf '%-28s %9d %4d\n' "watches" "$ops" "$(go tool nm "$out/ops.sym" | grep -cE "$reports" || true)" \
			"is woken" "$notify" "$(go tool nm "$out/notify.sym" | grep -cE "$reports" || true)"
		printf '%-28s %9d\n' "the reports" $((notify - ops))
		;;
	init)
		echo "== before main: packages initialized, clock and heap (GODEBUG=inittrace=1)"
		for kind in none toml config; do
			GODEBUG=inittrace=1 "$out/$kind" "$file" 2>&1 >/dev/null | awk -v kind="$kind" '$1 == "init" {
				n++; ms += $5; bytes += $8; allocs += $10 } END { printf "%-8s %3d packages %7.3f ms %8d bytes %6d allocs\n", kind, n, ms, bytes, allocs }'
		done
		echo "-- what config's probe initializes that toml's does not, and config's own"
		GODEBUG=inittrace=1 "$out/toml" "$file" 2>&1 >/dev/null | awk '$1 == "init" { print $2 }' | sort >"$out/toml.init"
		GODEBUG=inittrace=1 "$out/config" "$file" 2>&1 >/dev/null | awk '$1 == "init" { print $2, $5, $8, $10 }' |
			sort | join -v1 - "$out/toml.init" | awk '{ printf "%-40s %6.3f ms %6d bytes %4d allocs\n", $1, $2, $3, $4 }'
		;;
	symbols)
		echo "== packages by the bytes of their symbols config's probe holds over toml's (unstripped; top 25)"
		by_package "$out/toml.sym" | sort -k2 >"$out/toml.pkg"
		by_package "$out/config.sym" | sort -k2 >"$out/config.pkg"
		join -1 2 -2 2 -a1 -e0 -o 0,1.1,2.1 "$out/config.pkg" "$out/toml.pkg" |
			awk '{ d = $2 - $3; total += d; all += $2; print d, $2, $1 } END { print total, all, "(all)" }' | sort -rn | head -26 |
			awk '{ printf "%9d over toml, %9d in all  %s\n", $1, $2, $3 }'
		echo "-- config's own symbols in its probe, by file's concern (bytes)"
		go tool nm -size "$out/config.sym" | awk '$3 ~ /^[TtRrDd]$/ && $4 ~ /lixenwraith\/config\./ {
			name = $4; sub(/.*lixenwraith\/config\./, "", name)
			kind = "other"
			if (name ~ /atcher|Watch|AutoUpdate|notify/) kind = "watcher"
			else if (name ~ /iscover|find|dirs|takeFlag/) kind = "discovery"
			else if (name ~ /Env|env/) kind = "environment"
			else if (name ~ /[Ff]lag|CLI|parseArgs|commandLine/) kind = "command line"
			else if (name ~ /FileStore|dirAt|place|target|lockDir|holds|trusted|keepOwner|Update|update|replace|Writable|destination|refuses/) kind = "store"
			else if (name ~ /[Uu]pgrade|Persist|[Ss]ave|edited|work|align|kin|alike|keeping|fill|remove|amend|judge|Template/) kind = "documents"
			sum[kind] += $2 } END { for (k in sum) printf "%9d  %s\n", sum[k], k }' | sort -rn
		;;
	start)
		echo "== a start, exec to exit, median of $runs in ms, pinned"
		for kind in none toml config; do
			for ((i = 0; i < runs; i++)); do
				a=${EPOCHREALTIME/./}
				pin "$out/$kind" "$file" >/dev/null
				b=${EPOCHREALTIME/./}
				echo $((b - a))
			done | sort -n | awk -v kind="$kind" '{ v[NR] = $1 } END { printf "%-8s %.3f\n", kind, v[int((NR + 1) / 2)] / 1000 }'
		done
		;;
	calls)
		echo "== system calls between the marks, the runtime's own (futex, nanosleep, mmap, ...) left out"
		for op in load store loadfile persist save; do
			cp "$file" "$out/op.toml"
			strace -f -o "$out/trace" "$out/ops" "$op" "$out/op.toml" >/dev/null
			awk '{ sub(/^[0-9]+ +/, "") } /^getppid\(/ { on = !on; next } on && /^[a-z0-9_]+\(/ {
				name = $0; sub(/\(.*/, "", name)
				if (name !~ /^(futex|nanosleep|mmap|munmap|madvise|rt_sig.*|sched_yield|getpid|tgkill|clone3?|epoll_.*|sigaltstack|gettid|mprotect|prctl|rseq|set_robust_list|getrandom|eventfd2|clock_.*)$/) { n[name]++; total++ }
			} END { printf "%-9s %3d:", op, total; for (k in n) printf " %s %d", k, n[k]; print "" }' op="$op" "$out/trace"
		done
		;;
	watch)
		echo "== $rest s at rest: a watcher of an untouched file by content, by stat and woken by the system, and none"
		cp "$file" "$out/op.toml"
		pin "$out/ops" watch "$out/op.toml" "$rest" content &
		pin "$out/ops" watch "$out/op.toml" "$rest" stat &
		pin "$out/notify" watch "$out/op.toml" "$rest" stat notify &
		pin "$out/ops" idle "$out/op.toml" "$rest" &
		wait
		;;
	esac
done
