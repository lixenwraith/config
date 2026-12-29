package config

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// Register makes a dot-separated path known, each segment a TOML bare key; the
// default's type is the type every later value of the path must convert to
func (c *Config) Register(path string, defaultValue any) error {
	return c.register(path, defaultValue, nil)
}

// RegisterWithEnv registers a path the environment source reads from envVar, in
// place of the name the transform gives it
func (c *Config) RegisterWithEnv(path string, defaultValue any, envVar string) error {
	return c.register(path, defaultValue, func(m *mark) { m.env = envVar })
}

// RegisterRequired registers a path that Validate, Build and every change after
// Build require a source to set. Register it before Build: after it the
// registration is itself such a change, and no source holds the path yet.
func (c *Config) RegisterRequired(path string, defaultValue any) error {
	return c.register(path, defaultValue, func(m *mark) { m.required = true })
}

// SetSingle marks paths, each of a type that takes a list (a slice, an array, or
// a map of them), as taking one value for the list of that one, in a file as in
// a Set: a source keeps the value as written and a typed read gives the list.
// The field tag `single:"true"` marks a struct's path so. All are marked or none.
func (c *Config) SetSingle(paths ...string) error {
	return c.setMark(paths, takesList, "takes no list", func(m *mark) { m.single = true })
}

// SetOverlay marks paths, each a map with string keys, as tables whose effective
// value is the default's keys with each source's laid over them, the lowest in
// precedence first, a key's value whole: no source takes a key away. The field
// tag `overlay:"true"` marks a struct's path so. All are marked or none.
func (c *Config) SetOverlay(paths ...string) error {
	return c.setMark(paths, tableType, "takes no table", func(m *mark) { m.overlay = true })
}

// Unmark takes both marks off each of paths, SetSingle's and SetOverlay's or
// their tags', in one publication: a path that had none stays as it is. A value
// a source holds must be one its load takes at the path not marked, the file's
// by its TOML type: one value held for a list is refused, at its path, and
// then no mark is taken off.
func (c *Config) Unmark(paths ...string) error {
	return c.publish(func(next *candidate) error {
		for _, path := range paths {
			item, registered := next.items[path]
			if !registered {
				return wrapError(ErrPathNotRegistered, fmt.Errorf("path %q is not registered", path))
			}
			m := next.marks[path]
			m.single, m.overlay = false, false
			next.mark(path, m) // first: a held value is judged as the path is marked now
			for _, source := range slots {
				if value, held := item.held(source); held {
					if _, err := next.typedValue(item, value, source == SourceFile); err != nil {
						return refused(path, err)
					}
				}
			}
			item.currentValue = next.effective(item)
			next.items[path] = item
		}
		return nil
	})
}

// Marked reports path's marks: that one value is its list (SetSingle, the tag
// single) and that its table is laid over its default (SetOverlay, the tag
// overlay); neither for a path that is not registered
func (c *Config) Marked(path string) (single, overlay bool) {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	m := c.marks[path]
	return m.single, m.overlay
}

// setMark marks each of paths in one publication, refusing one that is not
// registered and one whose type fits refuses, in why's words
func (c *Config) setMark(paths []string, fits func(reflect.Type) bool, why string, set func(*mark)) error {
	return c.publish(func(next *candidate) error {
		for _, path := range paths {
			item, registered := next.items[path]
			if !registered {
				return wrapError(ErrPathNotRegistered, fmt.Errorf("path %q is not registered", path))
			}
			if t := reflect.TypeOf(item.defaultValue); t == nil || !fits(t) {
				return wrapError(ErrTypeMismatch, fmt.Errorf("path %q %s", path, why))
			}
			m := next.marks[path]
			set(&m)
			next.mark(path, m)
			item.currentValue = next.effective(item)
			next.items[path] = item
		}
		return nil
	})
}

// register admits path's default, then lets set mark the path, in one publication
func (c *Config) register(path string, defaultValue any, set func(*mark)) error {
	owned, err := admitDefault(path, defaultValue)
	if err != nil {
		return err
	}
	return c.publish(func(next *candidate) error { return next.register(path, owned, set) })
}

