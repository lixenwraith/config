package config

import (
	"errors"
)

// Error categories, matched with errors.Is
var (
	// ErrNotConfigured: the call needs setup the Config lacks, as AsStruct without a target
	ErrNotConfigured = errors.New("operation requires additional configuration")

	ErrConfigNotFound = errors.New("configuration file not found")
	ErrCLIParse       = errors.New("failed to parse command-line arguments")
	ErrEnvParse       = errors.New("failed to parse environment variables")

	// ErrValueSize: a string longer than MaxValueSize
	ErrValueSize = errors.New("value size exceeds maximum")

	// ErrPathNotFound: a typed read of a path no registration made
	ErrPathNotFound = errors.New("configuration path not found")

	// ErrPathNotRegistered: a Set, BindFlags or Unregister of a path no registration made
	ErrPathNotRegistered = errors.New("configuration path not registered")

	// ErrInvalidPath: a path that breaks the key syntax, or overlaps a registered one
	ErrInvalidPath = errors.New("invalid configuration path")

	// ErrTypeMismatch: a value or argument the call cannot take, as a value its path's default refuses
	ErrTypeMismatch = errors.New("type mismatch")

	ErrValidation = errors.New("configuration validation failed")

	// ErrFileFormat: a JSON or YAML file name, or values TOML cannot hold
	ErrFileFormat = errors.New("unsupported file format")

	// ErrDecode: TOML that does not parse, or a value its destination cannot take
	ErrDecode = errors.New("failed to decode value")

	ErrFileAccess = errors.New("file access denied")
)

// wrapError joins a category and its detail, so errors.Is matches either
func wrapError(base error, detail error) error {
	return errors.Join(base, detail)
}
