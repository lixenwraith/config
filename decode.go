package config

import (
	"errors"
	"fmt"
	"iter"
	"math"
	"net"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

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
	held := sourceTables{items: c.items, source: source}
	c.mutex.RUnlock()
	value, at, table := held.find(path, reflect.TypeOf(target))
	if table {
		return held.fill(at, target)
	}
	if value == nil {
		value = map[string]any{}
	}
	if reflect.TypeOf(value).Kind() != reflect.Map {
		return wrapError(ErrTypeMismatch, fmt.Errorf("path %q refers to non-map value", path))
	}
	return decodeConfig(value, target)
}

// decodeAt is decodeConfig of what navigateToPath finds at path in the tree of
// the effective values, without the tree
func (s *state) decodeAt(path string, target any) error {
	held := sourceTables{items: s.items}
	value, at, table := held.find(path, reflect.TypeOf(target))
	if table {
		return held.fill(at, target)
	}
	return decodeConfig(value, target)
}

// sourceTables reads the settings source holds, "" naming the effective values,
// as the nested tables their paths spell, without building them. Registered paths
// never overlap, so a path holds a value or lies above some, never both.
type sourceTables struct {
	items  map[string]configItem
	source Source
	above  map[string]bool // each path a held setting lies under, made when first asked
}

// nested is the tree of what source holds, "" naming the effective values
func (s *state) nested(source Source) map[string]any {
	return (&sourceTables{items: s.items, source: source}).tree("")
}

// below yields each held setting under at, "" for all, by its path from there
func (t *sourceTables) below(at string) iter.Seq2[string, any] {
	if at != "" {
		at += "."
	}
	return func(yield func(string, any) bool) {
		for path, item := range t.items {
			if value, held := sourceValue(item, t.source); held && strings.HasPrefix(path, at) {
				if !yield(path[len(at):], value) {
					return
				}
			}
		}
	}
}

// tree builds the table at as maps of the values held, not copies
func (t *sourceTables) tree(at string) map[string]any {
	tree := make(map[string]any)
	for path, value := range t.below(at) {
		setNestedValue(tree, path, value)
	}
	return tree
}

// copied builds the copy copyReflect makes at depth of the table at's tree
func (t *sourceTables) copied(at string, depth int) (map[string]any, error) {
	if err := tooDeep(depth); err != nil {
		return nil, err
	}
	tree := make(map[string]any)
	for path, value := range t.below(at) {
		if err := graft(tree, path, value, depth); err != nil {
			return nil, err
		}
	}
	return tree, nil
}

// graft sets value's copy at path in tree, a table copied at depth: each table
// on the way lies two levels down, its interface and itself
func graft(tree map[string]any, path string, value any, depth int) error {
	for {
		key, rest, more := strings.Cut(path, ".")
		if !more {
			held, err := elemCopy(value, depth)
			if err == nil {
				tree[key] = held
			}
			return err
		}
		next, ok := tree[key].(map[string]any)
		if !ok {
			next = make(map[string]any)
			tree[key] = next
		}
		tree, path, depth = next, rest, depth+2
	}
}

// sourceValue is what source holds for item, "" naming the effective value
func sourceValue(item configItem, source Source) (any, bool) {
	switch source {
	case "":
		return item.currentValue, true
	case SourceDefault:
		return item.defaultValue, true
	}
	return item.held(source)
}

// setNestedValue sets a dot-notation path in a nested map; registered paths
// never overlap, so no segment on the way holds a value
func setNestedValue(nested map[string]any, path string, value any) {
	for {
		segment, rest, more := strings.Cut(path, ".")
		if !more {
			nested[segment] = value
			return
		}
		next, ok := nested[segment].(map[string]any)
		if !ok {
			next = make(map[string]any)
			nested[segment] = next
		}
		nested, path = next, rest
	}
}

// find is what the tables hold at path, as navigateToPath finds it in their tree:
// a setting's value, or what its tables hold further down the path, else whether
// at, the path without its last dot, is a table. like is the type it would fill.
func (t *sourceTables) find(path string, like reflect.Type) (value any, at string, table bool) {
	if path == "" {
		return nil, "", true
	}
	at = strings.TrimSuffix(path, ".")
	for i := 0; i <= len(at); i++ {
		if i < len(at) && at[i] != '.' {
			continue
		}
		if item, registered := t.items[at[:i]]; registered {
			if value, _ = sourceValue(item, t.source); i < len(at) {
				value = followPath(value, at[i+1:])
			}
			return value, at, false
		}
	}
	return nil, at, t.under([]byte(at), like)
}

