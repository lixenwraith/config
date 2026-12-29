package config

import (
	"encoding"
	"errors"
	"fmt"
	"iter"
	"math"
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
	held := sourceTables{items: c.items, tables: c.tables, marks: c.marks, source: source}
	c.mutex.RUnlock()
	return held.scan(path, target)
}

// scan decodes what the tables hold under path into target, as Scan does
func (t *sourceTables) scan(path string, target any) error {
	value, at, table := t.find(path)
	if table {
		return t.fill(at, target)
	}
	if value == nil {
		value = map[string]any{}
	}
	if reflect.TypeOf(value).Kind() != reflect.Map {
		return wrapError(ErrTypeMismatch, fmt.Errorf("path %q refers to non-map value", path))
	}
	return decodeConfig(value, target)
}

// decodeAt decodes the effective values under path into target, as a Scan does
func (s *state) decodeAt(path string, target any) error {
	held := sourceTables{items: s.items, tables: s.tables, marks: s.marks}
	return held.decodeAt(path, target)
}

func (t *sourceTables) decodeAt(path string, target any) error {
	value, at, table := t.find(path)
	if table {
		return t.fill(at, target)
	}
	return decodeConfig(value, target)
}

// asTables is the candidate's effective values as tables, for a struct filled of
// them, with the values the file's admission converted for such a struct: the
// last takes those themselves, one before it a copy of each
func (n *candidate) asTables() sourceTables {
	held := sourceTables{items: n.items, tables: n.tables, marks: n.marks}
	if n.structs > 0 {
		n.structs--
	}
	if n.judged != nil {
		held.judged, held.copies = *n.judged, n.structs > 0
		if held.order, held.ranked = n.ranked(); !held.copies {
			n.judged = nil
		}
	}
	return held
}

// sourceTables reads the settings source holds, "" naming the effective values,
// as the nested tables their paths spell, without building them. Registered paths
// never overlap, so a path holds a value or lies above some, never both.
type sourceTables struct {
	items  map[string]configItem
	tables map[string]bool // every table a path lies in
	marks  map[string]mark // a path marked single is read as oneList gives its value
	source Source
	above  map[string]bool // each table a setting the source holds lies in, made when first asked
	judged reflect.Value   // for the struct decode fills, one whose fields not nil are the file's values of their paths, converted (place)
	copies bool            // another struct takes those after this one, which takes a copy of each
	few    bool            // judged or marks: what few fills have, asked once a field
	order  [len(slots)]int // with judged, the slots in precedence order
	ranked int             // and how many of them rank
}

