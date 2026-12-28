package config

import (
	"errors"
	"strconv"
	"strings"
)

// Error kinds, matched with errors.Is: an error matches the one that says what
// failed. Those that are another's too are written out: a call would make them
// before main.
var (
	// ErrNotConfigured: the call's setup is lacking or contradicts itself, as AsStruct or a typed validator
	// without a target, a second Build, a nil store or flag set, a flag name the set does not define, or
	// WithStore beside WithSecurityOptions
	ErrNotConfigured = errors.New("operation requires additional configuration")

	ErrConfigNotFound = errors.New("configuration file not found")

	// ErrCLIParse and ErrEnvParse match every error of that source's load, beside its kind
	ErrCLIParse = errors.New("failed to parse command-line arguments")
	ErrEnvParse = errors.New("failed to parse environment variables")

	// ErrValueSize: a string longer than MaxValueSize
	ErrValueSize = errors.New("value size exceeds maximum")

	// ErrPathNotFound: a typed read of a path no registration made
	ErrPathNotFound = errors.New("configuration path not found")

	// ErrPathNotRegistered: a path no registration made, given to Set, Unregister, a whitelist or a flag's mapping
	ErrPathNotRegistered = errors.New("configuration path not registered")

	// ErrInvalidPath: a path that breaks the key syntax, or overlaps a registered one
	ErrInvalidPath = errors.New("invalid configuration path")

	// ErrTypeMismatch: a value or argument the call cannot take, as a value its path's default refuses
	ErrTypeMismatch = errors.New("type mismatch")

	// ErrValidation: a validator's refusal, a required path no source sets, or a key StrictKeys refuses
	ErrValidation = errors.New("configuration validation failed")

	// ErrFileFormat: a JSON or YAML file name, or values TOML cannot hold
	ErrFileFormat = errors.New("unsupported file format")

	// ErrDecode: TOML that does not parse, or a value its destination cannot take
	ErrDecode = errors.New("failed to decode value")

	// ErrFileAccess: a file that cannot be read or written, or that a check refuses
	ErrFileAccess = errors.New("file access denied")

	// ErrFileOwner and ErrFileMode are what EnforceFileOwnership refuses, a file of another
	// user but root and one its group or others may write, ErrFileMode a bit RefusePerm names
	// too; ErrFileOwner is also a store through a link, on the way or at the file, of another
	// user than what it names or one another user may have put in its way, or over a file the
	// writer cannot leave its owner's. Each is ErrFileAccess too.
	ErrFileOwner = error(&failure{kind: ErrFileAccess, err: errors.New("the file belongs to another user")})
	ErrFileMode  = error(&failure{kind: ErrFileAccess, err: errors.New("the file's group or others may write it")})

	// ErrStoreBusy is a store's lock another writer held too long, ErrStoreChanged a document
	// another writer replaced or changed under a read or an update, which Update tries again
	// twice. Each is ErrFileAccess too.
	ErrStoreBusy    = error(&failure{kind: ErrFileAccess, err: errors.New("the store stayed locked by another writer")})
	ErrStoreChanged = error(&failure{kind: ErrFileAccess, err: errors.New("the file was replaced while it was checked")})
)

// failure is the one error type config makes. errors.Is matches its kind and, for
// a load of the environment or the command line, that origin, and reaches the
// detail beneath. Its text is the detail's unless config words the failure.
type failure struct {
	kind, origin error
	text         string
	err          error
}

func (e *failure) Error() string {
	if e.text != "" {
		return e.text
	}
	return e.err.Error()
}
func (e *failure) Unwrap() error { return e.err }

// Is matches through the kind, so a kind that is itself an ErrFileAccess matches both
func (e *failure) Is(target error) bool { return errors.Is(e.kind, target) || target == e.origin }

func wrapError(kind error, detail error) error {
	return &failure{kind: kind, err: detail}
}

// KeyError is a value refused at Path, spelled as the path is registered. Key
// is what is refused, as UnknownKeys spells a key: Path, or an element of its
// value. Line is the line of the document that wrote it, from 1, 0 where none
// did. The text names Key, the line and the reason, never the value. A
// validator returns one, or several joined, by Path: Upgrade resets those.
type KeyError struct {
	Path string
	Key  string
	Line int
	Err  error
	in   error // what it was made of, which it still matches: Err under its elements, or the validator's own KeyError
}

func (e *KeyError) Error() string {
	text := e.Key
	if text == "" {
		text = e.Path
	}
	if e.Line > 0 {
		text += ", line " + strconv.Itoa(e.Line)
	}
	if e.Err == nil {
		return text
	}
	return text + ": " + e.Err.Error()
}
func (e *KeyError) Unwrap() error        { return e.Err }
func (e *KeyError) Is(target error) bool { return e.in != nil && e.in == target }

// reason is Err under the elements it was refused in, as a read words them
func (e *KeyError) reason() error {
	if in, ok := e.in.(*inside); ok {
		return in
	}
	return e.Err
}

// keyError is reason, a refusal of path's value, with the elements it was
// refused in spelled into the Key
func keyError(path string, reason error) *KeyError {
	key := &KeyError{Path: path, Key: path, Err: reason}
	for at, ok := reason.(*inside); ok; at, ok = key.Err.(*inside) {
		key.Key, key.Err, key.in = at.after(key.Key), at.err, reason
	}
	return key
}

func refused(path string, reason error) error {
	return wrapError(ErrTypeMismatch, keyError(path, reason))
}

// UnknownKeysError is a load StrictKeys refused: Keys are what Source, the file
// or the command line, held that no registered path takes, as UnknownKeys lists
// them, and Lines the line the document wrote each on, 0 for none, nil for the
// command line. It matches ErrValidation.
type UnknownKeysError struct {
	Source Source
	Keys   []string
	Lines  []int
}

func (e *UnknownKeysError) Error() string {
	if e.Source == SourceCLI {
		noun := "unknown key"
		if len(e.Keys) != 1 {
			noun += "s"
		}
		return "--" + strings.Join(e.Keys, ", --") + ": " + noun
	}
	return unknownText(e.Keys, e.Lines)
}

// unknownText words keys no registration takes, each quoted as toml words its
// own unknown keys, since one may hold a comma or a quote, and with its line
// of lines where it has one
func unknownText(keys []string, lines []int) string {
	quoted := make([]string, len(keys))
	for i, key := range keys {
		quoted[i] = strconv.Quote(key)
		if i >= len(lines) || lines[i] <= 0 {
			continue
		}
		if len(keys) == 1 {
			return "unknown key " + quoted[0] + ", line " + strconv.Itoa(lines[0])
		}
		quoted[i] += " (line " + strconv.Itoa(lines[i]) + ")"
	}
	if len(keys) == 1 {
		return "unknown key " + quoted[0]
	}
	return "unknown keys " + strings.Join(quoted, ", ")
}

// placed starts err's text with where the failure is, as the user wrote it
func placed(where string, err error) error {
	return &failure{text: where + ": " + err.Error(), err: err}
}

// sourced marks err as origin's load's. A value config refused reads under name,
// what that source calls the path, as the user wrote it; a required path's or a
// validator's refusal keeps its own words, whatever it holds.
func sourced(origin error, name func(path string) string, err error) error {
	if err == nil {
		return nil
	}
	f, ok := err.(*failure)
	if !ok {
		return &failure{origin: origin, err: err}
	}
	e := *f
	e.origin = origin
	if key, ok := f.err.(*KeyError); ok && f.kind != ErrValidation {
		e.text = name(key.Path) + ": " + key.Err.Error()
	}
	return &e
}
