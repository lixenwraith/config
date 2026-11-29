package config

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/lixenwraith/toml"
)

type fileSettings struct{ security SecurityOptions }
type fileSnapshot struct {
	data   []byte
	info   os.FileInfo
	digest [32]byte
}

// limit is the most bytes a config file holds, read or saved
func (s fileSettings) limit() int64 {
	if s.security.MaxFileSize > 0 {
		return s.security.MaxFileSize
	}
	return DefaultMaxFileSize
}

func (c *Config) fileSettingsLocked() fileSettings {
	var s fileSettings
	if c.securityOpts != nil {
		s.security = *c.securityOpts
	}
	return s
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

// Read a regular file and validate the opened descriptor, not just the pathname.
func readConfigFile(ctx context.Context, path string, opts fileSettings) (*fileSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opts.security.PreventPathTraversal {
		clean := filepath.Clean(path)
		if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return nil, wrapError(ErrFileAccess, fmt.Errorf("path traversal in %q", path))
		}
	}
	if ext := strings.ToLower(filepath.Ext(path)); ext == ".json" || ext == ".yaml" || ext == ".yml" {
		return nil, ErrFileFormat
	}
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrConfigNotFound
		}
		return nil, wrapError(ErrFileAccess, err)
	}
	if !info.Mode().IsRegular() {
		return nil, wrapError(ErrFileAccess, fmt.Errorf("config must be a regular file"))
	}
	file, err := openConfig(path)
	if err != nil {
		return nil, wrapError(ErrFileAccess, err)
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, wrapError(ErrFileAccess, fmt.Errorf("config must be a regular file"))
	}
	if opts.security.EnforceFileOwnership {
		if err := checkFileOwner(info); err != nil {
			return nil, err
		}
	}
	limit := opts.limit()
	if info.Size() > limit {
		return nil, wrapError(ErrFileAccess, fmt.Errorf("config exceeds maximum size %d", limit))
	}
	var reader io.Reader = contextReader{ctx, file}
	if limit < math.MaxInt64 {
		reader = io.LimitReader(reader, limit+1)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, wrapError(ErrFileAccess, fmt.Errorf("config exceeds maximum size %d", limit))
	}
	after, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() != after.Size() || !info.ModTime().Equal(after.ModTime()) {
		return nil, fmt.Errorf("config changed during read")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &fileSnapshot{data, after, sha256.Sum256(data)}, nil
}

// openConfig opens without blocking: a FIFO swapped in after the Stat cannot
// hang open(2), and a regular-looking file whose reads block (/proc/kmsg)
// fails its read instead
func openConfig(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|openNonBlock, 0)
}

func parseFile(snapshot *fileSnapshot) (map[string]any, error) {
	root, err := toml.NewParser(snapshot.data).Parse()
	if err != nil {
		return nil, wrapError(ErrDecode, fmt.Errorf("failed to parse TOML: %w", err))
	}
	return root, nil
}

func (c *Config) loadFile(path string) error {
	c.mutex.RLock()
	opts := c.fileSettingsLocked()
	c.mutex.RUnlock()
	snapshot, err := readConfigFile(context.Background(), path, opts)
	if err != nil {
		return err
	}
	root, err := parseFile(snapshot)
	if err != nil {
		return err
	}
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if err := c.applyFileLocked(root, snapshot.data, path); err != nil {
		return err
	}
	if c.watcher != nil && c.watcher.filePath != path {
		c.watcher.stop()
		c.watcher = nil
	}
	return nil
}

func (c *Config) applyFileLocked(root map[string]any, data []byte, path string, guard ...func() error) error {
	values := make(map[string]any)
	for registered := range c.items {
		var current any = root
		exists := true
		for _, key := range strings.Split(registered, ".") {
			m, ok := current.(map[string]any)
			if !ok {
				return wrapError(ErrTypeMismatch, fmt.Errorf("scalar parent of registered path %q", registered))
			}
			current, exists = m[key]
			if !exists {
				break
			}
		}
		if exists {
			values[registered] = current
		}
	}
	if err := c.replaceSourceLocked(SourceFile, values, guard...); err != nil {
		return err
	}
	c.configFilePath, c.loadedFile = path, data
	c.fileGeneration++
	return nil
}

// Save writes the registered effective values as TOML, each as its default's type,
// and nothing else. With a file loaded it edits that file's text, keeping comments
// and layout; a key no registration names goes with its comments. A file its own
// load would refuse is never written.
func (c *Config) Save(path string) error { return c.save(path, "") }
func (c *Config) SaveSource(path string, source Source) error {
	if !validSource(source) {
		return wrapError(ErrTypeMismatch, fmt.Errorf("invalid source %q", source))
	}
	return c.save(path, source)
}
func (c *Config) save(path string, source Source) error {
	c.mutex.RLock()
	saved, err := c.savedLocked(source)
	loaded, limit := c.loadedFile, c.fileSettingsLocked().limit()
	c.mutex.RUnlock()
	var data []byte
	if err == nil && loaded == nil {
		data, err = marshalSaved(saved)
	} else if err == nil {
		data, err = editSaved(loaded, saved)
	}
	if err == nil {
		// Format refuses a comment holding a rune that can hide text, and text
		// that would not parse
		_, err = toml.Format(data)
	}
	if err != nil {
		return wrapError(ErrFileFormat, err)
	}
	if int64(len(data)) > limit {
		return wrapError(ErrFileFormat, fmt.Errorf("config would exceed maximum size %d", limit))
	}
	return atomicWriteFile(path, data)
}

