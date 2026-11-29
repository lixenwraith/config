package config

import "strings"

// flattenMap converts a nested map to dot-notation paths
func flattenMap(nestedMap map[string]any, prefix string) map[string]any {
	flat := make(map[string]any)

	for key, value := range nestedMap {
		newPath := key
		if prefix != "" {
			newPath = prefix + "." + key
		}

		if nested, isMap := value.(map[string]any); isMap {
			flattenedSubMap := flattenMap(nested, newPath)
			for subPath, subValue := range flattenedSubMap {
				flat[subPath] = subValue
			}
		} else {
			flat[newPath] = value
		}
	}

	return flat
}

// setNestedValue sets a dot-notation path in a nested map, replacing a scalar
// on the way with a table
func setNestedValue(nested map[string]any, path string, value any) {
	segments := strings.Split(path, ".")
	current := nested

	for i := 0; i < len(segments)-1; i++ {
		segment := segments[i]
		next, exists := current[segment]

		if !exists {
			newMap := make(map[string]any)
			current[segment] = newMap
			current = newMap
		} else {
			if nextMap, isMap := next.(map[string]any); isMap {
				current = nextMap
			} else {
				newMap := make(map[string]any)
				current[segment] = newMap
				current = newMap
			}
		}
	}

	lastSegment := segments[len(segments)-1]
	current[lastSegment] = value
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
