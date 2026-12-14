package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// FileDiscoveryOptions says how WithFileDiscovery picks the file: the flag's
// value, else the variable's, else the first regular file a search finds
type FileDiscoveryOptions struct {
	// Name is the file's base name, without extension, and its directory's
	// under the user's and the system's
	Name string

	// Extensions are tried in order; none means DefaultConfigExtensions
	Extensions []string

	// Paths are directories searched first, for Name with an extension
	Paths []string

	// EnvVar is the variable that names the file; empty, it is unset
	EnvVar string

	// CLIFlag names the file: "--config" in the arguments, read as LoadCLI reads
	// a key that takes a value, or the flag "config" of WithFlags' set
	CLIFlag string

	// UseXDG searches Name's directory under os.UserConfigDir's, or $HOME/.config
	// for a relative XDG_CONFIG_HOME on the Unix-likes but macOS, then, on the
	// Unix-likes, under each absolute XDG_CONFIG_DIRS entry and XDGSystemPaths
	UseXDG bool

	// UseCurrentDir searches the working directory, after Paths
	UseCurrentDir bool
}

// DefaultDiscoveryOptions looks for appName with each DefaultConfigExtensions
// under the user's and the system's directories, after --config and
// APPNAME_CONFIG, and never in the working directory
func DefaultDiscoveryOptions(appName string) FileDiscoveryOptions {
	return FileDiscoveryOptions{
		Name:       appName,
		Extensions: slices.Clone(DefaultConfigExtensions),
		EnvVar:     strings.ToUpper(appName) + "_CONFIG",
		CLIFlag:    "--config",
		UseXDG:     true,
	}
}

// dirs lists the directories a search tries, in order. A relative directory the
// environment names is left out: it would be the working directory's.
func (o FileDiscoveryOptions) dirs() []string {
	dirs := slices.Clone(o.Paths)
	if o.UseCurrentDir {
		if cwd, err := os.Getwd(); err == nil {
			dirs = append(dirs, cwd)
		}
	}
	if !o.UseXDG {
		return dirs
	}
	// XDG ignores a relative XDG_CONFIG_HOME, so its default stands; on macOS,
	// UserConfigDir fails only for want of a HOME
	user, err := os.UserConfigDir()
	if err != nil && systemDirs {
		user = filepath.Join(os.Getenv("HOME"), ".config")
	}
	roots := []string{user}
	if systemDirs {
		roots = append(append(roots, filepath.SplitList(os.Getenv("XDG_CONFIG_DIRS"))...), XDGSystemPaths...)
	}
	for _, dir := range roots {
		if filepath.IsAbs(dir) {
			dirs = append(dirs, filepath.Join(dir, o.Name))
		}
	}
	return dirs
}

// find returns the first regular file named Name with an extension in dirs, ""
// for none: a directory or a pipe of that name is passed over, a link followed
func (o FileDiscoveryOptions) find() string {
	if o.Name == "" {
		return ""
	}
	extensions := o.Extensions
	if len(extensions) == 0 {
		extensions = DefaultConfigExtensions
	}
	for _, dir := range o.dirs() {
		for _, ext := range extensions {
			path := filepath.Join(dir, o.Name+ext)
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
				return path
			}
		}
	}
	return ""
}

// takeFlag takes flag out of args as parseArgs reads a key that takes a value:
// --flag=value or --flag value, the last repeat winning, nothing after "--". A
// flag without a value gives the empty one.
func takeFlag(args []string, flag string) (value string, given bool, rest []string) {
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			rest = append(rest, args[i:]...)
			break
		}
		name, text, hasText := strings.Cut(args[i], "=")
		if name != flag {
			rest = append(rest, args[i])
			continue
		}
		if !hasText && i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
			i++
			text = args[i]
		}
		value, given = text, true
	}
	return value, given, rest
}
