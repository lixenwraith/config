package config

import (
	"fmt"
	"reflect"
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

// RegisterRequired registers a path that Validate and Build require a source to set
func (c *Config) RegisterRequired(path string, defaultValue any) error {
	return c.register(path, defaultValue, func(item *configItem) { item.required = true })
}

// register admits path's default, then lets set mark the item, under one lock
func (c *Config) register(path string, defaultValue any, set func(*configItem)) error {
	if err := validatePath(path); err != nil {
		return err
	}
	owned, err := copyValue(defaultValue)
	if err != nil {
		return err
	}
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if err := c.registerLocked(path, owned); err != nil {
		return err
	}
	if set != nil {
		item := c.items[path]
		set(&item)
		c.items[path] = item
	}
	return nil
}

func validatePath(path string) error {
	if path == "" {
		return wrapError(ErrInvalidPath, fmt.Errorf("registration path cannot be empty"))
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

func (c *Config) registerLocked(path string, value any) error {
	for existing := range c.items {
		if existing != path && (strings.HasPrefix(existing, path+".") || strings.HasPrefix(path, existing+".")) {
			return wrapError(ErrInvalidPath, fmt.Errorf("overlapping registration %q and %q", path, existing))
		}
	}
	item, exists := c.items[path]
	if !exists {
		item.values = make(map[Source]any)
	}
	item.defaultValue = value
	for _, v := range item.values {
		if err := validateValue(item, v); err != nil {
			return err
		}
	}
	item.currentValue = c.computeValue(item)
	c.items[path] = item
	c.invalidateCache()
	return nil
}

func validateValue(item configItem, value any) error {
	if _, err := typedValue(item, value); err != nil {
		return wrapError(ErrTypeMismatch, err)
	}
	return nil
}

// typedValue converts value to the type of item's default, which an untyped nil
// default leaves open
func typedValue(item configItem, value any) (any, error) {
	if item.defaultValue == nil {
		return value, nil
	}
	target := reflect.New(reflect.TypeOf(item.defaultValue))
	if err := decodeConfig(value, target.Interface()); err != nil {
		return nil, err
	}
	return target.Elem().Interface(), nil
}

func validSource(source Source) bool {
	return source == SourceDefault || source == SourceFile || source == SourceEnv || source == SourceCLI
}

// Unregister removes a path, or every path under it
func (c *Config) Unregister(path string) error {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	if _, exists := c.items[path]; !exists {
		hasChildren := false
		prefix := path + "."
		for childPath := range c.items {
			if strings.HasPrefix(childPath, prefix) {
				hasChildren = true
				break
			}
		}
		if !hasChildren {
			return wrapError(ErrPathNotRegistered, fmt.Errorf("path not registered: %q", path))
		}
	}

	delete(c.items, path)
	c.invalidateCache()
	prefix := path + "."
	for childPath := range c.items {
		if strings.HasPrefix(childPath, prefix) {
			delete(c.items, childPath)
		}
	}

	return nil
}

// RegisterStruct registers a path per field, named by its toml tag under prefix
// ("log." or ""), the field's value its default; tags `env:"NAME"` and
// `required:"true"` act as RegisterWithEnv and RegisterRequired. All fields
// register or none do.
func (c *Config) RegisterStruct(prefix string, structWithDefaults any) error {
	v := reflect.ValueOf(structWithDefaults)
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return wrapError(ErrTypeMismatch, fmt.Errorf("RegisterStruct requires a non-nil struct pointer or value"))
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return wrapError(ErrTypeMismatch, fmt.Errorf("RegisterStruct requires a struct or struct pointer, got %T", structWithDefaults))
	}

	var errors []string
	staged := New()
	staged.registerFields(v, prefix, "", &errors)
	if len(errors) > 0 {
		return wrapError(ErrTypeMismatch, fmt.Errorf("failed to register %d field(s): %s", len(errors), strings.Join(errors, "; ")))
	}

	c.mutex.Lock()
	defer c.mutex.Unlock()
	for path, item := range staged.items {
		for existing := range c.items {
			if existing != path && (strings.HasPrefix(existing, path+".") || strings.HasPrefix(path, existing+".")) {
				return wrapError(ErrInvalidPath, fmt.Errorf("overlapping registration %q and %q", path, existing))
			}
		}
		if old, ok := c.items[path]; ok {
			for _, value := range old.values {
				if err := validateValue(item, value); err != nil {
					return err
				}
			}
		}
	}
	for path, item := range staged.items {
		if old, ok := c.items[path]; ok {
			for source, value := range old.values {
				if _, provided := item.values[source]; !provided {
					item.values[source] = value
				}
			}
		}
		item.currentValue = c.computeValue(item)
		c.items[path] = item
	}
	c.invalidateCache()
	return nil
}

func (c *Config) registerFields(v reflect.Value, pathPrefix, fieldPath string, errors *[]string) {
	if strings.Count(pathPrefix, ".") > maxValueDepth {
		*errors = append(*errors, "recursive struct exceeds maximum depth")
		return
	}
	t := v.Type()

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
			c.registerFields(nestedValue, currentPath+".", fieldPath+field.Name+".", errors)
			continue
		}

		if _, exists := c.items[currentPath]; exists {
			*errors = append(*errors, fmt.Sprintf("duplicate TOML path %q", currentPath))
			continue
		}
		err := c.register(currentPath, fieldValue.Interface(), func(item *configItem) {
			item.required, item.envName = required, envTag
		})
		if err != nil {
			*errors = append(*errors, fmt.Sprintf("field %s%s (path %s): %v", fieldPath, field.Name, currentPath, err))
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
