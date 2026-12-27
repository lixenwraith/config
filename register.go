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
	parts := strings.Split(path, ".")
	if len(parts) > maxValueDepth {
		return wrapError(ErrInvalidPath, fmt.Errorf("path nesting exceeds %d", maxValueDepth))
	}
	for _, part := range parts {
		if !isValidKeySegment(part) {
			return wrapError(ErrInvalidPath, fmt.Errorf("invalid path segment %q", part))
		}
	}
	return nil
}

// isValidKeySegment accepts a TOML bare key (A-Za-z0-9_-) that is not a
// decimal number, which toml refuses as a key
func isValidKeySegment(s string) bool {
	if len(s) == 0 {
		return false
	}
	if strings.ContainsRune(s, '.') {
		return false
	}

	numeric := strings.TrimLeft(s, "-") != ""
	for _, r := range strings.TrimLeft(s, "-") {
		if r < '0' || r > '9' {
			numeric = false
		}
	}
	if numeric {
		return false
	}
	for _, r := range s {
		isLetter := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		isDigit := r >= '0' && r <= '9'
		isUnderscore := r == '_'
		isDash := r == '-'

		if !(isLetter || isDigit || isUnderscore || isDash) {
			return false
		}
	}
	return true
}

// overlaps refuses a path that lies under, or holds, another registered one
func (n *candidate) overlaps(path string) error {
	for existing := range n.items {
		if existing != path && (strings.HasPrefix(existing, path+".") || strings.HasPrefix(path, existing+".")) {
			return wrapError(ErrInvalidPath, fmt.Errorf("overlapping registration %q and %q", path, existing))
		}
	}
	return nil
}

// tableOnly refuses value as the default of path, an open table, unless a map
func (n *candidate) tableOnly(path string, value any) error {
	if _, open := n.open[path]; open && reflect.ValueOf(value).Kind() != reflect.Map {
		return wrapError(ErrNotConfigured, fmt.Errorf("open table %q: its default is no map", path))
	}
	return nil
}

// register gives path the default value, which the values it holds must convert
// to, then lets set mark the item
func (n *candidate) register(path string, value any, set func(*configItem)) error {
	if err := n.overlaps(path); err != nil {
		return err
	}
	if err := n.tableOnly(path, value); err != nil {
		return err
	}
	item := n.items[path]
	item.defaultValue = value
	for _, source := range slots {
		if held, ok := item.held(source); ok {
			if _, err := typedValue(item, held, false); err != nil {
				return refused(path, err)
			}
		}
	}
	item = n.own(path)
	item.defaultValue = value
	if set != nil {
		set(&item)
	}
	n.items[path] = item
	return nil
}

