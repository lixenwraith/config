package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/lixenwraith/toml"
)

func (c *Config) unmarshal(source Source, target any, basePath ...string) error {
	if len(basePath) > 1 {
		return wrapError(ErrInvalidPath, fmt.Errorf("expected at most one basePath"))
	}
	path := ""
	if len(basePath) == 1 {
		path = strings.TrimSuffix(basePath[0], ".")
	}
	c.mutex.RLock()
	nested := c.nested(source)
	c.mutex.RUnlock()
	section := navigateToPath(nested, path)
	if section == nil {
		section = map[string]any{}
	}
	if reflect.TypeOf(section).Kind() != reflect.Map {
		return wrapError(ErrTypeMismatch, fmt.Errorf("path %q refers to non-map value", path))
	}
	return decodeConfig(section, target)
}

// nested is the tree of what source holds, "" naming the effective values
func (s *state) nested(source Source) map[string]any {
	nested := make(map[string]any)
	for path, item := range s.items {
		if value, ok := sourceValue(item, source); ok {
			setNestedValue(nested, path, value)
		}
	}
	return nested
}

// sourceValue is what source holds for item, "" naming the effective value
func sourceValue(item configItem, source Source) (any, bool) {
	switch source {
	case "":
		return item.currentValue, true
	case SourceDefault:
		return item.defaultValue, true
	}
	value, ok := item.values[source]
	return value, ok
}

// setNestedValue sets a dot-notation path in a nested map; registered paths
// never overlap, so no segment on the way holds a value
func setNestedValue(nested map[string]any, path string, value any) {
	segments := strings.Split(path, ".")
	current := nested
	for _, segment := range segments[:len(segments)-1] {
		next, ok := current[segment].(map[string]any)
		if !ok {
			next = make(map[string]any)
			current[segment] = next
		}
		current = next
	}
	current[segments[len(segments)-1]] = value
}

// decodeConfig stages writes and retains missing struct fields. It never mutates
// stored configuration or existing destination containers on a failed conversion.
func decodeConfig(data any, target any) error {
	rv := reflect.ValueOf(target)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return wrapError(ErrTypeMismatch, fmt.Errorf("target must be non-nil pointer"))
	}
	next := reflect.New(rv.Elem().Type()).Elem()
	next.Set(rv.Elem())
	if err := decodeInto(data, next, 0, false); err != nil {
		return wrapError(ErrDecode, err)
	}
	rv.Elem().Set(next)
	return nil
}