// admitDefault checks path and detaches its default from the caller
func admitDefault(path string, defaultValue any) (any, error) {
	if err := validatePath(path); err != nil {
		return nil, err
	}
	owned, err := copyValue(defaultValue)
	if err != nil {
		return nil, refused(path, err)
	}
	return owned, nil
}

func validatePath(path string) error {
	if path == "" {
		return wrapError(ErrInvalidPath, fmt.Errorf("path cannot be empty"))
	}
	if strings.Count(path, ".") >= maxValueDepth {
		return wrapError(ErrInvalidPath, fmt.Errorf("path nesting exceeds %d", maxValueDepth))
	}
	for part, rest, more := "", path, true; more; {
		if part, rest, more = strings.Cut(rest, "."); !isValidKeySegment(part) {
			return wrapError(ErrInvalidPath, fmt.Errorf("invalid path segment %q", part))
		}
	}
	return nil
}

// isValidKeySegment accepts a TOML bare key (A-Za-z0-9_-) that is not a
// decimal number, which toml refuses as a key
func isValidKeySegment(s string) bool {
	dashes, digits := 0, 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= '0' && c <= '9':
			digits++
		case c == '-' && dashes == i:
			dashes++
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_', c == '-':
		default:
			return false
		}
	}
	return len(s) > 0 && (digits == 0 || dashes+digits < len(s))
}

// holder is the registered path that holds path, one of the tables it lies in,
// "" for none
func (n *candidate) holder(path string) string {
	for i := 0; i < len(path) && len(n.items) > 0; i++ {
		if path[i] == '.' {
			if _, registered := n.items[path[:i]]; registered {
				return path[:i]
			}
		}
	}
	return ""
}

// overlap refuses path where a registered one holds it, holder, or lies under
// it: of several under it, it names the first in path order
func (n *candidate) overlap(path, holder string) error {
	if holder == "" && n.tables[path] {
		for existing := range n.items {
			if below(existing, path) && (holder == "" || existing < holder) {
				holder = existing
			}
		}
	}
	if holder == "" {
		return nil
	}
	return wrapError(ErrInvalidPath, fmt.Errorf("overlapping registration %q and %q", path, holder))
}

// below reports that path lies under table
func below(path, table string) bool {
	return len(path) > len(table) && path[len(table)] == '.' && path[:len(table)] == table
}

// enter adds the tables path lies in to the candidate's set, made its own first
func (n *candidate) enter(path string) {
	// A table in the set has the tables it lies in there too
	for i := strings.LastIndexByte(path, '.'); i >= 0 && !n.tables[path[:i]]; i = strings.LastIndexByte(path[:i], '.') {
		if !n.ownTables {
			if n.tables, n.ownTables = maps.Clone(n.tables), true; n.tables == nil {
				n.tables = make(map[string]bool)
			}
		}
		n.tables[path[:i]] = true
	}
}

// mark gives path the mark m, none for the zero one, in a map of the candidate's own
func (n *candidate) mark(path string, m mark) {
	if n.marks[path] == m {
		return
	}
	if !n.ownMarks {
		if n.marks, n.ownMarks = maps.Clone(n.marks), true; n.marks == nil {
			n.marks = make(map[string]mark)
		}
	}
	if n.marks[path] = m; m == (mark{}) {
		delete(n.marks, path)
	}
	n.singles = n.singles || m.single
}

// admits refuses value as path's default: a path that overlaps another, an open
// table's default that is no map, a value path holds that does not convert to it
func (n *candidate) admits(path string, value any) error {
	if err := n.overlap(path, n.holder(path)); err != nil {
		return err
	}
	if _, open := n.open[path]; open && reflect.ValueOf(value).Kind() != reflect.Map {
		return wrapError(ErrNotConfigured, fmt.Errorf("open table %q: its default is no map", path))
	}
	if values := n.items[path].values; values != nil {
		for _, held := range values {
			if held != nil {
				if _, err := n.typedValue(configItem{path: path, defaultValue: value}, held, false); err != nil {
					return refused(path, err)
				}
			}
		}
	}
	return nil
}