// under reports whether a held setting lies under at. A table that fills a
// struct mostly holds one of its fields, so those are asked before every path.
func (t *sourceTables) under(at []byte, like reflect.Type) bool {
	for like != nil && like.Kind() == reflect.Pointer {
		like = like.Elem()
	}
	if n := len(at); like != nil && like.Kind() == reflect.Struct {
		for _, f := range fieldsOf(like).list {
			at = append(append(at[:n], '.'), f.key...)
			if item, registered := t.items[string(at)]; registered {
				if _, held := sourceValue(item, t.source); held {
					return true
				}
			}
		}
		at = at[:n]
	}
	if t.above == nil {
		t.above = make(map[string]bool)
		for path, item := range t.items {
			if _, held := sourceValue(item, t.source); !held {
				continue
			}
			for i := strings.IndexByte(path, '.'); i >= 0 && i < len(path); i++ {
				if path[i] == '.' {
					t.above[path[:i]] = true
				}
			}
		}
	}
	return t.above[string(at)]
}

// fill decodes the table at into target, as decodeConfig does its tree
func (t *sourceTables) fill(at string, target any) error {
	dst, live, err := stageTarget(target)
	if err != nil {
		return err
	}
	var buf [128]byte
	return commitTarget(dst, live, t.decode(append(buf[:0], at...), dst, 0))
}

// decode fills dst from the table at as decodeValue does from its tree, which
// only a destination that is no struct needs built
func (t *sourceTables) decode(at []byte, dst reflect.Value, depth int) error {
	if depth > maxValueDepth {
		return fmt.Errorf("decode nesting exceeds %d", maxValueDepth)
	}
	if dst.Kind() == reflect.Pointer {
		next := reflect.New(dst.Type().Elem())
		if !dst.IsNil() {
			next.Elem().Set(dst.Elem())
		}
		if err := t.decode(at, next.Elem(), depth+1); err != nil {
			return err
		}
		dst.Set(next)
		return nil
	}
	if dst.Kind() == reflect.Interface {
		tree, err := t.copied(string(at), depth+1)
		if err != nil {
			return err
		}
		v := reflect.ValueOf(tree)
		if !v.Type().AssignableTo(dst.Type()) {
			return fmt.Errorf("cannot assign %s to %s", v.Type(), dst.Type())
		}
		dst.Set(v)
		return nil
	}
	if dst.Kind() == reflect.Map {
		if _, plain := dst.Interface().(map[string]any); plain {
			return t.decodePlain(string(at), dst, depth)
		}
	}
	if dst.Kind() != reflect.Struct || atomicType(dst.Type()) {
		return decodeValue(reflect.ValueOf(t.tree(string(at))), dst, depth, false)
	}
	fields := fieldsOf(dst.Type())
	n := len(at)
	for _, f := range fields.list {
		if strings.Contains(f.key, ".") {
			continue // a key of one table: no path's segment is it
		}
		if at = at[:n]; n > 0 {
			at = append(at, '.')
		}
		at = append(at, f.key...)
		var err error
		if item, registered := t.items[string(at)]; registered {
			value, held := sourceValue(item, t.source)
			if !held {
				continue
			}
			err = decodeValue(reflect.ValueOf(value), dst.Field(f.index), depth+1, false)
		} else if field := dst.Field(f.index); t.under(at, field.Type()) {
			err = t.decode(at, field, depth+1)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", toml.Key{f.key}, err)
		}
	}
	return fields.repeated()
}

// decodePlain fills dst, a map[string]any, from the table at: each setting held
// there as an entry decodes, and each table as an entry's copy holds it
func (t *sourceTables) decodePlain(at string, dst reflect.Value, depth int) error {
	next := make(map[string]any)
	var entry any
	slot := reflect.ValueOf(&entry).Elem()
	for path, value := range t.below(at) {
		key, rest, table := strings.Cut(path, ".")
		var err error
		switch {
		case depth+1 > maxValueDepth:
			err = fmt.Errorf("decode nesting exceeds %d", maxValueDepth)
		case !table:
			if err = decodeValue(reflect.ValueOf(value), slot, depth+1, false); err == nil {
				next[key] = entry
			}
		default:
			under, ok := next[key].(map[string]any)
			if !ok {
				under = make(map[string]any)
				next[key] = under
			}
			err = graft(under, rest, value, depth+2)
		}
		if err != nil {
			return &keyRefusal{key: key, err: err}
		}
	}
	dst.Set(reflect.ValueOf(next))
	return nil
}