// decodeInto converts data into dst. A strict decode takes a TOML document's value
// by its own type alone: no text as a number, true or false or a list, no number or
// true or false as text, and no fraction, nor any float, as a whole number.
func decodeInto(data any, dst reflect.Value, depth int, strict bool) error {
	if depth > maxValueDepth {
		return fmt.Errorf("decode nesting exceeds %d", maxValueDepth)
	}
	if data == nil {
		dst.SetZero()
		return nil
	}
	src := reflect.ValueOf(data)
	for src.Kind() == reflect.Pointer || src.Kind() == reflect.Interface {
		if src.IsNil() {
			dst.SetZero()
			return nil
		}
		src = src.Elem()
		depth++
		if depth > maxValueDepth {
			return fmt.Errorf("cyclic pointer input")
		}
	}
	data = src.Interface()
	if dst.Kind() == reflect.Pointer {
		next := reflect.New(dst.Type().Elem())
		if !dst.IsNil() {
			next.Elem().Set(dst.Elem())
		}
		if err := decodeInto(data, next.Elem(), depth+1, strict); err != nil {
			return err
		}
		dst.Set(next)
		return nil
	}
	// Native struct defaults can occur inside slices, arrays and map values.
	// They already have the destination type, but still need a checked deep copy.
	if (atomicType(dst.Type()) || dst.Kind() == reflect.Struct) && src.Type() == dst.Type() {
		v, err := copyReflect(src, depth+1)
		if err != nil {
			return err
		}
		dst.Set(v)
		return nil
	}
	if src.Kind() == reflect.String {
		s := src.String()
		if len(s) > MaxValueSize {
			return ErrValueSize
		}
		switch dst.Type() {
		case durationType:
			v, err := time.ParseDuration(s)
			if err != nil {
				return errDuration
			}
			dst.SetInt(int64(v))
			return nil
		case timeType:
			v, err := time.Parse(time.RFC3339Nano, s)
			if err == nil {
				_, err = v.MarshalText() // the parser takes a 24-hour offset; RFC 3339 has none
			}
			if err != nil {
				return errTime
			}
			dst.Set(reflect.ValueOf(v))
			return nil
		case ipType:
			if len(s) > MaxIPv6Length {
				return fmt.Errorf("invalid IP length: %d", len(s))
			}
			v := net.ParseIP(s)
			if v == nil {
				return errIP
			}
			dst.Set(reflect.ValueOf(v))
			return nil
		case ipNetType:
			if len(s) > MaxCIDRLength {
				return fmt.Errorf("invalid CIDR length: %d", len(s))
			}
			_, v, err := net.ParseCIDR(s)
			if err != nil {
				return errCIDR
			}
			dst.Set(reflect.ValueOf(*v))
			return nil
		case urlType:
			if len(s) > MaxURLLength {
				return fmt.Errorf("URL too long: %d bytes", len(s))
			}
			v, err := url.Parse(s)
			if err == nil {
				// An escape of bytes that are no UTF-8 parses, and no snapshot holds it
				_, err = copyReflect(reflect.ValueOf(*v), 0)
			}
			if err != nil {
				return errURL
			}
			dst.Set(reflect.ValueOf(*v))
			return nil
		}
		if strict && dst.Kind() != reflect.String && dst.Kind() != reflect.Interface {
			return takes(dst.Type())
		}
		switch dst.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			v, err := strconv.ParseInt(s, 10, dst.Type().Bits())
			if err != nil {
				return takes(dst.Type())
			}
			dst.SetInt(v)
			return nil
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			v, err := strconv.ParseUint(s, 10, dst.Type().Bits())
			if err != nil {
				return takes(dst.Type())
			}
			dst.SetUint(v)
			return nil
		case reflect.Float32, reflect.Float64:
			v, err := strconv.ParseFloat(s, dst.Type().Bits())
			if err != nil {
				return takes(dst.Type())
			}
			return toml.Decode(v, dst.Addr().Interface())
		case reflect.Bool:
			v, err := strconv.ParseBool(s)
			if err != nil {
				return takes(dst.Type())
			}
			dst.SetBool(v)
			return nil
		case reflect.Slice, reflect.Array:
			// One entry: files and maps have native arrays, and a pattern or
			// a DN may hold commas. Text sources split earlier (textList).
			parts := []string{s}
			data, src = parts, reflect.ValueOf(parts)
		}
	}
	// A bare number would be nanoseconds, which nobody writing 30 means
	if dst.Type() == durationType && src.Type() != durationType {
		return errDuration
	}
	switch dst.Kind() {
	case reflect.Interface:
		v, err := copyReflect(src, depth+1)
		if err != nil {
			return err
		}
		if !v.Type().AssignableTo(dst.Type()) {
			return fmt.Errorf("cannot assign %s to %s", v.Type(), dst.Type())
		}
		dst.Set(v)
	case reflect.Struct:
		m, err := normalizeMap(data)
		if err != nil || atomicType(dst.Type()) {
			return takes(dst.Type())
		}
		seen := make(map[string]bool)
		for i := 0; i < dst.NumField(); i++ {
			f := dst.Type().Field(i)
			if !f.IsExported() {
				continue
			}
			key := fieldKey(f)
			if key == "-" {
				continue
			}
			if seen[key] {
				return fmt.Errorf("duplicate TOML field %q", key)
			}
			seen[key] = true
			if v, ok := m[key]; ok {
				if err := decodeInto(v, dst.Field(i), depth+1, strict); err != nil {
					return fmt.Errorf("%s: %w", toml.Key{key}, err)
				}
			}
		}
	case reflect.Map:
		if dst.Type().Key().Kind() != reflect.String {
			return fmt.Errorf("map keys must be strings")
		}
		m, err := normalizeMap(data)
		if err != nil {
			return takes(dst.Type())
		}
		next := reflect.MakeMapWithSize(dst.Type(), len(m))
		for key, value := range m {
			v := reflect.New(dst.Type().Elem()).Elem()
			if err := decodeInto(value, v, depth+1, strict); err != nil {
				return &keyRefusal{key: key, err: err}
			}
			next.SetMapIndex(reflect.ValueOf(key).Convert(dst.Type().Key()), v)
		}
		dst.Set(next)
	case reflect.Slice, reflect.Array:
		if src.Kind() != reflect.Slice && src.Kind() != reflect.Array {
			return takes(dst.Type())
		}
		var next reflect.Value
		if dst.Kind() == reflect.Array {
			if dst.Len() != src.Len() {
				return fmt.Errorf("array length %d does not match %d", src.Len(), dst.Len())
			}
			next = reflect.New(dst.Type()).Elem()
		} else {
			next = reflect.MakeSlice(dst.Type(), src.Len(), src.Len())
		}
		for i := 0; i < src.Len(); i++ {
			if err := decodeInto(src.Index(i).Interface(), next.Index(i), depth+1, strict); err != nil {
				return fmt.Errorf("index %d: %w", i, err)
			}
		}
		dst.Set(next)
	case reflect.String:
		if strict && src.Kind() != reflect.String {
			return takes(dst.Type())
		}
		switch src.Kind() {
		case reflect.String:
			dst.SetString(src.String())
		case reflect.Bool:
			dst.SetString(strconv.FormatBool(src.Bool()))
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			dst.SetString(strconv.FormatInt(src.Int(), 10))
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			dst.SetString(strconv.FormatUint(src.Uint(), 10))
		case reflect.Float32, reflect.Float64:
			if _, err := copyReflect(src, depth+1); err != nil {
				return err
			}
			dst.SetString(strconv.FormatFloat(src.Float(), 'g', -1, src.Type().Bits()))
		default:
			return takes(dst.Type())
		}
	case reflect.Bool:
		if src.Kind() != reflect.Bool {
			return takes(dst.Type())
		}
		dst.SetBool(src.Bool())
	default:
		// toml words an overflow with the number, which a refusal never echoes
		if strict && (dst.CanInt() || dst.CanUint()) && src.CanFloat() || toml.Decode(data, dst.Addr().Interface()) != nil {
			return takes(dst.Type())
		}
	}
	return nil
}