// register gives path the default value, which the values it holds must convert
// to, then lets set mark the path
func (n *candidate) register(path string, value any, set func(*mark)) error {
	if err := n.admits(path, value); err != nil {
		return err
	}
	item := n.items[path]
	item.path, item.defaultValue = path, value
	if set != nil || len(n.marks) > 0 {
		m := n.marks[path]
		// A mark the new default's type does not take goes with the old one
		t := reflect.TypeOf(value)
		m.single, m.overlay = m.single && t != nil && takesList(t), m.overlay && t != nil && tableType(t)
		if set != nil {
			set(&m)
		}
		n.mark(path, m)
	}
	item.currentValue = n.effective(item)
	n.items[path] = item
	n.enter(path)
	return nil
}

// admitValue is value as source holds it for path: a text source's list split,
// a file's kept to its own TOML type, checked against the default's type and,
// when copies, detached from the caller; else it is judged alone and kept as it
// is, what a load's own values are. A refusal is a KeyError at path.
func (s *state) admitValue(path string, item configItem, source Source, value any, copies bool) (any, error) {
	if source == SourceEnv || source == SourceCLI {
		value = textList(item.defaultValue, value)
	}
	_, same, err := s.converted(item, value, source == SourceFile)
	if err == nil && !same {
		var owned any
		if owned, err = detach(value, 0, copies); copies {
			value = owned
		}
	}
	switch {
	case err == nil:
		return value, nil
	case source == SourceEnv || source == SourceCLI:
		// Text has no key to name: its error names the variable or the flag, the element in its reason
		return nil, wrapError(ErrTypeMismatch, &KeyError{Path: path, Key: path, Err: err})
	}
	return nil, refused(path, err)
}

// placed converts value, the file's for path, into the field into, as a fill
// decodes it there at depth, and judges it as admitValue does; refused there,
// the field is left zero and the value is admitValue's to judge alone, which
// words a refusal and admits what only that depth refuses
func (s *state) placed(path string, defaultValue, value any, into reflect.Value, depth int) bool {
	listed := value
	if single(s.marks, path) {
		listed = oneList(defaultValue, value)
	}
	if decodeInto(listed, into, depth, true) == nil && copyInto(reflect.Value{}, into, 0) == nil {
		if _, err := detach(value, 0, false); err == nil {
			return true
		}
	}
	into.SetZero()
	return false
}

// typedValue converts value to the type of item's default, which an untyped nil
// default leaves open, a strict one a TOML document's by its own type alone; its
// error is the bare reason
func (s *state) typedValue(item configItem, value any, strict bool) (any, error) {
	target, same, err := s.converted(item, value, strict)
	if err != nil {
		return nil, err
	}
	if same || item.defaultValue == nil {
		return value, nil
	}
	return target.Interface(), nil
}

// converted is typedValue before its result is boxed. same reports a scalar of
// the default's own type, which is the conversion and the copy of itself, judged.
// A path marked single takes one value as the list of that one.
func (s *state) converted(item configItem, value any, strict bool) (target reflect.Value, same bool, err error) {
	if item.defaultValue == nil {
		return target, false, nil
	}
	t := reflect.TypeOf(item.defaultValue)
	if value != nil && reflect.TypeOf(value) == t && scalarKind(t.Kind()) {
		// A float that is no number is the decoder's to word
		if v := reflect.ValueOf(value); !v.CanFloat() || scalarValue(v) == nil {
			return target, true, scalarValue(v)
		}
	}
	listed := value
	if single(s.marks, item.path) {
		listed = oneList(item.defaultValue, value)
	}
	target = reflect.New(t).Elem()
	if err := decodeInto(listed, target, 0, strict); err != nil {
		if single(s.marks, item.path) {
			err = unlisted(err, t, value)
		}
		return target, false, err
	}
	// What a snapshot could not copy is refused here, not when a reader asks for it
	return target, false, copyInto(reflect.Value{}, target, 0)
}

