// Package jsonsize measures strings as escaped by encoding/json with HTML escaping.
package jsonsize

import (
	"math"
	"unicode/utf8"
)

// EscapedLen excludes the two enclosing quotes.
func EscapedLen(s string) int {
	_, size := measure(s, math.MaxInt)
	return size
}

// Prefix returns the number of source bytes that fit within budget escaped
// bytes, excluding the enclosing quotes. It never splits a valid rune.
func Prefix(s string, budget int) int {
	n, _ := measure(s, budget)
	return n
}

func measure(s string, budget int) (n, size int) {
	for n < len(s) {
		width, cost := 1, 1
		switch c := s[n]; {
		case c >= utf8.RuneSelf:
			r, w := utf8.DecodeRuneInString(s[n:])
			width, cost = w, w
			if (r == utf8.RuneError && w == 1) || r == '\u2028' || r == '\u2029' {
				cost = 6
			}
		case c == '"' || c == '\\' || c == '\b' || c == '\f' || c == '\n' || c == '\r' || c == '\t':
			cost = 2
		case c < 0x20 || c == '<' || c == '>' || c == '&':
			cost = 6
		}
		if cost > budget-size {
			break
		}
		n += width
		size += cost
	}
	return n, size
}
