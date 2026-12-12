package context

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var ignoredQueryWords = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "as": true, "at": true, "be": true, "by": true, "do": true, "does": true, "for": true, "from": true, "how": true, "i": true, "if": true, "in": true, "is": true, "it": true, "me": true, "of": true, "on": true, "or": true, "please": true, "show": true, "tell": true, "that": true, "the": true, "this": true, "to": true, "what": true, "when": true, "where": true, "which": true, "who": true, "why": true, "with": true, "you": true,
}

func splitPackTokens(s string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	runes := []rune(s)
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if unicode.IsUpper(r) && len(cur) > 0 {
			prev := cur[len(cur)-1]
			var next rune
			if i+1 < len(runes) {
				next = runes[i+1]
			}
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && next != 0 && unicode.IsLower(next)) {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return out
}

// PackSource deterministically selects lines from source relevant to query within budget bytes.
func PackSource(source, query string, budget int) (string, error) {
	return packSource(source, query, budget, false)
}

// PackSourceWithSpans allows query-centered excerpts on overlong lines.
// Each excerpt identifies the line and the zero-based byte offset of the match.
func PackSourceWithSpans(source, query string, budget int) (string, error) {
	return packSource(source, query, budget, true)
}

func packSource(source, query string, budget int, spans bool) (string, error) {
	if budget < 64 || budget > 65536 {
		return "", fmt.Errorf("context: budget %d outside 64..65536", budget)
	}
	if !utf8.ValidString(source) || !utf8.ValidString(query) {
		return "", fmt.Errorf("context: invalid utf8")
	}
	if strings.ContainsRune(source, '\x00') || strings.ContainsRune(query, '\x00') {
		return "", fmt.Errorf("context: NUL byte not allowed")
	}
	if strings.TrimSpace(source) == "" {
		return "", fmt.Errorf("context: empty source")
	}
	if strings.TrimSpace(query) == "" {
		return "", fmt.Errorf("context: empty query")
	}
	if len(source) > 1<<20 {
		return "", fmt.Errorf("context: source exceeds 1MiB")
	}
	if len(query) > 4096 {
		return "", fmt.Errorf("context: query exceeds 4096 bytes")
	}
	if len(source) <= budget {
		return source, nil
	}
	if spans {
		if excerpt := sourceSpan(source, strings.TrimSpace(query), budget); excerpt != "" {
			return excerpt, nil
		}
	}
	lines := strings.Split(source, "\n")
	qterms := map[string]bool{}
	for _, t := range splitPackTokens(query) {
		if !ignoredQueryWords[t] {
			qterms[t] = true
		}
	}
	n := float64(len(lines))
	scores := make([]float64, len(lines))
	matched := make([]bool, len(lines))
	hasDigit := make([]bool, len(lines))
	hasBoostWord := make([]bool, len(lines))
	boostWords := map[string]bool{"fail": true, "assert": true, "error": true, "panic": true, "fatal": true, "exception": true}
	postings := make(map[string][]int)
	lastSeen := make(map[string]int)
	for i, ln := range lines {
		for _, t := range splitPackTokens(ln) {
			if !hasDigit[i] {
				for _, r := range t {
					if unicode.IsDigit(r) {
						hasDigit[i] = true
						break
					}
				}
			}
			if boostWords[t] {
				hasBoostWord[i] = true
			}
			if !qterms[t] {
				continue
			}
			if prev, ok := lastSeen[t]; ok && prev == i {
				continue
			}
			lastSeen[t] = i
			postings[t] = append(postings[t], i)
		}
	}
	terms := make([]string, 0, len(postings))
	for t := range postings {
		terms = append(terms, t)
	}
	sort.Strings(terms)
	for _, t := range terms {
		list := postings[t]
		w := 1 + math.Log(1+n/(1+float64(len(list))))
		for _, i := range list {
			scores[i] += w
			matched[i] = true
		}
	}
	for i, ln := range lines {
		lower := strings.ToLower(ln)
		boost := 0.0
		if strings.Contains(lower, "const ") || strings.Contains(lower, "const\t") {
			boost += 0.5
		}
		if strings.Contains(lower, "case ") || strings.Contains(lower, "case\t") || strings.Contains(lower, "case:") {
			boost += 0.4
		}
		if (strings.Contains(lower, "for ") || strings.Contains(lower, "for\t") || strings.Contains(lower, "for(")) && hasDigit[i] {
			boost += 0.4
		}
		if strings.Contains(lower, "if ") || strings.Contains(lower, "if\t") || strings.Contains(lower, "if(") {
			boost += 0.3
		}
		if hasBoostWord[i] {
			boost += 0.4
		}
		trimmedLower := strings.TrimSpace(lower)
		isComment := strings.HasPrefix(trimmedLower, "//")
		if !isComment && hasDigit[i] && strings.Contains(ln, " = ") {
			boost += 1.0
		}
		if !isComment && hasDigit[i] && strings.HasPrefix(trimmedLower, "for ") && (qterms["loop"] || qterms["attempts"] || qterms["attempt"] || qterms["bound"]) {
			boost += 8.0
		}
		if boost > 0 {
			if matched[i] {
				scores[i] += scores[i] * boost
			} else {
				scores[i] += boost
			}
		}
	}
	base := append([]float64(nil), scores...)
	for i, ln := range lines {
		if !matched[i] {
			continue
		}
		// A switch label often needs the following return to answer the question.
		if j := i + 1; j < len(lines) && strings.HasPrefix(strings.TrimSpace(ln), "case ") && !strings.HasPrefix(strings.TrimSpace(lines[j]), "//") {
			scores[j] = max(scores[j], base[i])
		}
		for _, o := range []struct {
			delta  int
			factor float64
		}{{-1, 0.35}, {1, 0.35}, {2, 0.20}, {3, 0.10}} {
			j := i + o.delta
			if j >= 0 && j < len(lines) {
				if v := base[i]*o.factor + 0.01; v > scores[j] {
					scores[j] = v
				}
			}
		}
	}
	for i, ln := range lines {
		t := strings.TrimSpace(ln)
		if len(t) <= 120 && strings.Contains(t, "(") && strings.Contains(t, ")") && (strings.HasPrefix(t, "func ") || strings.HasPrefix(t, "func(")) {
			if scores[i] < 0.25 {
				scores[i] = 0.25
			}
			break
		}
	}
	for i, ln := range lines {
		if strings.TrimSpace(ln) != "" && scores[i] == 0 {
			scores[i] = 0.01
		}
	}
	var cand []int
	for i := range lines {
		if strings.TrimSpace(lines[i]) != "" {
			cand = append(cand, i)
		}
	}
	sort.Slice(cand, func(a, b int) bool {
		if scores[cand[a]] != scores[cand[b]] {
			return scores[cand[a]] > scores[cand[b]]
		}
		return cand[a] < cand[b]
	})
	const marker = "[excerpt]\n"
	used := len(marker)
	var chosen []int
	for _, i := range cand {
		prefix := strconv.Itoa(i+1) + ": "
		cost := len(prefix) + len(lines[i])
		add := cost
		if len(chosen) > 0 {
			add++
		}
		if used+add <= budget {
			chosen = append(chosen, i)
			used += add
		}
	}
	if len(chosen) == 0 {
		return "", fmt.Errorf("context: no line fits budget")
	}
	sort.Ints(chosen)
	var b strings.Builder
	b.WriteString(marker)
	for k, i := range chosen {
		if k > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(strconv.Itoa(i + 1))
		b.WriteString(": ")
		b.WriteString(lines[i])
	}
	out := b.String()
	if len(out) > budget {
		return "", fmt.Errorf("context: excerpt exceeds budget")
	}
	return out, nil
}
