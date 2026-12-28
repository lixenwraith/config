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
	return c.register(path, defaultValue, func(item *configItem) { item.envName = envVar })
}

// RegisterRequired registers a path that Validate, Build and every change after
// Build require a source to set. Register it before Build: after it the
// registration is itself such a change, and no source holds the path yet.
func (c *Config) RegisterRequired(path string, defaultValue any) error {
	return c.register(path, defaultValue, func(item *configItem) { item.required = true })
}

// register admits path's default, then lets set mark the item, in one publication
func (c *Config) register(path string, defaultValue any, set func(*configItem)) error {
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
	if holder == "" && len(n.items) > 0 && n.tabled()[path] {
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

// tabled is the set of the tables registered paths lie in, which a path must not
// be: made from the paths when a registration first asks
func (n *candidate) tabled() map[string]bool {
	if n.tables == nil {
		n.tables, n.ownTables = make(map[string]bool), true
		for path := range n.items {
			n.enter(path)
		}
	}
	return n.tables
}

// enter adds the tables path lies in, to a set of the candidate's own
func (n *candidate) enter(path string) {
	tables := n.tabled()
	// A table in the set has the tables it lies in there too
	for i := strings.LastIndexByte(path, '.'); i >= 0 && !tables[path[:i]]; i = strings.LastIndexByte(path[:i], '.') {
		if !n.ownTables {
			tables = maps.Clone(tables)
			n.tables, n.ownTables = tables, true
		}
		tables[path[:i]] = true
	}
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
				if _, err := typedValue(configItem{defaultValue: value}, held, false); err != nil {
					return refused(path, err)
				}
			}
		}
	}
	return nil
}

// register gives path the default value, which the values it holds must convert
// to, then lets set mark the item
func (n *candidate) register(path string, value any, set func(*configItem)) error {
	if err := n.admits(path, value); err != nil {
		return err
	}
	item := n.own(path)
	item.defaultValue = value
	if set != nil {
		set(&item)
	}
	n.items[path] = item
	n.enter(path)
	return nil
}

// admitValue is value as source holds it for path: a text source's list split,
// a file's kept to its own TOML type, checked against the default's type and
// detached from the caller. A refusal is a KeyError at path.
func admitValue(path string, item configItem, source Source, value any) (any, error) {
	if source == SourceEnv || source == SourceCLI {
		value = textList(item.defaultValue, value)
	}
	_, same, err := converted(item, value, source == SourceFile)
	if err == nil && !same {
		value, err = copyValue(value)
	}
	if err != nil {
		return nil, refused(path, err)
	}
	return value, nil
}

// typedValue converts value to the type of item's default, which an untyped nil
// default leaves open, a strict one a TOML document's by its own type alone; its
// error is the bare reason
func typedValue(item configItem, value any, strict bool) (any, error) {
	target, same, err := converted(item, value, strict)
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
func converted(item configItem, value any, strict bool) (target reflect.Value, same bool, err error) {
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
	target = reflect.New(t).Elem()
	if err := decodeInto(value, target, 0, strict); err != nil {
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
				found = true
			}
		}
		if !found {
			return wrapError(ErrPathNotRegistered, fmt.Errorf("path not registered: %q", path))
		}
		next.tables, next.ownTables = nil, false
		return nil
	})
}

// RegisterStruct registers a path per field, named by its toml tag under prefix
// ("log." or ""), the field's value its default; tags `env:"NAME"` and
// `required:"true"` act as RegisterWithEnv and RegisterRequired. All fields
// register or none do, and the error lists every field it refuses.
func (c *Config) RegisterStruct(prefix string, structWithDefaults any) error {
	staged, err := stageStruct(prefix, structWithDefaults)
	if err != nil {
		return err
	}
	return c.publish(func(next *candidate) error { return next.merge(staged) })
}