// fieldTable is a struct type's fields that are settings, in order, up to the
// first whose key repeats one: a decode fills them, then refuses that key
type fieldTable struct {
	list   []tableField
	dup    string
	staged sync.Pool // zeroed values of the type by pointer, which a decode stages its target in
}

type tableField struct {
	key   string
	index int
}

func (s *fieldTable) repeated() error {
	if s.dup == "" {
		return nil
	}
	return fmt.Errorf("duplicate TOML field %q", s.dup)
}

var fieldTables sync.Map // reflect.Type to *fieldTable: a type's tags never change

func fieldsOf(t reflect.Type) *fieldTable {
	if s, ok := fieldTables.Load(t); ok {
		return s.(*fieldTable)
	}
	s, seen := &fieldTable{}, make(map[string]bool, t.NumField())
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		key := fieldKey(f)
		if key == "-" {
			continue
		}
		if seen[key] {
			s.dup = key
			break
		}
		seen[key] = true
		s.list = append(s.list, tableField{key: key, index: i})
	}
	held, _ := fieldTables.LoadOrStore(t, s)
	return held.(*fieldTable)
}

// decodeConfig stages writes and retains missing struct fields. It never mutates
// stored configuration or existing destination containers on a failed conversion.
func decodeConfig(data any, target any) error {
	dst, live, err := stageTarget(target)
	if err != nil {
		return err
	}
	return commitTarget(dst, live, decodeValue(reflect.ValueOf(data), dst, 0, false))
}

// decodeScalarConfig is decodeConfig where target points to a scalar, and reports
// whether it does. Nothing here keeps target, so the caller's variable is not
// moved to the heap: a typed read of a scalar allocates nothing.
func decodeScalarConfig(data any, target any) (bool, error) {
	rv := reflect.ValueOf(target)
	if rv.Kind() != reflect.Pointer || rv.IsNil() || !scalarKind(rv.Elem().Kind()) {
		return false, nil
	}
	dst := rv.Elem()
	src, depth, err := reach(reflect.ValueOf(data), 0)
	if err == nil {
		if !src.IsValid() {
			dst.SetZero()
			return true, nil
		}
		if err = decodeScalar(src, dst, depth, false); err == nil {
			return true, nil
		}
	}
	return true, wrapError(ErrDecode, err)
}

// stageTarget gives where a decode into target writes: a copy that commitTarget
// writes back as live when the target is filled in place, else the target's own
// value, which a failed decode leaves whole
func stageTarget(target any) (dst, live reflect.Value, err error) {
	rv := reflect.ValueOf(target)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return dst, live, wrapError(ErrTypeMismatch, fmt.Errorf("target must be non-nil pointer"))
	}
	switch dst = rv.Elem(); dst.Kind() {
	case reflect.Struct:
		live = dst
		if held := fieldsOf(dst.Type()).staged.Get(); held != nil {
			dst = reflect.ValueOf(held).Elem()
		} else {
			dst = reflect.New(dst.Type()).Elem()
		}
		dst.Set(live)
	case reflect.Slice, reflect.Array:
		live, dst = dst, reflect.New(dst.Type()).Elem()
		dst.Set(live)
	}
	return dst, live, nil
}

// commitTarget ends a staged decode: a refused one drops the copy, another
// writes it back and keeps a struct's, zeroed, for the type's next decode
func commitTarget(dst, live reflect.Value, err error) error {
	if err != nil {
		return wrapError(ErrDecode, err)
	}
	if live.IsValid() {
		if live.Set(dst); dst.Kind() == reflect.Struct {
			dst.SetZero()
			fieldsOf(dst.Type()).staged.Put(dst.Addr().Interface())
		}
	}
	return nil
}

// decodeInto converts data into dst. A strict decode takes a TOML document's value
// by its own type alone: no text as a number, true or false or a list, no number or
// true or false as text, and no fraction, nor any float, as a whole number.
func decodeInto(data any, dst reflect.Value, depth int, strict bool) error {
	return decodeValue(reflect.ValueOf(data), dst, depth, strict)
}