// admitValue is value as source holds it for path: a text source's list split,
// a file's kept to its own TOML type, checked against the default's type and
// detached from the caller. A refusal is a KeyError at path.
func admitValue(path string, item configItem, source Source, value any) (any, error) {
	if source == SourceEnv || source == SourceCLI {
		value = textList(item.defaultValue, value)
	}
	_, err := typedValue(item, value, source == SourceFile)
	if err == nil {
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
	if item.defaultValue == nil {
		return value, nil
	}
	target := reflect.New(reflect.TypeOf(item.defaultValue)).Elem()
	if err := decodeInto(value, target, 0, strict); err != nil {
		return nil, err
	}
	// What a snapshot could not copy is refused here, not when a reader asks for it
	if _, err := copyReflect(target, 0); err != nil {
		return nil, err
	}
	return target.Interface(), nil
}

// Unregister removes a path, or every path under it
func (c *Config) Unregister(path string) error {
	return c.publish(func(next *candidate) error {
		found := false
		for existing := range next.items {
			if existing == path || strings.HasPrefix(existing, path+".") {
				delete(next.items, existing)
				found = true
			}
		}
		if !found {
			return wrapError(ErrPathNotRegistered, fmt.Errorf("path not registered: %q", path))
		}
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
	staged := &candidate{state: state{items: make(map[string]configItem)}, owned: make(map[string]bool)}
	staged.registerFields(v, prefix, "", nil, &errors)
	if len(errors) > 0 {
		return nil, wrapError(ErrTypeMismatch, fmt.Errorf("failed to register %d field(s): %s", len(errors), strings.Join(errors, "; ")))
	}
	return staged.items, nil
}

// merge registers the staged items, each keeping the values its path holds, which
// must convert to the new default; of several refusals the first in path order stands
func (n *candidate) merge(staged map[string]configItem) error {
	for _, path := range slices.Sorted(maps.Keys(staged)) {
		if err := n.overlaps(path); err != nil {
			return err
		}
		if err := n.tableOnly(path, staged[path].defaultValue); err != nil {
			return err
		}
		for _, source := range slots {
			if held, ok := n.items[path].held(source); ok {
				if _, err := typedValue(staged[path], held, false); err != nil {
					return refused(path, err)
				}
			}
		}
	}
	for path, item := range staged {
		item.values = n.own(path).values
		n.items[path] = item
	}
	return nil
}

// registerFields registers v's fields under pathPrefix; above holds the types of
// the tables v lies in, which none of its own tables may be
func (n *candidate) registerFields(v reflect.Value, pathPrefix, fieldPath string, above []reflect.Type, errors *[]string) {
	t := v.Type()
	above = append(above, t)

	for i := 0; i < v.NumField(); i++ {
		field := t.Field(i)
		fieldValue := v.Field(i)

		if !field.IsExported() {
			continue
		}
		key := fieldKey(field)
		if key == "-" {
			continue
		}
		if strings.Contains(key, ".") {
			// It would register as a nested path and decode as one key
			*errors = append(*errors, fmt.Sprintf("field %s%s: toml tag %q holds a dot", fieldPath, field.Name, key))
			continue
		}
		envTag := field.Tag.Get("env")
		required := field.Tag.Get("required") == "true"

		currentPath := key
		if pathPrefix != "" {
			if !strings.HasSuffix(pathPrefix, ".") {
				pathPrefix += "."
			}
			currentPath = pathPrefix + key
		}

		// A struct is a table of paths, unless its type is one atomic value
		fieldType := fieldValue.Type()
		isStruct := fieldValue.Kind() == reflect.Struct
		isPtrToStruct := fieldValue.Kind() == reflect.Pointer && fieldType.Elem().Kind() == reflect.Struct
		if (isStruct || isPtrToStruct) && !atomicType(fieldType) {
			nestedValue := fieldValue
			if isPtrToStruct {
				if fieldValue.IsNil() {
					nestedValue = reflect.New(fieldType.Elem()).Elem()
				} else {
					nestedValue = fieldValue.Elem()
				}
			}
			switch nested := nestedValue.Type(); {
			case slices.Contains(above, nested):
				*errors = append(*errors, fmt.Sprintf("field %s%s: type %s contains itself", fieldPath, field.Name, nested))
			case !slices.ContainsFunc(slices.Collect(nested.Fields()), reflect.StructField.IsExported):
				*errors = append(*errors, fmt.Sprintf("field %s%s: type %s has no exported field, so it holds no setting: tag it `toml:\"-\"`", fieldPath, field.Name, nested))
			default:
				n.registerFields(nestedValue, currentPath+".", fieldPath+field.Name+".", above, errors)
			}
			continue
		}

		if _, exists := n.items[currentPath]; exists {
			*errors = append(*errors, fmt.Sprintf("duplicate TOML path %q", currentPath))
			continue
		}
		owned, err := admitDefault(currentPath, fieldValue.Interface())
		if err == nil {
			err = n.register(currentPath, owned, func(item *configItem) {
				item.required, item.envName = required, envTag
			})
		}
		if err != nil {
			*errors = append(*errors, fmt.Sprintf("field %s%s: %v", fieldPath, field.Name, err))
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