// below yields each held setting under at, "" for all, by its path from there
func (t *sourceTables) below(at string) iter.Seq2[string, any] {
	if at != "" {
		at += "."
	}
	return func(yield func(string, any) bool) {
		for path, item := range t.items {
			if value, held := sourceValue(item, t.source); held && strings.HasPrefix(path, at) {
				if single(t.marks, path) {
					value = oneList(t.items[path].defaultValue, value)
				}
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

// find is what the tables hold at path: a setting's value, or what its tables
// hold further down the path, else whether at, the path without its last dot, is
// a table
func (t *sourceTables) find(path string) (value any, at string, table bool) {
	if path == "" {
		return nil, "", true
	}
	at = strings.TrimSuffix(path, ".")
	for i := 0; i <= len(at); i++ {
		if i < len(at) && at[i] != '.' {
			continue
		}
		if item, registered := t.items[at[:i]]; registered {
			if value, _ = sourceValue(item, t.source); single(t.marks, item.path) {
				value = oneList(item.defaultValue, value)
			}
			if i < len(at) {
				value = followPath(value, at[i+1:])
			}
			return value, at, false
		}
	}
	return nil, at, t.under([]byte(at))
}

// under reports whether a setting the source holds lies under at: every path
// holds an effective value and a default
func (t *sourceTables) under(at []byte) bool {
	if t.source == "" || t.source == SourceDefault || !t.tables[string(at)] {
		return t.tables[string(at)]
	}
	if t.above == nil {
		t.above = make(map[string]bool)
		for path, item := range t.items {
			if _, held := item.held(t.source); !held {
				continue
			}
			for i := strings.LastIndexByte(path, '.'); i >= 0 && !t.above[path[:i]]; i = strings.LastIndexByte(path[:i], '.') {
				t.above[path[:i]] = true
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
	if t.judged.IsValid() && t.judged.Type() != dst.Type() {
		t.judged = reflect.Value{}
	}
	from := t.judged
	t.few = from.IsValid() || len(t.marks) > 0
	var buf [128]byte
	err = t.decode(append(buf[:0], at...), dst, 0)
	if err == nil && from.IsValid() && !t.copies {
		release(from) // what it held is the target's now
	}
	return commitTarget(dst, live, err)
}

// decode fills dst from the table at as decodeValue does from its tree, which
// only a destination that is no struct needs built. Where judged is a struct of
// dst's type, it holds the file's values converted for its fields, which takes sets.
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
	fields := shapeOf(dst.Type())
	n := len(at)
	for i := range fields.distinct {
		f := &fields.fields[i]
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
			if t.few {
				if t.judged.IsValid() && f.handed && t.takes(at, dst.Field(f.index), t.judged.Field(f.index)) {
					continue
				}
				// Looked up again: an item kept past the call above is copied for every field
				if len(t.marks) > 0 && t.marks[string(at)].single {
					value = oneList(t.items[string(at)].defaultValue, value)
				}
			}
			err = decodeValue(reflect.ValueOf(value), dst.Field(f.index), depth+1, false)
		} else if t.under(at) {
			if t.few && t.judged.IsValid() {
				err = t.decodeUnder(at, dst.Field(f.index), depth+1, f)
			} else {
				err = t.decode(at, dst.Field(f.index), depth+1)
			}
		}
		if err != nil {
			return &inside{step{key: f.key}, err}
		}
	}
	return fields.repeated()
}

// decodeUnder is decode of the table at the field f, judged being for the time
// its struct for that table, where it holds one by value there, else none
func (t *sourceTables) decodeUnder(at []byte, dst reflect.Value, depth int, f *shapeField) error {
	from := t.judged
	if t.judged = (reflect.Value{}); f.typ.Kind() == reflect.Struct {
		t.judged = from.Field(f.index)
	}
	err := t.decode(at, dst, depth)
	t.judged = from
	return err
}

// takes sets field to judged, the value the file's admission converted for the
// path at, or to its copy, and reports that it did: a nil one is no value
// converted, and the path's value is the file's only where the file supplies it
func (t *sourceTables) takes(at []byte, field, judged reflect.Value) bool {
	if judged.IsNil() || !t.fileSupplies(t.items[string(at)].values) {
		return false
	}
	if !t.copies {
		field.Set(judged)
		return true
	}
	field.SetZero()
	return copyInto(field, judged, 0) == nil
}

// fileSupplies reports that the file source ranks and none before it holds one
// of values, a path's
func (t *sourceTables) fileSupplies(values *[len(slots)]any) bool {
	for _, slot := range t.order[:t.ranked] {
		if slots[slot] == SourceFile {
			return true
		}
		if values != nil && values[slot] != nil {
			return false
		}
	}
	return false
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
			return &inside{step{key: key}, err}
		}
	}
	dst.Set(reflect.ValueOf(next))
	return nil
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
		live, dst = dst, zeroed(dst.Type())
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
			release(dst)
		}
	}
	return nil
}

// zeroed is a zero struct of type t to work in, one its type keeps if it has one
func zeroed(t reflect.Type) reflect.Value {
	if held := shapeOf(t).staged.Get(); held != nil {
		return reflect.ValueOf(held).Elem()
	}
	return reflect.New(t).Elem()
}

// release zeroes v, a struct zeroed gave, and keeps it for the type's next use
func release(v reflect.Value) {
	v.SetZero()
	shapeOf(v.Type()).staged.Put(v.Addr().Interface())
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
	if src.Type() == dt && (dst.Kind() == reflect.Struct || atomicType(dt)) {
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
		}
		switch {
		case dst.Kind() == reflect.Slice && netNamed(dt, "IP"):
			if len(s) > MaxIPv6Length {
				return fmt.Errorf("invalid IP length: %d", len(s))
			}
			ip, _, ok := parseIP(s)
			if !ok {
				return errIP
			}
			dst.SetBytes(ip[:])
			return nil
		case dst.Kind() == reflect.Struct && netNamed(dt, "IPNet"):
			if len(s) > MaxCIDRLength {
				return fmt.Errorf("invalid CIDR length: %d", len(s))
			}
			ip, mask, ok := parseCIDR(s)
			if !ok {
				return errCIDR
			}
			dst.Field(0).SetBytes(ip)
			dst.Field(1).SetBytes(mask)
			return nil
		}
		if urlNamed(dt, "URL") {
			if len(s) > MaxURLLength {
				return fmt.Errorf("URL too long: %d bytes", len(s))
			}
			v := reflect.New(dt)
			err := v.Interface().(encoding.BinaryUnmarshaler).UnmarshalBinary([]byte(s)) // url.Parse
			if err == nil {
				// An escape of bytes that are no UTF-8 parses, and no snapshot holds it
				_, err = copyReflect(v.Elem(), 0)
			}
			if err != nil {
				return errURL
			}
			dst.Set(v.Elem())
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
		v, err := copyReflect(src, depth+1)
		if err != nil {
			return err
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
		fields := shapeOf(dt)
		for i := range fields.distinct {
			f := &fields.fields[i]
			if v, ok := m[f.key]; ok {
				if err := decodeValue(reflect.ValueOf(v), dst.Field(f.index), depth+1, strict); err != nil {
					return &inside{step{key: f.key}, err}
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
				return &inside{step{key: key}, err}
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
				return &inside{step{nth: i + 1}, err}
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

// elemCopy is the copy copyReflect makes of e, held by a table copied at depth:
// the interface that holds it lies one level down, and what it holds one more
func elemCopy(e any, depth int) (any, error) {
	if e == nil {
		return nil, tooDeep(depth + 1)
	}
	return detach(e, depth+2, true)
}

// tooDeep is copyReflect's refusal of a value at depth, nil within the limit
func tooDeep(depth int) error {
	if depth > maxValueDepth {
		return errNesting()
	}
	return nil
}

// inside is a refusal of the value at a key of a table, a struct's field too,
// or at an index of a list: the place goes up as elements, which a KeyError
// spells into its Key. A read words them itself: the key as a file would spell
// it, control runes escaped, and a list's element as index n.
type inside struct {
	step
	err error
}

func (e *inside) Error() string {
	if e.nth > 0 {
		return "index " + strconv.Itoa(e.nth-1) + ": " + e.err.Error()
	}
	return toml.Key{e.key}.String() + ": " + e.err.Error()
}
func (e *inside) Unwrap() error { return e.err }

// after is the key s leads to from name, the key above it, none at the top, as
// a document writes it: a list's element by its index
func (s step) after(name string) string {
	switch {
	case s.nth > 0:
		return name + "[" + strconv.Itoa(s.nth-1) + "]"
	case name == "":
		return toml.Key{s.key}.String()
	}
	return name + "." + toml.Key{s.key}.String()
}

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
	}
	switch {
	case netNamed(t, "IP"):
		return errIP
	case netNamed(t, "IPNet"):
		return errCIDR
	case urlNamed(t, "URL"):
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

// merges reports a type whose decode keeps what its destination held: behind
// pointers, a struct that is no single value is filled field by field
func merges(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.Kind() == reflect.Struct && !atomicType(t)
}

// listType reports a type that takes a list: an IP address takes text
func listType(t reflect.Type) bool {
	return (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) && !netNamed(t, "IP")
}

// tableType reports a map with string keys, which takes a table
func tableType(t reflect.Type) bool {
	return t.Kind() == reflect.Map && t.Key().Kind() == reflect.String
}

// takesList reports a type a path marked single may have: a list, or a table of lists
func takesList(t reflect.Type) bool {
	return listType(t) || tableType(t) && listType(t.Elem())
}

// lone reports a value a list holds as one element: no list, table or struct of
// its own, the single-value time and network types apart
func lone(v reflect.Value) bool {
	if v, _, _ = reach(v, 0); !v.IsValid() {
		return false
	}
	switch v.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map, reflect.Struct:
		return atomicType(v.Type())
	}
	return true
}

// oneList is value as a path marked single takes it, by its default's type: one
// value where that takes a list is the list of that one, at the path or at a
// key of a table of lists. What a decode refuses stays, for the decode to word.
func oneList(defaultValue, value any) any {
	t := reflect.TypeOf(defaultValue)
	if t == nil || !takesList(t) {
		return value
	}
	if listType(t) {
		if lone(reflect.ValueOf(value)) {
			return []any{value}
		}
		return value
	}
	table, _, _ := reach(reflect.ValueOf(value), 0)
	if !table.IsValid() || !tableType(table.Type()) {
		return value
	}
	var out map[string]any // made at the first key that holds one value
	for key, held := range entries(table) {
		if !lone(held) {
			continue
		}
		if out == nil {
			out = make(map[string]any, table.Len())
			lay(out, value)
		}
		out[key] = []any{held.Interface()}
	}
	if out == nil {
		return value
	}
	return out
}

// unlisted is err, the refusal of what oneList made of value for a path of type
// t, less the index of a list the source did not write: one value is refused
// where it stands, at the path or at its key of a table of lists
func unlisted(err error, t reflect.Type, value any) error {
	at, ok := err.(*inside)
	if !ok {
		return err
	}
	if listType(t) {
		if at.nth == 1 && lone(reflect.ValueOf(value)) {
			return at.err
		}
		return err
	}
	table, _, _ := reach(reflect.ValueOf(value), 0)
	if element, ok := at.err.(*inside); ok && at.nth == 0 && element.nth == 1 && table.IsValid() && tableType(table.Type()) {
		for key, held := range entries(table) {
			if key == at.key && lone(held) {
				return &inside{at.step, element.err}
			}
		}
	}
	return err
}

// listed is raw, the effective value GetTyped read at path, as its decode of
// what is no scalar takes it: at a path marked single, one value as the list of
// that one. Only a Config with such a path asks its marks again, under the
// lock: the scalar read before stays as it was, and another Config loads a flag.
func (c *Config) listed(path string, raw any) any {
	if !c.marked.Load() {
		return raw
	}
	c.mutex.RLock()
	items, marks := c.items, c.marks
	c.mutex.RUnlock()
	if single(marks, path) {
		return oneList(items[path].defaultValue, raw)
	}
	return raw
}

// textList splits a string for a list path at commas: environment and
// command-line values are text, where a comma is the only list syntax
func textList(defaultValue, value any) any {
	s, ok := value.(string)
	t := reflect.TypeOf(defaultValue)
	if !ok || t == nil || t.Kind() != reflect.Slice && t.Kind() != reflect.Array || netNamed(t, "IP") {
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