// decodeValue is decodeInto of the value src holds, the invalid one for nil. A
// struct, a slice and an array are filled in place, so a failure leaves one
// partly written: such a dst is a new value or a staged copy, the caller's to drop.
func decodeValue(src, dst reflect.Value, depth int, strict bool) error {
	src, depth, err := reach(src, depth)
	if err != nil {
		return err
	}
	if !src.IsValid() {
		dst.SetZero()
		return nil
	}
	if scalarKind(dst.Kind()) {
		return decodeScalar(src, dst, depth, strict)
	}
	dt := dst.Type()
	if dst.Kind() == reflect.Pointer {
		next := reflect.New(dt.Elem())
		if !dst.IsNil() {
			next.Elem().Set(dst.Elem())
		}
		if err := decodeValue(src, next.Elem(), depth+1, strict); err != nil {
			return err
		}
		dst.Set(next)
		return nil
	}
	// Native struct defaults can occur inside slices, arrays and map values.
	// They already have the destination type, but still need a checked deep copy.
	if (atomicType(dt) || dst.Kind() == reflect.Struct) && src.Type() == dt {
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
		switch dt {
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
		if strict && dst.Kind() != reflect.Interface {
			return takes(dt)
		}
		if dst.Kind() == reflect.Slice || dst.Kind() == reflect.Array {
			// One entry: files and maps have native arrays, and a pattern or
			// a DN may hold commas. Text sources split earlier (textList).
			src = reflect.ValueOf([]string{s})
		}
	}
	switch dst.Kind() {
	case reflect.Interface:
		v := src
		if held, plain := plainCopy(src.Interface(), depth+1); plain {
			v = reflect.ValueOf(held)
		} else if c, err := copyReflect(src, depth+1); err != nil {
			return err
		} else {
			v = c
		}
		if !v.Type().AssignableTo(dt) {
			return fmt.Errorf("cannot assign %s to %s", v.Type(), dt)
		}
		dst.Set(v)
	case reflect.Struct:
		if src.Kind() != reflect.Map || src.Type().Key().Kind() != reflect.String || atomicType(dt) {
			return takes(dt)
		}
		m, _ := normalizeMap(src.Interface())
		fields := fieldsOf(dt)
		for _, f := range fields.list {
			if v, ok := m[f.key]; ok {
				if err := decodeValue(reflect.ValueOf(v), dst.Field(f.index), depth+1, strict); err != nil {
					return fmt.Errorf("%s: %w", toml.Key{f.key}, err)
				}
			}
		}
		return fields.repeated()
	case reflect.Map:
		if dt.Key().Kind() != reflect.String {
			return fmt.Errorf("map keys must be strings")
		}
		if src.Kind() != reflect.Map || src.Type().Key().Kind() != reflect.String {
			return takes(dt)
		}
		next := reflect.MakeMapWithSize(dt, src.Len())
		// One key and one element for every entry, which SetMapIndex copies
		k, v := reflect.New(dt.Key()).Elem(), reflect.New(dt.Elem()).Elem()
		for key, value := range entries(src) {
			v.SetZero()
			if err := decodeValue(value, v, depth+1, strict); err != nil {
				return &keyRefusal{key: key, err: err}
			}
			k.SetString(key)
			next.SetMapIndex(k, v)
		}
		dst.Set(next)
	case reflect.Slice, reflect.Array:
		if src.Kind() != reflect.Slice && src.Kind() != reflect.Array {
			return takes(dt)
		}
		n := src.Len()
		switch {
		case dst.Kind() == reflect.Array:
			if dst.Len() != n {
				return fmt.Errorf("array length %d does not match %d", n, dst.Len())
			}
			dst.SetZero()
		case n == 0:
			dst.Set(reflect.MakeSlice(dt, 0, 0))
		default:
			// In place, of exactly n: dst is the caller's to drop, and MakeSlice allocates its header too
			dst.SetZero()
			dst.Grow(n)
			dst.SetLen(n)
			dst.SetCap(n)
		}
		for i := range n {
			elem := src.Index(i)
			if elem.Kind() == reflect.Interface {
				elem = elem.Elem() // the value it holds, at no depth of its own
			}
			if err := decodeValue(elem, dst.Index(i), depth+1, strict); err != nil {
				return fmt.Errorf("index %d: %w", i, err)
			}
		}
	default:
		return takes(dt)
	}
	return nil
}

// entries yields the keys and values of m, a map with string keys: a value an
// interface holds as what it holds, and one of a typed map through one scratch
// value, good until the next
func entries(m reflect.Value) iter.Seq2[string, reflect.Value] {
	return func(yield func(string, reflect.Value) bool) {
		if plain, ok := m.Interface().(map[string]any); ok {
			for key, value := range plain {
				if !yield(key, reflect.ValueOf(value)) {
					return
				}
			}
			return
		}
		key, value := reflect.New(m.Type().Key()).Elem(), reflect.New(m.Type().Elem()).Elem()
		for it := m.MapRange(); it.Next(); {
			key.SetIterKey(it)
			value.SetIterValue(it)
			held := value
			if held.Kind() == reflect.Interface {
				held = held.Elem()
			}
			if !yield(key.String(), held) {
				return
			}
		}
	}
}

// reach checks depth and follows src through the pointers and interfaces it lies
// behind, a level each, to the value they hold, the invalid one for nil
func reach(src reflect.Value, depth int) (reflect.Value, int, error) {
	if depth > maxValueDepth {
		return src, depth, fmt.Errorf("decode nesting exceeds %d", maxValueDepth)
	}
	for src.Kind() == reflect.Pointer || src.Kind() == reflect.Interface {
		if src = src.Elem(); !src.IsValid() {
			break
		}
		if depth++; depth > maxValueDepth {
			return src, depth, fmt.Errorf("cyclic pointer input")
		}
	}
	return src, depth, nil
}

// decodeScalar is decodeValue for a dst of a scalar kind and a src that reach
// gave. It hands dst to nothing that keeps it, so a caller's variable stays its own.
func decodeScalar(src, dst reflect.Value, depth int, strict bool) error {
	dt := dst.Type()
	if src.Kind() == reflect.String {
		s := src.String()
		if len(s) > MaxValueSize {
			return ErrValueSize
		}
		if dt == durationType {
			v, err := time.ParseDuration(s)
			if err != nil {
				return errDuration
			}
			dst.SetInt(int64(v))
			return nil
		}
		if strict && dst.Kind() != reflect.String {
			return takes(dt)
		}
		switch dst.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			v, err := strconv.ParseInt(s, 10, dt.Bits())
			if err != nil {
				return takes(dt)
			}
			dst.SetInt(v)
			return nil
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			v, err := strconv.ParseUint(s, 10, dt.Bits())
			if err != nil {
				return takes(dt)
			}
			dst.SetUint(v)
			return nil
		case reflect.Float32, reflect.Float64:
			v, err := strconv.ParseFloat(s, dt.Bits())
			if err != nil {
				return takes(dt)
			}
			if math.IsNaN(v) || math.IsInf(v, 0) {
				// "NaN" and "Inf" parse: their refusal keeps the words of toml's decoder
				return fmt.Errorf("cannot convert %T to float", v)
			}
			dst.SetFloat(v)
			return nil
		case reflect.Bool:
			v, err := strconv.ParseBool(s)
			if err != nil {
				return takes(dt)
			}
			dst.SetBool(v)
			return nil
		}
	}
	// A bare number would be nanoseconds, which nobody writing 30 means
	if dt == durationType && src.Type() != durationType {
		return errDuration
	}
	switch dst.Kind() {
	case reflect.String:
		if strict && src.Kind() != reflect.String {
			return takes(dt)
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
			return takes(dt)
		}
	case reflect.Bool:
		if src.Kind() != reflect.Bool {
			return takes(dt)
		}
		dst.SetBool(src.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		i, ok := wholeOf(src, strict)
		if !ok || dst.OverflowInt(i) {
			return takes(dt)
		}
		dst.SetInt(i)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		u, ok := countOf(src, strict)
		if !ok || dst.OverflowUint(u) {
			return takes(dt)
		}
		dst.SetUint(u)
	default:
		f, ok := numberOf(src, dt.Bits())
		if !ok || dst.OverflowFloat(f) {
			return takes(dt)
		}
		dst.SetFloat(f)
	}
	return nil
}

// wholeOf, countOf and numberOf convert a number as toml's decoder does, which words a
// refusal with the value: none loses a digit, a sign or a fraction, and a strict
// one takes no float as a whole number. A bound a float rounds up to is exclusive.
func wholeOf(src reflect.Value, strict bool) (int64, bool) {
	switch src.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return src.Int(), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		u := src.Uint()
		return int64(u), u <= math.MaxInt64
	case reflect.Float32, reflect.Float64:
		f := src.Float()
		if strict || math.IsNaN(f) || f < -0x1p63 || f >= 0x1p63 || math.Trunc(f) != f {
			return 0, false
		}
		return int64(f), true
	}
	return 0, false
}

