// Package address is config's validators of IP addresses, a package of its own
// so that a program that validates none links no net.
package address

import (
	"errors"
	"net"
	"strconv"

	"github.com/lixenwraith/config"
)

// Unspecified addresses, which the validators take as they take no address
const (
	IPv4Any = "0.0.0.0"
	IPv6Any = "::"
)

// IP takes an IP address of either family
func IP(s string) error {
	if s == "" || s == IPv4Any || s == IPv6Any {
		return nil
	}
	if net.ParseIP(s) == nil {
		return refuse("invalid IP address: ", s)
	}
	return nil
}

// IPv4 takes an IPv4 address, one written as IPv6 too
func IPv4(s string) error {
	if s == "" || s == IPv4Any {
		return nil
	}
	ip := net.ParseIP(s)
	if ip == nil || ip.To4() == nil {
		return refuse("invalid IPv4 address: ", s)
	}
	return nil
}

// IPv6 takes an IPv6 address that is no IPv4 one
func IPv6(s string) error {
	if s == "" || s == IPv6Any {
		return nil
	}
	ip := net.ParseIP(s)
	if ip == nil {
		return refuse("invalid IPv6 address: ", s)
	}
	if ip.To4() != nil {
		return refuse("invalid IPv6 address (is an IPv4 address): ", s)
	}
	return nil
}

// refusal is an error as config's own validators make one: it matches
// config.ErrValidation over its detail, which quotes the text it echoes
type refusal struct{ detail error }

func refuse(what, s string) error { return &refusal{errors.New(what + strconv.Quote(s))} }

func (e *refusal) Error() string        { return e.detail.Error() }
func (e *refusal) Unwrap() error        { return e.detail }
func (e *refusal) Is(target error) bool { return target == config.ErrValidation }
