// Package toolenv validates environment overrides for tools and plugin hooks.
package toolenv

import (
	"os"
	"strings"
	"unicode"
)

// Sanitize returns an independent copy with trimmed, valid names.
func Sanitize(env map[string]string) map[string]string {
	if len(env) == 0 {
		return nil
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		key := normalizedKey(k)
		if key == "" {
			continue
		}
		out[key] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizedKey(key string) string {
	key = strings.TrimSpace(key)
	for i, r := range key {
		if r != '_' && !unicode.IsLetter(r) && !(i > 0 && unicode.IsDigit(r)) {
			return ""
		}
	}
	return key
}

// Merge appends validated KEY=value pairs. Resolve a nil base at execution
// time so later changes to the parent environment remain visible.
func Merge(base, pairs []string) []string {
	if len(pairs) == 0 {
		return base
	}
	if base == nil {
		base = os.Environ()
	}
	return append(base, pairs...)
}