// Unregister removes a path, or every path under it
func (c *Config) Unregister(path string) error {
	return c.publish(func(next *candidate) error {
		found := false
		for existing := range next.items {
			if existing == path || below(existing, path) {
				delete(next.items, existing)
				next.mark(existing, mark{})
				found = true
			}
		}
		if !found {
			return wrapError(ErrPathNotRegistered, fmt.Errorf("path not registered: %q", path))
		}
		next.tables, next.ownTables = nil, false
		for path := range next.items {
			next.enter(path)
		}
		return nil
	})
}

// RegisterStruct registers a path per field, named by its toml tag under prefix
// ("log." or ""), the field's value its default; tags `env:"NAME"`,
// `required:"true"`, `single:"true"` and `overlay:"true"` act as RegisterWithEnv,
// RegisterRequired, SetSingle and SetOverlay. All fields register or none do,
// and the error lists every field it refuses.
func (c *Config) RegisterStruct(prefix string, structWithDefaults any) error {
	staged, err := stageStruct(prefix, structWithDefaults)
	if err != nil {
		return err
	}
	return c.publish(func(next *candidate) error { return next.merge(staged) })
}

// stageStruct registers the struct's fields into a state of its own, which no
// reader sees: a refused field leaves nothing behind
func stageStruct(prefix string, structWithDefaults any) (state, error) {
	v := reflect.ValueOf(structWithDefaults)
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return state{}, wrapError(ErrTypeMismatch, fmt.Errorf("RegisterStruct requires a non-nil struct pointer or value"))
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return state{}, wrapError(ErrTypeMismatch, fmt.Errorf("RegisterStruct requires a struct or struct pointer, got %T", structWithDefaults))
	}

	if prefix != "" && !strings.HasSuffix(prefix, ".") {
		prefix += "."
	}
	var room struct { // where the walk stands, on the stack while no list outgrows it
		path  [64]byte
		above [8]reflect.Type
		names [8]string
	}
	staged := staging{candidate: candidate{state: state{items: make(map[string]configItem, settings(v.Type(), room.above[:0]))}}, dots: strings.Count(prefix, ".")}
	sound := prefix == "" || validatePath(strings.TrimSuffix(prefix, ".")) == nil
	staged.fields(v, spot{append(room.path[:0], prefix...), room.above[:0], room.names[:0]}, sound, "")
	if len(staged.errors) > 0 {
		return state{}, wrapError(ErrTypeMismatch, fmt.Errorf("failed to register %d field(s): %s", len(staged.errors), strings.Join(staged.errors, "; ")))
	}
	return staged.state, nil
}

// settings counts the paths a struct of type t registers, to size their map
func settings(t reflect.Type, above []reflect.Type) (paths int) {
	above = append(above, t)
	for _, f := range shapeOf(t).fields {
		if f.table == nil {
			paths++
		} else if !slices.Contains(above, f.table) {
			paths += settings(f.table, above)
		}
	}
	return paths
}

// merge registers staged's items, each keeping the values its path holds, which
// must convert to the new default; of several refusals the first in path order stands
func (n *candidate) merge(staged state) error {
	var first string
	var refusal error
	if len(n.items) > 0 || len(n.open) > 0 { // else nothing refuses: no path, no open table, no value
		for path, item := range staged.items {
			n.mark(path, staged.marks[path]) // first: a held value is judged as the path is marked now
			if err := n.admits(path, item.defaultValue); err != nil && (refusal == nil || path < first) {
				first, refusal = path, err
			}
		}
	}
	if refusal != nil {
		return refusal
	}
	if len(n.items) == 0 && len(staged.items) > 0 {
		// Nothing to keep: the staged maps are the candidate's own
		n.items, n.tables, n.ownTables, n.marks, n.ownMarks = staged.items, staged.tables, true, staged.marks, true
		n.singles = n.singles || staged.singles
		return nil
	}
	for path, item := range staged.items {
		item.values = n.items[path].values
		item.currentValue = n.effective(item)
		n.items[path] = item
		n.enter(path)
	}
	return nil
}

// staging is a struct's registration into a candidate of its own
type staging struct {
	candidate
	errors []string
	dots   int // those of the prefix the paths start with
}

// spot is where a staging reads: its table as a path with its dot, a prefix at
// the top, the types of the tables that lies in, which none of its own may be,
// and the Go names of the fields down to it. Passed by value: nothing keeps it.
type spot struct {
	path  []byte
	above []reflect.Type
	names []string
}

