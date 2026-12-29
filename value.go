package config

import (
	"fmt"
	"maps"
	"math"
	"reflect"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const maxValueDepth = 128

var (
	timeType     = reflect.TypeFor[time.Time]()
	durationType = reflect.TypeFor[time.Duration]()
)

// urlNamed reports net/url's struct type of that name, URL or Userinfo. It is
// told by name and read by its own methods: config imports no net/url, so a
// program with no URL in its settings links none.
func urlNamed(t reflect.Type, name string) bool {
	return t.Kind() == reflect.Struct && t.PkgPath() == "net/url" && t.Name() == name
}

func atomicType(t reflect.Type) bool {
	kind := t.Kind()
	for kind == reflect.Pointer {
		t = t.Elem()
		kind = t.Kind()
	}
	switch kind {
	case reflect.Slice:
		return netNamed(t, "IP")
	case reflect.Struct:
		if t == timeType {
			return true
		}
		pkg := t.PkgPath() // read once: every struct a decode fills is asked
		return pkg == "net/url" && t.Name() == "URL" || pkg == "net" && t.Name() == "IPNet"
	}
	return false
}

// scalarKind reports a kind whose values never change, so one is its own copy
func scalarKind(k reflect.Kind) bool {
	return k >= reflect.Bool && k <= reflect.Uint64 || k == reflect.Float32 || k == reflect.Float64 || k == reflect.String
}

// shape is a struct type as config reads it, made once per type: a type's
// tags never change
type shape struct {
	fields   []shapeField   // the exported fields a document names, in declaration order
	byKey    map[string]int // past a few fields, the first field of each key
	distinct int            // the fields before the first whose key repeats one: what a decode fills
	dup      string         // that key, which a decode then refuses
	bare     bool           // no exported field: a table of no setting
	private  bool           // fields, and none exported: state no copy could carry
	whole    bool           // every field is a setting, down through the structs it holds by value: a copy starts as one block
	network  bool           // net's IPNet, whose address and mask a copy judges together
	staged   sync.Pool      // zeroed values of the type by pointer, which a decode stages its target in
}

// shapeField is a struct field that is a setting, or a table of them
type shapeField struct {
	index    int
	name     string // as Go names it
	key      string // as a document names it
	env      string
	required bool
	single   bool // tagged so: one value is the list of that one
	overlay  bool // tagged so: a table laid over its default
	valid    bool // key is a path's segment
	inert    bool // a bool or an integer: nothing to judge, nothing to detach
	handed   bool // a value converted for the field may be set in it: a list, a table or a pointer, nil until then, that a decode replaces whole
	typ      reflect.Type
	table    reflect.Type // the struct whose fields are paths under key, nil for a value
}

var shapes sync.Map // reflect.Type to *shape

func shapeOf(t reflect.Type) *shape {
	if s, ok := shapes.Load(t); ok {
		return s.(*shape)
	}
	s := &shape{bare: true, whole: true, distinct: -1, network: netNamed(t, "IPNet")}
	if t.NumField() > 8 {
		s.byKey = make(map[string]int, t.NumField())
	}
	for i := range t.NumField() {
		f := t.Field(i)
		key := fieldKey(f)
		s.bare = s.bare && !f.IsExported()
		if !f.IsExported() || key == "-" {
			s.whole = false
			continue
		}
		if s.field(key) != nil {
			if s.distinct < 0 {
				s.distinct, s.dup = len(s.fields), key
			}
		} else if s.byKey != nil {
			s.byKey[key] = len(s.fields)
		}
		x := shapeField{index: i, name: f.Name, key: key, env: f.Tag.Get("env"), required: f.Tag.Get("required") == "true", typ: f.Type}
		x.single, x.overlay = f.Tag.Get("single") == "true", f.Tag.Get("overlay") == "true"
		x.valid, x.inert = isValidKeySegment(key), f.Type.Kind() >= reflect.Bool && f.Type.Kind() <= reflect.Uint64
		s.whole = s.whole && wholeType(f.Type)
		// A struct is a table of paths, unless its type is one atomic value
		if inner := f.Type; !atomicType(inner) {
			if inner.Kind() == reflect.Pointer {
				inner = inner.Elem()
			}
			if inner.Kind() == reflect.Struct {
				x.table = inner
			}
		}
		switch f.Type.Kind() {
		case reflect.Slice, reflect.Map, reflect.Pointer:
			x.handed = x.table == nil && !merges(f.Type)
		}
		s.fields = append(s.fields, x)
	}
	if s.distinct < 0 {
		s.distinct = len(s.fields)
	}
	s.private = s.bare && t.NumField() != 0
	actual, _ := shapes.LoadOrStore(t, s)
	return actual.(*shape)
}

// field is the first field named key, nil for none
func (s *shape) field(key string) *shapeField {
	if s.byKey != nil {
		if i, ok := s.byKey[key]; ok {
			return &s.fields[i]
		}
		return nil
	}
	for i := range s.fields {
		if s.fields[i].key == key {
			return &s.fields[i]
		}
	}
	return nil
}

// repeated refuses a struct two of whose fields share a key, once the fields
// before the second are filled
func (s *shape) repeated() error {
	if s.dup == "" {
		return nil
	}
	return fmt.Errorf("duplicate TOML field %q", s.dup)
}

// keyType is the type of the value t, a struct or a map, takes at key, nil when
// it takes none there
func keyType(t reflect.Type, key string) reflect.Type {
	if t.Kind() == reflect.Map {
		return t.Elem()
	}
	if f := shapeOf(t).field(key); f != nil {
		return f.typ
	}
	return nil
}

func fieldKey(f reflect.StructField) string {
	key, _, _ := strings.Cut(f.Tag.Get("toml"), ",")
	if key == "" {
		key = f.Name
	}
	return key
}

// wholeType reports a type whose values hold, by value, no field that is no setting
func wholeType(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Array:
		return wholeType(t.Elem())
	case reflect.Struct:
		return t == timeType || urlNamed(t, "Userinfo") || shapeOf(t).whole
	}
	return true
}

