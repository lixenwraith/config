//go:build probe_toml

package main

import (
	"fmt"
	"os"

	"github.com/lixenwraith/config/internal/bench"
	"github.com/lixenwraith/toml"
)

func main() {
	data, err := os.ReadFile(os.Args[1])
	if err == nil {
		var settings bench.Settings[string]
		if err = toml.Unmarshal(data, &settings); err == nil {
			fmt.Println(settings.Shell)
			return
		}
	}
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
