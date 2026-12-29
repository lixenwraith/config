//go:build probe_ops && linux

package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lixenwraith/config"
	"github.com/lixenwraith/config/internal/bench"
)

// mark is a system call the runtime never makes: strace's log is cut at each
func mark() { syscall.Getppid() }

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// used is the process's CPU time, its voluntary context switches, and the bytes
// and calls of its reads
func used() (cpu time.Duration, switches, bytes, reads int64) {
	var r syscall.Rusage
	check(syscall.Getrusage(syscall.RUSAGE_SELF, &r))
	io, err := os.ReadFile("/proc/self/io")
	check(err)
	for line := range strings.Lines(string(io)) {
		name, text, _ := strings.Cut(strings.TrimSpace(line), ": ")
		switch n, _ := strconv.ParseInt(text, 10, 64); name {
		case "rchar":
			bytes = n
		case "syscr":
			reads = n
		}
	}
	return time.Duration(r.Utime.Nano() + r.Stime.Nano()), r.Nvcsw, bytes, reads
}

// systemNotify is config.SystemNotify in a probe built with probe_notify too:
// only that probe links the system's reports
var systemNotify config.Notifier

// The op named by the first argument runs between two marks on the file named
// by the second: a store's load and write, a Config's, or a wait of so many
// seconds with a watcher at rest (watch) or with none (idle); file prints the
// file. The watcher is the package's default, or by the arguments after the
// seconds: stat or content, and notify.
func main() {
	if os.Args[1] == "file" {
		os.Stdout.WriteString(bench.File)
		return
	}
	op, path := os.Args[1], os.Args[2]
	store := config.FileStore{Path: path}
	cfg, err := config.NewBuilder().WithTarget(bench.Defaults()).WithFile(path).WithArgs(nil).Build()
	check(err)
	check(cfg.Set("window.columns", 132))
	watching := config.DefaultWatchOptions()
	for _, how := range os.Args[min(4, len(os.Args)):] {
		switch op += " " + how; {
		case how == "stat":
			watching.Check = config.CheckStat
		case how == "content":
			watching.Check = config.CheckContent
		case how == "notify" && systemNotify != nil:
			watching.Notify = systemNotify
		default:
			check(fmt.Errorf("no watcher %q in this probe", how))
		}
	}
	wait := func() {
		seconds, err := strconv.Atoi(os.Args[3])
		check(err)
		cpu, switches, bytes, reads := used()
		time.Sleep(time.Duration(seconds) * time.Second)
		cpu2, switches2, bytes2, reads2 := used()
		fmt.Printf("%s %ds: cpu %v, wake-ups %d, read %d bytes in %d calls\n", op, seconds, cpu2-cpu, switches2-switches, bytes2-bytes, reads2-reads)
	}
	ops := map[string]func(){
		"load":     func() { _, err := store.Load(); check(err) },
		"store":    func() { check(store.Store([]byte(bench.File + "# stored\n"))) },
		"loadfile": func() { check(cfg.LoadFile(path)) },
		"persist":  func() { check(cfg.Persist(store)) },
		"save":     func() { check(cfg.Save(path)) },
		"watch":    func() { cfg.AutoUpdateWithOptions(watching); wait() },
		"idle":     wait,
	}
	run, ok := ops[os.Args[1]]
	if !ok {
		check(fmt.Errorf("no op %q", os.Args[1]))
	}
	mark()
	run()
	mark()
}