func countOf(src reflect.Value, strict bool) (uint64, bool) {
	switch src.Kind() {
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return src.Uint(), true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		i := src.Int()
		return uint64(i), i >= 0
	case reflect.Float32, reflect.Float64:
		f := src.Float()
		if strict || math.IsNaN(f) || f < 0 || f >= 0x1p64 || math.Trunc(f) != f {
			return 0, false
		}
		return uint64(f), true
	}
	return 0, false
}

func numberOf(src reflect.Value, bits int) (float64, bool) {
	var f float64
	switch src.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		i := src.Int()
		if f = float64(i); bits == 32 {
			f = float64(float32(f))
		}
		if f >= 0x1p63 || f < -0x1p63 || int64(f) != i {
			return 0, false
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		u := src.Uint()
		if f = float64(u); bits == 32 {
			f = float64(float32(f))
		}
		if f >= 0x1p64 || uint64(f) != u {
			return 0, false
		}
	case reflect.Float32, reflect.Float64:
		f = src.Float()
	default:
		return 0, false
	}
	return f, !math.IsNaN(f) && !math.IsInf(f, 0)
}

// plainCopy is the copy copyReflect makes of value at depth where value is plain,
// a scalar or a list or table of plain values as a document holds them, and
// false where it is not or copyReflect refuses it. A scalar is its own copy:
// nothing writes it.
func plainCopy(value any, depth int) (any, bool) {
	if depth > maxValueDepth {
		return nil, false
	}
	switch v := value.(type) {
	case string:
		return value, len(v) <= MaxValueSize && utf8.ValidString(v)
	case bool, int64, int:
		return value, true
	case float64:
		return value, !math.IsNaN(v) && !math.IsInf(v, 0)
	case []any:
		if v == nil {
			return value, true
		}
		out := make([]any, len(v))
		for i, e := range v {
			var ok bool
			if out[i], ok = plainElem(e, depth); !ok {
				return nil, false
			}
		}
		return out, true
	case map[string]any:
		if v == nil {
			return value, true
		}
		out := make(map[string]any, len(v))
		for k, e := range v {
			held, ok := plainElem(e, depth)
			if !ok || !utf8.ValidString(k) {
				return nil, false
			}
			out[k] = held
		}
		return out, true
	case []map[string]any: // a document's list of tables
		if v == nil {
			return value, true
		}
		out := make([]map[string]any, len(v))
		for i, m := range v {
			held, ok := plainCopy(m, depth+1)
			if !ok {
				return nil, false
			}
			out[i] = held.(map[string]any)
		}
		return out, true
	}
	switch v := reflect.ValueOf(value); v.Kind() {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return value, true
	case reflect.Float32, reflect.Float64:
		return value, !math.IsNaN(v.Float()) && !math.IsInf(v.Float(), 0)
	case reflect.String:
		return value, v.Len() <= MaxValueSize && utf8.ValidString(v.String())
	}
	return nil, false
}

