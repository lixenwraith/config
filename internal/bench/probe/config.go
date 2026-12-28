//go:build probe_config

package main

import (
	"fmt"
	"os"

	"github.com/lixenwraith/config"
	"github.com/lixenwraith/config/internal/bench"
)

func main() {
	settings := bench.Defaults()
	if _, err := config.NewBuilder().WithTarget(settings).WithFile(os.Args[1]).WithArgs(nil).Build(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(settings.Shell)
}