// copyValue validates the supported value graph and detaches mutable containers.
// The depth bound rejects cycles without retaining a global identity cache. Its
// error is the bare reason.
func copyValue(v any) (any, error) {
	return detach(v, 0, true)
}

// detach is copyValue of a value at depth, or its judgment alone when copies is
// false. A document's own containers and the plain lists and maps of text go as
// what they are, the rest by reflection.
func detach(v any, depth int, copies bool) (any, error) {
	if v == nil {
		return nil, nil
	}
	if depth > maxValueDepth {
		return nil, errNesting()
	}
	switch x := v.(type) {
	case bool, int, int64:
		return v, nil
	case string:
		if err := textValue(x); err != nil {
			return nil, err
		}
		return v, nil
	case []any:
		return boxed(copyAnys(x, depth, copies))
	case map[string]any:
		return boxed(copyTable(x, depth, copies))
	case []map[string]any:
		return boxed(copyTables(x, depth, copies))
	case []string:
		return boxed(copyStrings(x, depth, copies))
	case map[string]string:
		return boxed(copyTexts(x, depth, copies))
	}
	if !copies {
		return nil, copyInto(reflect.Value{}, reflect.ValueOf(v), depth)
	}
	out, err := copyReflect(reflect.ValueOf(v), depth)
	if err != nil {
		return nil, err
	}
	return out.Interface(), nil
}

// nativeType reports the containers detach copies as what they are
func nativeType(t reflect.Type) bool {
	switch t {
	case reflect.TypeFor[[]any](), reflect.TypeFor[map[string]any](), reflect.TypeFor[[]map[string]any](),
		reflect.TypeFor[[]string](), reflect.TypeFor[map[string]string]():
		return true
	}
	return false
}

func boxed[T any](out T, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	return out, nil
}

// copyAnys counts depth as the reflective walk does: an element lies two levels
// under its list, the interface and then its value, and a table's value likewise
func copyAnys(list []any, depth int, copies bool) (out []any, err error) {
	if len(list) > 0 && depth+1 > maxValueDepth {
		return nil, errNesting()
	}
	if copies && list != nil {
		out = make([]any, len(list))
	}
	for i, element := range list {
		if element, err = detach(element, depth+2, copies); err != nil {
			return nil, err
		}
		if copies {
			out[i] = element
		}
	}
	return out, nil
}

func copyTable(table map[string]any, depth int, copies bool) (out map[string]any, err error) {
	if copies && table != nil {
		out = make(map[string]any, len(table))
	}
	for key, value := range table {
		if !utf8.ValidString(key) {
			return nil, errMapKey()
		}
		if depth+1 > maxValueDepth {
			return nil, errNesting()
		}
		if value, err = detach(value, depth+2, copies); err != nil {
			return nil, err
		}
		if copies {
			out[key] = value
		}
	}
	return out, nil
}

func copyTables(list []map[string]any, depth int, copies bool) (out []map[string]any, err error) {
	if len(list) > 0 && depth+1 > maxValueDepth {
		return nil, errNesting()
	}
	if copies && list != nil {
		out = make([]map[string]any, len(list))
	}
	for i, table := range list {
		if table, err = copyTable(table, depth+1, copies); err != nil {
			return nil, err
		}
		if copies {
			out[i] = table
		}
	}
	return out, nil
}