// fields registers v's fields under at's path. sound says that path's segments
// are keys, which leaves a field's own, checked once per type, and the nesting;
// holder is the registered path that holds them, "" for none.
func (s *staging) fields(v reflect.Value, at spot, sound bool, holder string) {
	t := v.Type()
	at.above = append(at.above, t)
	entered := false // a table's paths lie in the same tables: the first registered enters them
	fields := shapeOf(t).fields
	for i := range fields {
		f := &fields[i]
		value, key := v.Field(f.index), append(at.path, f.key...)
		var why string // the field's refusal, after its name
		switch {
		case strings.Contains(f.key, "."):
			// It would register as a nested path and decode as one key
			why = fmt.Sprintf("toml tag %q holds a dot", f.key)
		case f.single && !takesList(f.typ):
			why = fmt.Sprintf("tag single: type %s takes no list", f.typ)
		case f.overlay && !tableType(f.typ):
			why = fmt.Sprintf("tag overlay: type %s takes no table", f.typ)
		case f.table != nil && slices.Contains(at.above, f.table):
			why = fmt.Sprintf("type %s contains itself", f.table)
		case f.table != nil && shapeOf(f.table).bare:
			why = fmt.Sprintf("type %s has no exported field, so it holds no setting: tag it `toml:\"-\"`", f.table)
		case f.table != nil:
			if value.Kind() == reflect.Pointer {
				if value.IsNil() {
					value = reflect.New(f.table)
				}
				value = value.Elem()
			}
			under := holder
			if _, registered := s.items[string(key)]; registered && under == "" {
				under = string(key)
			}
			s.fields(value, spot{append(key, '.'), at.above, append(at.names, f.name)}, sound && f.valid, under)
		default:
			path := string(key)
			if _, exists := s.items[path]; exists {
				s.errors = append(s.errors, fmt.Sprintf("duplicate TOML path %q", path))
				continue
			}
			var owned any
			var err error
			if !sound || !f.valid || s.dots+len(at.above)-1 >= maxValueDepth {
				err = validatePath(path)
			}
			if err == nil {
				if owned, err = copyValue(value.Interface()); err != nil {
					err = refused(path, err)
				}
			}
			if err == nil {
				err = s.overlap(path, holder)
			}
			if err != nil {
				why = err.Error()
				break
			}
			s.items[path] = configItem{path: path, defaultValue: owned, currentValue: owned}
			s.mark(path, mark{required: f.required, single: f.single, overlay: f.overlay, env: f.env})
			if !entered {
				s.enter(path)
				entered = true
			}
		}
		if why != "" {
			s.errors = append(s.errors, "field "+strings.Join(append(at.names, f.name), ".")+": "+why)
		}
	}
}

// GetRegisteredPaths returns the registered paths starting with prefix
func (c *Config) GetRegisteredPaths(prefix ...string) map[string]bool {
	p := ""
	if len(prefix) > 0 {
		p = prefix[0]
	}

	c.mutex.RLock()
	defer c.mutex.RUnlock()

	result := make(map[string]bool)
	for path := range c.items {
		if strings.HasPrefix(path, p) {
			result[path] = true
		}
	}

	return result
}

// GetRegisteredPathsWithDefaults returns copies of the defaults of the paths starting with prefix
func (c *Config) GetRegisteredPathsWithDefaults(prefix ...string) map[string]any {
	p := ""
	if len(prefix) > 0 {
		p = prefix[0]
	}

	c.mutex.RLock()
	defer c.mutex.RUnlock()

	result := make(map[string]any)
	for path, item := range c.items {
		if strings.HasPrefix(path, p) {
			result[path] = cloneOwned(item.defaultValue)
		}
	}

	return result
}

// Scan decodes the effective values under basePath, all by default, into target
func (c *Config) Scan(target any, basePath ...string) error {
	return c.unmarshal("", target, basePath...)
}

// ScanSource decodes source's values under basePath into target
func (c *Config) ScanSource(source Source, target any, basePath ...string) error {
	return c.unmarshal(source, target, basePath...)
}
