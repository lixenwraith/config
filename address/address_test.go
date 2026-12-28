package address

import (
	"errors"
	"testing"

	"github.com/lixenwraith/config"
)

// Each validator takes its family, the empty text and its unspecified address;
// a refusal matches ErrValidation over its detail and quotes the text it echoes
func TestValidatorsTakeTheirFamily(t *testing.T) {
	for _, tc := range []struct {
		name     string
		validate func(string) error
		valid    []string
		invalid  map[string]string
	}{
		{"IP", IP, []string{"192.168.1.1", "2001:0db8:85a3:0000:0000:8a2e:0370:7334", "", "0.0.0.0", "::"}, map[string]string{
			"not-an-ip":     `invalid IP address: "not-an-ip"`,
			"192.168.1.256": `invalid IP address: "192.168.1.256"`,
			"\x1b[2J":       `invalid IP address: "\x1b[2J"`,
		}},
		{"IPv4", IPv4, []string{"192.168.1.1", "", "0.0.0.0", "::ffff:10.0.0.1"}, map[string]string{
			"::1":       `invalid IPv4 address: "::1"`,
			"::":        `invalid IPv4 address: "::"`,
			"not-an-ip": `invalid IPv4 address: "not-an-ip"`,
		}},
		{"IPv6", IPv6, []string{"2001:db8::1", "", "::"}, map[string]string{
			"127.0.0.1": `invalid IPv6 address (is an IPv4 address): "127.0.0.1"`,
			"0.0.0.0":   `invalid IPv6 address (is an IPv4 address): "0.0.0.0"`,
			"not-an-ip": `invalid IPv6 address: "not-an-ip"`,
		}},
	} {
		for _, s := range tc.valid {
			if err := tc.validate(s); err != nil {
				t.Errorf("%s(%q) = %v", tc.name, s, err)
			}
		}
		for s, text := range tc.invalid {
			err := tc.validate(s)
			if detail := errors.Unwrap(err); !errors.Is(err, config.ErrValidation) || err.Error() != text || detail == nil || detail.Error() != text {
				t.Errorf("%s(%q) = %v, want %s", tc.name, s, err, text)
			}
		}
	}
}
