package context

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

var spanPrefixRe = regexp.MustCompile(`^\[excerpt\]\n(\d+): @(\d+): `)

func parseSpan(t *testing.T, out string) (line, offset int) {
	t.Helper()
	m := spanPrefixRe.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("output lacks span prefix: %q", out)
	}
	line, _ = strconv.Atoi(m[1])
	offset, _ = strconv.Atoi(m[2])
	return line, offset
}

func TestPackSourceWithSpans_MultipleFilesCorrectedValue(t *testing.T) {
	oldLine := "// file a.go const limit=10 // old value for the request handler retry budget"
	var long strings.Builder
	long.WriteString("// file b.go const limit=42 // corrected value for the request handler")
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&long, " padding%d=%s", i, strings.Repeat("x", 20))
	}
	long.WriteString(" final limit=42 corrected")
	for i := 30; i < 60; i++ {
		fmt.Fprintf(&long, " tail%d=%s", i, strings.Repeat("y", 20))
	}
	source := oldLine + "\n" + long.String() + "\n// file c.go done\n"
	query := "limit=42 corrected"
	wantOffset := strings.Index(source, query)
	if wantOffset < 0 {
		t.Fatal("fixture missing query")
	}
	wantLine := strings.Count(source[:wantOffset], "\n") + 1
	for _, budget := range []int{100, 450, 900} {
		out, err := PackSourceWithSpans(source, query, budget)
		if err != nil {
			t.Fatalf("budget %d: %v", budget, err)
		}
		if len(out) > budget || !utf8.ValidString(out) {
			t.Fatalf("budget %d: %d exceeds cap", budget, len(out))
		}
		if !strings.Contains(out, query) {
			t.Fatalf("budget %d: missing corrected phrase: %q", budget, out)
		}
		gotLine, gotOffset := parseSpan(t, out)
		if gotLine != wantLine || gotOffset != wantOffset {
			t.Errorf("budget %d: span %d:@%d want %d:@%d", budget, gotLine, gotOffset, wantLine, wantOffset)
		}
		if source[gotOffset:gotOffset+len(query)] != query {
			t.Errorf("budget %d: offset does not point at corrected value", budget)
		}
	}
}

func BenchmarkPackSourceWithSpans_1MiBExactMiddle(b *testing.B) {
	const phrase = "needle"
	source := strings.Repeat("x", 1<<19) + phrase + strings.Repeat("y", (1<<19)-len(phrase))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, err := PackSourceWithSpans(source, phrase, 900)
		if err != nil {
			b.Fatal(err)
		}
		if !strings.Contains(out, phrase) || len(out) > 900 {
			b.Fatalf("bad output len=%d", len(out))
		}
	}
}
