// Command example shows config's shape in one run: a template that holds the
// defaults and the file's comments, a validator, a store, an upgrade of an older
// file, and Persist for what the program itself sets.
package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/lixenwraith/config"
)

type Settings struct {
	Server struct {
		Host string `toml:"host"`
		Port int64  `toml:"port"`
	} `toml:"server"`
	LogLevel string `toml:"log-level"`
}

const template = `# example settings
log-level = "info" # debug, info, warn or error

[server]
host = "localhost"
port = 8080 # 1024 to 65535
`

// validate judges every state before it is published, and names what it refuses
func validate(c *config.Config) error {
	port, err := config.GetTyped[int64](c, "server.port")
	if err != nil {
		return err
	}
	if port < 1024 || port > 65535 {
		return &config.KeyError{Path: "server.port", Err: errors.New("want 1024 to 65535")}
	}
	return nil
}

func main() {
	dir, err := os.MkdirTemp("", "config-example")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if err := run(config.FileStore{Path: filepath.Join(dir, "example.toml")}); err != nil {
		log.Print(err)
	}
}

func run(store config.FileStore) error {
	// An older file: a key the schema no longer takes, a port the validator refuses
	older := "verbose = true\n\n[server]\nport = 80\n"
	if err := os.WriteFile(store.Path, []byte(older), 0600); err != nil {
		return err
	}

	// EXAMPLE_SERVER_HOST and --server.host=... outrank the file
	cfg, err := config.NewBuilder().
		WithTarget(&Settings{}).
		WithTemplate([]byte(template)).
		WithValidator(validate).
		WithEnvPrefix("EXAMPLE_").
		Build()
	if err != nil {
		return err
	}

	changes, err := cfg.WriteUpgrade(store)
	if err != nil {
		return err
	}
	for _, change := range changes {
		fmt.Printf("upgrade: %s %s\n", change.Kind, change.Path)
	}
	if err := cfg.LoadStore(store); err != nil {
		return err
	}

	// A refused change returns the validator's words and keeps the prior state
	if err := cfg.Set("server.port", 80); err != nil {
		fmt.Println("refused:", err)
	}

	// What the program sets is the runtime source; Persist writes that alone
	if err := cfg.Set("log-level", "debug"); err != nil {
		return err
	}
	if err := cfg.Persist(store); err != nil {
		return err
	}

	latest, err := cfg.AsStruct()
	if err != nil {
		return err
	}
	source, _ := cfg.SourceOf("log-level")
	fmt.Printf("settings: %+v (log-level from %s)\n", *latest.(*Settings), source)

	text, err := os.ReadFile(store.Path)
	if err != nil {
		return err
	}
	fmt.Printf("%s:\n%s", filepath.Base(store.Path), text)
	return nil
}
