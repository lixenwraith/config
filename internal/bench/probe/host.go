//go:build probe_host

package main

import (
	"context"
	"flag"
	"net"
	"os"
	"regexp"
)

// A program of a terminal's kind links these whatever reads its settings: with
// this tag the probes hold them too, so what config adds beside them shows
func init() {
	if os.Getenv("PROBE_HOST") == "" {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", *flag.String("socket", "", ""))
	if err == nil {
		conn.Close()
	}
	flag.Parse()
	regexp.MustCompile(`\[\d+\]`).MatchString(flag.Arg(0))
}
