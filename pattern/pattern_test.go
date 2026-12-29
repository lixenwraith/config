package pattern

import (
	"errors"
	"testing"

	"github.com/lixenwraith/config"
)

func TestMatchValidatesByItsExpression(t *testing.T) {
	const expr = `^[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}$`
	validate := Match(expr)
	for _, s := range []string{"test@example.com", "user.name+alias@domain.co.uk"} {
		if err := validate(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	for _, s := range []string{"not-an-email", "test@example", ""} {
		err := validate(s)
		if detail := errors.Unwrap(err); !errors.Is(err, config.ErrValidation) || err.Error() != "must match pattern "+expr || detail == nil || detail.Error() != err.Error() {
			t.Errorf("%q: %v", s, err)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("an invalid expression made a validator")
		}
	}()
	Match(`(`)
}