func copyStrings(list []string, depth int, copies bool) ([]string, error) {
	if len(list) > 0 && depth+1 > maxValueDepth {
		return nil, errNesting()
	}
	for _, s := range list {
		if err := textValue(s); err != nil {
			return nil, err
		}
	}
	if !copies || list == nil {
		return nil, nil
	}
	out := make([]string, len(list))
	copy(out, list)
	return out, nil
}

func copyTexts(texts map[string]string, depth int, copies bool) (map[string]string, error) {
	for key, s := range texts {
		if !utf8.ValidString(key) {
			return nil, errMapKey()
		}
		if depth+1 > maxValueDepth {
			return nil, errNesting()
		}
		if err := textValue(s); err != nil {
			return nil, err
		}
	}
	if !copies {
		return nil, nil
	}
	return maps.Clone(texts), nil
}

func errNesting() error {
	return fmt.Errorf("value nesting exceeds %d (possible cycle)", maxValueDepth)
}

func errMapKey() error { return fmt.Errorf("invalid UTF-8 map key") }

func textValue(s string) error {
	if len(s) > MaxValueSize {
		return ErrValueSize
	}
	if !utf8.ValidString(s) {
		return fmt.Errorf("invalid UTF-8 string")
	}
	return nil
}

// scalarValue refuses the scalars no setting holds: text too long or not UTF-8,
// a float that is no number
func scalarValue(v reflect.Value) error {
	switch v.Kind() {
	case reflect.String:
		return textValue(v.String())
	case reflect.Float32, reflect.Float64:
		if f := v.Float(); math.IsNaN(f) || math.IsInf(f, 0) {
			return fmt.Errorf("non-finite float")
		}
	}
	return nil
}

// copyReflect is copyValue of a reflected value: a scalar is returned as it is
func copyReflect(v reflect.Value, depth int) (reflect.Value, error) {
	if depth > maxValueDepth {
		return reflect.Value{}, errNesting()
	}
	if scalarKind(v.Kind()) {
		if err := scalarValue(v); err != nil {
			return reflect.Value{}, err
		}
		return v, nil
	}
	if nativeType(v.Type()) {
		out, err := detach(v.Interface(), depth, true)
		if err != nil {
			return reflect.Value{}, err
		}
		return reflect.ValueOf(out), nil
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Slice:
		if v.IsNil() {
			return v, nil
		}
		if v.Kind() == reflect.Pointer {
			out := reflect.New(v.Type().Elem())
			if err := copyInto(out.Elem(), v.Elem(), depth+1); err != nil {
				return reflect.Value{}, err
			}
			return out, nil
		}
	}
	out := reflect.New(v.Type()).Elem()
	if err := copyInto(out, v, depth); err != nil {
		return reflect.Value{}, err
	}
	return out, nil
}

// copyNative is copyInto of a container detach copies, read and written in place
// where it has an address: no header is boxed
func copyNative(dst, v reflect.Value, depth int) (err error) {
	copies := dst.IsValid()
	if !v.CanAddr() {
		out, err := detach(v.Interface(), depth, copies)
		if err == nil && copies {
			dst.Set(reflect.ValueOf(out))
		}
		return err
	}
	var to any
	if copies {
		to = dst.Addr().Interface()
	}
	switch in := v.Addr().Interface().(type) {
	case *[]any:
		var out []any
		if out, err = copyAnys(*in, depth, copies); copies && err == nil {
			*to.(*[]any) = out
		}
	case *map[string]any:
		var out map[string]any
		if out, err = copyTable(*in, depth, copies); copies && err == nil {
			*to.(*map[string]any) = out
		}
	case *[]map[string]any:
		var out []map[string]any
		if out, err = copyTables(*in, depth, copies); copies && err == nil {
			*to.(*[]map[string]any) = out
		}
	case *[]string:
		var out []string
		if out, err = copyStrings(*in, depth, copies); copies && err == nil {
			*to.(*[]string) = out
		}
	case *map[string]string:
		var out map[string]string
		if out, err = copyTexts(*in, depth, copies); copies && err == nil {
			*to.(*map[string]string) = out
		}
	}
	return err
}