// plainElem is plainCopy of e, held by a list or a table copied at depth: the
// interface that holds it lies one level down, and what it holds one more
func plainElem(e any, depth int) (any, bool) {
	if e == nil {
		return nil, depth+1 <= maxValueDepth
	}
	return plainCopy(e, depth+2)
}

// elemCopy is the copy copyReflect makes of e, held by a table copied at depth
func elemCopy(e any, depth int) (any, error) {
	if held, plain := plainElem(e, depth); plain {
		return held, nil
	}
	if e == nil {
		return nil, tooDeep(depth + 1)
	}
	v, err := copyReflect(reflect.ValueOf(e), depth+2)
	if err != nil {
		return nil, err
	}
	return v.Interface(), nil
}

// tooDeep is copyReflect's refusal of a value at depth, nil within the limit
func tooDeep(depth int) error {
	if depth <= maxValueDepth {
		return nil
	}
	_, err := copyReflect(reflect.ValueOf(false), depth)
	return err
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
	var what string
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
	default:
		what = "a " + t.String()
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
		parts = make([]any, 0, strings.Count(s, ",")+1)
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
	return followPath(nested, strings.TrimSuffix(path, "."))
}

// followPath follows path's keys down the tables value holds, to nil where a key is
// missing or what holds it is no table
func followPath(value any, path string) any {
	for more := true; more; {
		var key string
		key, path, more = strings.Cut(path, ".")
		m, err := normalizeMap(value)
		if err != nil {
			return nil
		}
		value = m[key]
	}
	return value
}