// keyRefusal is a map's refusal of the value at key, which its text spells as a
// file would, control runes escaped
type keyRefusal struct {
	key string
	err error
}

func (e *keyRefusal) Error() string { return toml.Key{e.key}.String() + ": " + e.err.Error() }
func (e *keyRefusal) Unwrap() error { return e.err }

var (
	errDuration = errors.New("invalid duration: want a number and a unit, as 30s")
	errTime     = errors.New("invalid time: want RFC 3339")
	errIP       = errors.New("invalid IP address")
	errCIDR     = errors.New("invalid CIDR")
	errURL      = errors.New("invalid URL")
)

// takes refuses a value t cannot hold by what t takes, never by the value, which
// may be a secret misplaced into a numeric field, nor by a Go type
func takes(t reflect.Type) error {
	switch t {
	case durationType:
		return errDuration
	case timeType:
		return errTime
	case ipType:
		return errIP
	case ipNetType:
		return errCIDR
	case urlType:
		return errURL
	}
	what := "a " + t.String()
	switch t.Kind() {
	case reflect.Bool:
		what = "true or false"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if what = "a whole number"; t.Bits() < 64 {
			what += fmt.Sprintf(" from %d to %d", -int64(1)<<(t.Bits()-1), int64(1)<<(t.Bits()-1)-1)
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		if what = "a whole number, 0 or more"; t.Bits() < 64 {
			what = fmt.Sprintf("a whole number from 0 to %d", uint64(1)<<t.Bits()-1)
		}
	case reflect.Float32, reflect.Float64:
		what = "a number"
	case reflect.String:
		what = "text"
	case reflect.Slice, reflect.Array:
		what = "a list"
	case reflect.Struct, reflect.Map:
		what = "a table"
	}
	return errors.New("takes " + what)
}

// textList splits a string for a list path at commas: environment and
// command-line values are text, where a comma is the only list syntax
func textList(defaultValue, value any) any {
	s, ok := value.(string)
	t := reflect.TypeOf(defaultValue)
	if !ok || t == nil || t == ipType || t.Kind() != reflect.Slice && t.Kind() != reflect.Array {
		return value
	}
	parts := []any{}
	if s != "" {
		for p := range strings.SplitSeq(s, ",") {
			parts = append(parts, p)
		}
	}
	return parts
}

func fieldKey(f reflect.StructField) string {
	key, _, _ := strings.Cut(f.Tag.Get("toml"), ",")
	if key == "" {
		key = f.Name
	}
	return key
}

func normalizeMap(data any) (map[string]any, error) {
	if data == nil {
		return map[string]any{}, nil
	}
	if m, ok := data.(map[string]any); ok {
		return m, nil
	}
	v := reflect.ValueOf(data)
	if v.Kind() != reflect.Map || v.Type().Key().Kind() != reflect.String {
		return nil, fmt.Errorf("expected string-keyed map, got %T", data)
	}
	m := make(map[string]any, v.Len())
	it := v.MapRange()
	for it.Next() {
		m[it.Key().String()] = it.Value().Interface()
	}
	return m, nil
}

func navigateToPath(nested map[string]any, path string) any {
	if path == "" {
		return nested
	}
	var current any = nested
	for _, key := range strings.Split(strings.TrimSuffix(path, "."), ".") {
		m, err := normalizeMap(current)
		if err != nil {
			return nil
		}
		current = m[key]
	}
	return current
}
