//go:build !probe_toml && !probe_config && !probe_ops

// Command probe is the program measure.sh builds three ways, by tag, to see what
// a settings file costs a binary and a start: this one reads the file and no
// more, probe_toml decodes it by toml alone, probe_config builds a Config of it.
package main

import (
	"fmt"
	"os"
)

func main() {
	data, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(len(data))
}
