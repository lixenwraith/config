package config

import (
	"fmt"
	"math"
	"net"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

// Port validates TCP/UDP port range
func Port(p int64) error {
	if p < MinPortNumber || p > MaxPortNumber {
		return wrapError(ErrValidation, fmt.Errorf("must be 1-65535, got %d", p))
	}
	return nil
}

// Positive validates positive numbers
func Positive[T ~int64 | ~float64](n T) error {
	if n <= 0 || math.IsNaN(float64(n)) || math.IsInf(float64(n), 0) {
		return wrapError(ErrValidation, fmt.Errorf("must be positive, got %v", n))
	}
	return nil
}

// NonNegative validates non-negative numbers
func NonNegative[T ~int64 | ~float64](n T) error {
	if n < 0 || math.IsNaN(float64(n)) || math.IsInf(float64(n), 0) {
		return wrapError(ErrValidation, fmt.Errorf("must be non-negative, got %v", n))
	}
	return nil
}

// IPAddress validates IP address format
func IPAddress(s string) error {
	if s == "" || s == IPv4Any || s == IPv6Any {
		return nil // Allow common defaults
	}
	if net.ParseIP(s) == nil {
		return wrapError(ErrValidation, fmt.Errorf("invalid IP address: %q", s))
	}
	return nil
}

// IPv4Address validates IPv4 address format
func IPv4Address(s string) error {
	if s == "" || s == IPv4Any {
		return nil // Allow common defaults
	}
	ip := net.ParseIP(s)
	if ip == nil || ip.To4() == nil {
		return wrapError(ErrValidation, fmt.Errorf("invalid IPv4 address: %q", s))
	}
	return nil
}

// IPv6Address validates IPv6 address format
func IPv6Address(s string) error {
	if s == "" || s == IPv6Any {
		return nil // Allow common defaults
	}
	ip := net.ParseIP(s)
	if ip == nil {
		return wrapError(ErrValidation, fmt.Errorf("invalid IPv6 address: %q", s))
	}
	// Valid net.ParseIP with nil ip.To4 indicates IPv6
	if ip.To4() != nil {
		return wrapError(ErrValidation, fmt.Errorf("invalid IPv6 address (is an IPv4 address): %q", s))
	}
	return nil
}

// URLPath validates URL path format
func URLPath(s string) error {
	if s != "" && !strings.HasPrefix(s, "/") {
		return wrapError(ErrValidation, fmt.Errorf("must start with /: %q", s))
	}
	return nil
}

// OneOf creates a validator for allowed values; its error quotes strings, so
// one echoed from a source shows its control runes escaped
func OneOf[T comparable](allowed ...T) func(T) error {
	format := "must be one of %v, got %v"
	if reflect.TypeFor[T]().Kind() == reflect.String {
		format = "must be one of %q, got %q"
	}
	return func(val T) error {
		if slices.Contains(allowed, val) {
			return nil
		}
		return wrapError(ErrValidation, fmt.Errorf(format, allowed, val))
	}
}

// Range creates a min/max validator
func Range[T ~int64 | ~float64](min, max T) func(T) error {
	return func(val T) error {
		if min > max || math.IsNaN(float64(min)) || math.IsNaN(float64(max)) || math.IsNaN(float64(val)) || math.IsInf(float64(val), 0) || val < min || val > max {
			return wrapError(ErrValidation, fmt.Errorf("must be %v-%v, got %v", min, max, val))
		}
		return nil
	}
}

// Pattern creates a regex validator
func Pattern(pattern string) func(string) error {
	re := regexp.MustCompile(pattern)
	return func(s string) error {
		if !re.MatchString(s) {
			return wrapError(ErrValidation, fmt.Errorf("must match pattern %s", pattern))
		}
		return nil
	}
}

// NonEmpty validates non-empty strings
func NonEmpty(s string) error {
	if strings.TrimSpace(s) == "" {
		return wrapError(ErrValidation, fmt.Errorf("must not be empty"))
	}
	return nil
}
