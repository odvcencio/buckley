package context

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

func sourceSpan(source, phrase string, budget int) string {
	const marker = "[excerpt]\n"
	const ellipsis = "…"
	offset, line := 0, 0
	for ln := range strings.SplitSeq(source, "\n") {
		line++
		base := offset
		offset += len(ln) + 1
		if len(ln)+len(marker)+len(strconv.Itoa(line))+2 <= budget {
			continue
		}
		match := strings.Index(ln, phrase)
		if match < 0 {
			continue
		}
		prefix := marker + strconv.Itoa(line) + ": @" + strconv.Itoa(base+match) + ": "
		avail := budget - len(prefix) - 2*len(ellipsis)
		start := max(0, min(len(ln)-avail, match-max(0, avail-len(phrase))/2))
		end := min(len(ln), start+avail)
		for start < match && !utf8.RuneStart(ln[start]) {
			start++
		}
		for end > start && end < len(ln) && !utf8.RuneStart(ln[end]) {
			end--
		}
		if start > 0 {
			prefix += ellipsis
		}
		excerpt := prefix + ln[start:end]
		if end < len(ln) {
			excerpt += ellipsis
		}
		return excerpt
	}
	return ""
}