// copyInto copies v into dst, an addressable zero value of its type; with no dst
// it only judges v, as the copy would
func copyInto(dst, v reflect.Value, depth int) error {
	if depth > maxValueDepth {
		return errNesting()
	}
	t, kind, copies := v.Type(), v.Kind(), dst.IsValid()
	if scalarKind(kind) {
		if err := scalarValue(v); err != nil {
			return err
		}
		if copies {
			dst.Set(v)
		}
		return nil
	}
	if nativeType(t) {
		return copyNative(dst, v, depth)
	}
	switch {
	case t == timeType:
		if _, err := v.Interface().(time.Time).MarshalText(); err != nil {
			return err
		}
	case kind == reflect.Slice && netNamed(t, "IP"):
		if !ipValue(v.Bytes()) {
			return fmt.Errorf("invalid IP value")
		}
	}
	switch kind {
	case reflect.Interface:
		if v.IsNil() {
			return nil
		}
		if !copies {
			return copyInto(dst, v.Elem(), depth+1)
		}
		elem, err := copyReflect(v.Elem(), depth+1)
		if err != nil {
			return err
		}
		dst.Set(elem)
	case reflect.Pointer:
		if v.IsNil() {
			return nil
		}
		if !copies {
			return copyInto(dst, v.Elem(), depth+1)
		}
		elem := reflect.New(t.Elem())
		if err := copyInto(elem.Elem(), v.Elem(), depth+1); err != nil {
			return err
		}
		dst.Set(elem)
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			return fmt.Errorf("map keys must be strings")
		}
		if v.IsNil() {
			return nil
		}
		// One key, value and copy for every entry: an iterator's own allocate each
		key, value := reflect.New(t.Key()).Elem(), reflect.New(t.Elem()).Elem()
		var out, elem reflect.Value
		if copies {
			out, elem = reflect.MakeMapWithSize(t, v.Len()), reflect.New(t.Elem()).Elem()
		}
		for it := v.MapRange(); it.Next(); {
			key.SetIterKey(it)
			if !utf8.ValidString(key.String()) {
				return errMapKey()
			}
			value.SetIterValue(it)
			if copies {
				elem.SetZero()
			}
			if err := copyInto(elem, value, depth+1); err != nil {
				return err
			}
			if copies {
				out.SetMapIndex(key, elem)
			}
		}
		if copies {
			dst.Set(out)
		}
	case reflect.Slice:
		if v.IsNil() {
			return nil
		}
		out := dst
		if copies {
			out = reflect.MakeSlice(t, v.Len(), v.Len())
		}
		if err := copyList(out, v, depth); err != nil {
			return err
		}
		if copies {
			dst.Set(out)
		}
	case reflect.Array:
		return copyList(dst, v, depth)
	case reflect.Struct:
		var s *shape
		if t != timeType {
			s = shapeOf(t)
		}
		// A time and net/url's Userinfo hold private state that never changes
		if s == nil || s.private && urlNamed(t, "Userinfo") {
			if copies {
				dst.Set(v)
			}
			return nil
		}
		if s.private {
			return fmt.Errorf("unsupported private state in %s", t)
		}
		if s.network && !netValue(v.Field(0).Bytes(), v.Field(1).Bytes()) {
			return fmt.Errorf("invalid CIDR value")
		}
		if len(s.fields) > 0 && depth+1 > maxValueDepth {
			return errNesting() // as its first field would, were it not skipped
		}
		if copies && s.whole {
			dst.Set(v)
		}
		for i := range s.fields {
			f := &s.fields[i]
			if f.inert && (s.whole || !copies) {
				continue
			}
			var to reflect.Value
			if copies {
				to = dst.Field(f.index)
			}
			if err := copyInto(to, v.Field(f.index), depth+1); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unsupported value type %s", t)
	}
	return nil
}

// copyList copies the elements of v, a slice or an array, into dst, which has
// its length; scalars go as one block once each is judged
func copyList(dst, v reflect.Value, depth int) error {
	n, copies := v.Len(), dst.IsValid()
	if kind := v.Type().Elem().Kind(); scalarKind(kind) {
		if n > 0 && depth+1 > maxValueDepth {
			return errNesting()
		}
		if kind == reflect.String || kind == reflect.Float32 || kind == reflect.Float64 {
			for i := range n {
				if err := scalarValue(v.Index(i)); err != nil {
					return err
				}
			}
		}
		if copies && v.Kind() == reflect.Array {
			dst.Set(v)
		} else if copies {
			reflect.Copy(dst, v)
		}
		return nil
	}
	for i := range n {
		var to reflect.Value
		if copies {
			to = dst.Index(i)
		}
		if err := copyInto(to, v.Index(i), depth+1); err != nil {
			return err
		}
	}
	return nil
}

// cloneOwned is used only on values already accepted by copyValue, and on a
// table laid over of such values
func cloneOwned(v any) any {
	if v == nil || scalarKind(reflect.TypeOf(v).Kind()) {
		return v
	}
	return cloneHeld(v)
}

// cloneHeld is cloneOwned of what is no scalar
func cloneHeld(v any) any {
	out, err := copyValue(v)
	if err != nil {
		// A table laid over holds a typed table's value one level deeper than accepted
		if table, laid := v.(map[string]any); laid {
			out := make(map[string]any, len(table))
			for key, value := range table {
				out[key] = cloneOwned(value)
			}
			return out
		}
		panic("config: invalid internal value: " + err.Error())
	}
	return out
}
