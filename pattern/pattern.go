// Package pattern is config's validator of text by a regular expression, a
// package of its own so that a program that validates by none links no regexp.
package pattern

import (
	"errors"
	"regexp"

	"github.com/lixenwraith/config"
)

// Match makes a validator of text that matches expr, which it compiles when
// made: an invalid one panics
func Match(expr string) func(string) error {
	re := regexp.MustCompile(expr)
	return func(s string) error {
		if !re.MatchString(s) {
			return &refusal{errors.New("must match pattern " + expr)}
		}
		return nil
	}
}

// refusal is an error as config's own validators make one: it matches
// config.ErrValidation over its detail
type refusal struct{ detail error }

func (e *refusal) Error() string        { return e.detail.Error() }
func (e *refusal) Unwrap() error        { return e.detail }
func (e *refusal) Is(target error) bool { return target == config.ErrValidation }