// stageStruct registers the struct's fields into a candidate of its own, which
// no reader sees: a refused field leaves nothing behind
func stageStruct(prefix string, structWithDefaults any) (map[string]configItem, error) {
	v := reflect.ValueOf(structWithDefaults)
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil, wrapError(ErrTypeMismatch, fmt.Errorf("RegisterStruct requires a non-nil struct pointer or value"))
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return nil, wrapError(ErrTypeMismatch, fmt.Errorf("RegisterStruct requires a struct or struct pointer, got %T", structWithDefaults))
	}

	var errors []string
	staged := &candidate{state: state{items: make(map[string]configItem, settings(v.Type(), nil))}, all: true}
	staged.registerFields(v, prefix, "", nil, &errors)
	if len(errors) > 0 {
		return nil, wrapError(ErrTypeMismatch, fmt.Errorf("failed to register %d field(s): %s", len(errors), strings.Join(errors, "; ")))
	}
	return staged.items, nil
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

// merge registers the staged items, each keeping the values its path holds, which
// must convert to the new default; of several refusals the first in path order stands
func (n *candidate) merge(staged map[string]configItem) error {
	var first string
	var refusal error
	if len(n.items) > 0 || len(n.open) > 0 { // else nothing refuses: no path, no open table, no value
		for path, item := range staged {
			if err := n.admits(path, item.defaultValue); err != nil && (refusal == nil || path < first) {
				first, refusal = path, err
			}
		}
	}
	if refusal != nil {
		return refusal
	}
	if len(n.items) == 0 && len(staged) > 0 {
		// Nothing to keep: the staged map is the candidate's own, its tables unread
		n.items, n.all, n.tables, n.ownTables = staged, true, nil, false
		return nil
	}
	for path, item := range staged {
		item.values = n.own(path).values
		n.items[path] = item
		n.enter(path)
	}
	return nil
}

// registerFields registers v's fields under pathPrefix; above holds the types of
// the tables v lies in, which none of its own tables may be
func (n *candidate) registerFields(v reflect.Value, pathPrefix, fieldPath string, above []reflect.Type, errors *[]string) {
	t := v.Type()
	above = append(above, t)
	if pathPrefix != "" && !strings.HasSuffix(pathPrefix, ".") {
		pathPrefix += "."
	}
	// A table's paths lie in the same tables: what holds one holds all, and the
	// first registered enters them for the rest
	holder, entered := n.holder(pathPrefix), false
	fields := shapeOf(t).fields
	for i := range fields {
		f := &fields[i]
		if strings.Contains(f.key, ".") {
			// It would register as a nested path and decode as one key
			*errors = append(*errors, fmt.Sprintf("field %s%s: toml tag %q holds a dot", fieldPath, f.name, f.key))
			continue
		}
		value := v.Field(f.index)

		if f.table != nil {
			if value.Kind() == reflect.Pointer {
				if value.IsNil() {
					value = reflect.New(f.table)
				}
				value = value.Elem()
			}
			switch {
			case slices.Contains(above, f.table):
				*errors = append(*errors, fmt.Sprintf("field %s%s: type %s contains itself", fieldPath, f.name, f.table))
			case shapeOf(f.table).bare:
				*errors = append(*errors, fmt.Sprintf("field %s%s: type %s has no exported field, so it holds no setting: tag it `toml:\"-\"`", fieldPath, f.name, f.table))
			default:
				n.registerFields(value, pathPrefix+f.key+".", fieldPath+f.name+".", above, errors)
			}
			continue
		}

		path := pathPrefix + f.key
		if _, exists := n.items[path]; exists {
			*errors = append(*errors, fmt.Sprintf("duplicate TOML path %q", path))
			continue
		}
		owned, err := admitDefault(path, value.Interface())
		if err == nil {
			err = n.overlap(path, holder)
		}
		if err != nil {
			*errors = append(*errors, fmt.Sprintf("field %s%s: %v", fieldPath, f.name, err))
			continue
		}
		n.items[path] = configItem{required: f.required, envName: f.env, defaultValue: owned}
		if !entered {
			n.enter(path)
			entered = true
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