// savedLocked gives each registered path the value source holds, as a file holds
// it and in its default's type, so the text "9090" saves as 9090; nil for none
func (c *Config) savedLocked(source Source) (map[string]any, error) {
	saved := make(map[string]any, len(c.items))
	for path, item := range c.items {
		value, ok := sourceValue(item, source)
		if !ok || value == nil {
			saved[path] = nil
			continue
		}
		value, err := typedValue(item, value)
		if err == nil {
			value, err = fileValue(reflect.ValueOf(value), 0)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		saved[path] = value
	}
	return saved, nil
}

func marshalSaved(saved map[string]any) ([]byte, error) {
	nested := make(map[string]any)
	for path, value := range saved {
		if value != nil {
			setNestedValue(nested, path, value)
		}
	}
	return toml.Marshal(nested)
}

// editSaved edits the loaded text to hold the saved values alone: each key no
// saved value needs goes, then each registered path is set, in path order, or
// deleted when it has no value
func editSaved(loaded []byte, saved map[string]any) ([]byte, error) {
	doc, err := toml.ParseDocument(loaded)
	if err != nil {
		return nil, err
	}
	lives := make(map[string]bool) // the tables a saved value lies under
	for path, value := range saved {
		for i := strings.LastIndexByte(path, '.'); value != nil && i > 0; i = strings.LastIndexByte(path[:i], '.') {
			lives[path[:i]] = true
		}
	}
	for _, key := range strays(doc.Tree(), nil, saved, lives) {
		if _, err := doc.Delete(key); err != nil {
			return nil, fmt.Errorf("delete %s: %w", key, err)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(saved)) {
		key := toml.Key(strings.Split(path, "."))
		if saved[path] != nil {
			err = doc.Set(key, saved[path])
		} else if _, err = doc.Delete(key); err != nil {
			err = fmt.Errorf("delete %s: %w", key, err)
		}
		if err != nil {
			return nil, err
		}
	}
	return doc.Bytes(), nil
}

// strays lists the keys under prefix that no saved value needs: neither a
// registered path nor a table one with a value lies under
func strays(tree map[string]any, prefix []string, saved map[string]any, lives map[string]bool) []toml.Key {
	var out []toml.Key
	for _, k := range slices.Sorted(maps.Keys(tree)) {
		path := append(slices.Clip(prefix), k)
		name := strings.Join(path, ".")
		sub, table := tree[k].(map[string]any)
		_, registered := saved[name]
		switch {
		case strings.Contains(k, "."): // no registered segment holds a dot
			out = append(out, toml.Key(path))
		case registered:
		case table && lives[name]:
			out = append(out, strays(sub, path, saved, lives)...)
		default:
			out = append(out, toml.Key(path))
		}
	}
	return out
}

func fileValue(v reflect.Value, depth int) (any, error) {
	if depth > maxValueDepth {
		return nil, fmt.Errorf("file value nesting exceeds %d", maxValueDepth)
	}
	for v.IsValid() && (v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface) {
		if v.IsNil() {
			return nil, nil
		}
		v = v.Elem()
		depth++
		if depth > maxValueDepth {
			return nil, fmt.Errorf("cyclic pointer")
		}
	}
	if !v.IsValid() {
		return nil, nil
	}
	switch v.Type() {
	case durationType:
		return time.Duration(v.Int()).String(), nil
	case timeType:
		return v.Interface().(time.Time).Format(time.RFC3339Nano), nil
	case ipType:
		ip := v.Interface().(net.IP)
		if len(ip) == 0 {
			return nil, nil
		}
		return ip.String(), nil
	case ipNetType:
		network := v.Interface().(net.IPNet)
		if len(network.IP) == 0 {
			return nil, nil // String's "<nil>" is no CIDR a load takes
		}
		return network.String(), nil
	case urlType:
		u := v.Interface().(url.URL)
		return u.String(), nil
	}
	switch v.Kind() {
	case reflect.Struct:
		out := make(map[string]any)
		for i := 0; i < v.NumField(); i++ {
			f := v.Type().Field(i)
			if !f.IsExported() || fieldKey(f) == "-" {
				continue
			}
			value, err := fileValue(v.Field(i), depth+1)
			if err != nil {
				return nil, err
			}
			key := fieldKey(f)
			if _, exists := out[key]; exists {
				return nil, fmt.Errorf("duplicate TOML field %q", key)
			}
			out[key] = value
		}
		return out, nil
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String {
			return nil, fmt.Errorf("map keys must be strings")
		}
		out := make(map[string]any, v.Len())
		it := v.MapRange()
		for it.Next() {
			value, err := fileValue(it.Value(), depth+1)
			if err != nil {
				return nil, err
			}
			out[it.Key().String()] = value
		}
		return out, nil
	case reflect.Array, reflect.Slice:
		out := make([]any, v.Len())
		for i := range out {
			value, err := fileValue(v.Index(i), depth+1)
			if err != nil {
				return nil, err
			}
			out[i] = value
		}
		return out, nil
	default:
		return v.Interface(), nil
	}
}

func atomicWriteFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, DirPermissions); err != nil {
		return wrapError(ErrFileAccess, err)
	}
	mode := os.FileMode(0600)
	if info, err := os.Stat(path); err == nil {
		if !info.Mode().IsRegular() {
			return wrapError(ErrFileAccess, fmt.Errorf("destination must be a regular file"))
		}
		mode = info.Mode().Perm()
	} else if !errors.Is(err, os.ErrNotExist) {
		return wrapError(ErrFileAccess, err)
	}
	f, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return wrapError(ErrFileAccess, err)
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err = f.Write(data); err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		return wrapError(ErrFileAccess, err)
	}
	return nil
}
