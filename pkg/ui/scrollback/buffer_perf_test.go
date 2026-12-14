package scrollback

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// buildPerfTestBuffer builds a 2,000-line buffer at a narrow width so that
// many lines wrap to multiple rows.
func buildPerfTestBuffer(tb testing.TB) *Buffer {
	tb.Helper()

	buf := NewBuffer(20, 24)
	for i := 0; i < 2000; i++ {
		content := fmt.Sprintf("line-%04d %s", i, strings.Repeat("word ", i%5))
		buf.AppendLine(content, LineStyle{}, "user")
	}
	return buf
}

// referenceVisibleLines is the original row-by-row algorithm: it walks every
// wrapped row and keeps those inside the range. visibleLines must match it
// exactly while skipping whole lines before the range.
func referenceVisibleLines(b *Buffer, rows visibleRowRange) []VisibleLine {
	var lines []VisibleLine
	rowIndex := 0

	for lineIdx, line := range b.lines {
		for wrapIdx, wrapped := range line.Wrapped {
			if rows.contains(rowIndex) {
				lines = append(lines, b.visibleLine(lineIdx, line, wrapIdx, wrapped, rowIndex-rows.start))
			}
			rowIndex++
			if rowIndex >= rows.end {
				return lines
			}
		}
	}

	return lines
}

// referenceSearchHighlights reproduces the pre-optimization highlight
// computation (lower-casing the query on every call, advancing by one byte
// after each match so overlapping matches are reported).
func referenceSearchHighlights(query, content string) []int {
	if query == "" {
		return nil
	}

	var highlights []int
	queryLower := strings.ToLower(query)
	contentLower := strings.ToLower(content)

	offset := 0
	for {
		idx := strings.Index(contentLower[offset:], queryLower)
		if idx == -1 {
			break
		}
		highlights = append(highlights, offset+idx)
		offset += idx + 1
	}

	return highlights
}

func TestBuffer_VisibleLinesExactParity(t *testing.T) {
	buf := buildPerfTestBuffer(t)
	total := buf.RowCount()
	if total <= 2000 {
		t.Fatalf("RowCount() = %d, want > 2000 so the buffer is multi-wrap", total)
	}
	if got := buf.LineCount(); got != 2000 {
		t.Fatalf("LineCount() = %d, want 2000", got)
	}

	// Find a wrapped line near the middle to exercise a range that starts
	// in the middle of a line (partial skip) as well as on a line boundary
	// (whole-line skip).
	middleBoundary := -1
	rowIndex := 0
	for _, line := range buf.lines {
		if rowIndex >= total/2 && len(line.Wrapped) >= 2 {
			middleBoundary = rowIndex
			break
		}
		rowIndex += len(line.Wrapped)
	}
	if middleBoundary < 0 {
		t.Fatalf("no multi-wrap line found near row %d of %d", total/2, total)
	}

	const viewHeight = 24
	cases := []struct {
		name string
		rows visibleRowRange
	}{
		{"top", visibleRowRange{start: 0, end: viewHeight}},
		{"middleBoundary", visibleRowRange{start: middleBoundary, end: middleBoundary + viewHeight}},
		{"middlePartialLine", visibleRowRange{start: middleBoundary + 1, end: middleBoundary + 1 + viewHeight}},
		{"bottom", visibleRowRange{start: total - viewHeight, end: total}},
		{"pastEnd", visibleRowRange{start: total + 10, end: total + 10 + viewHeight}},
		{"emptyRange", visibleRowRange{start: 5, end: 5}},
		{"invertedRange", visibleRowRange{start: 10, end: 5}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := buf.visibleLines(tc.rows)
			want := referenceVisibleLines(buf, tc.rows)

			if len(got) != len(want) {
				t.Fatalf("visibleLines(%+v) returned %d lines, want %d", tc.rows, len(got), len(want))
			}
			if len(got) == 0 {
				return
			}
			if !reflect.DeepEqual(got, want) {
				for i := range want {
					if !reflect.DeepEqual(got[i], want[i]) {
						t.Fatalf("visibleLines(%+v)[%d] = %+v, want %+v", tc.rows, i, got[i], want[i])
					}
				}
				t.Fatalf("visibleLines(%+v) mismatch", tc.rows)
			}
			for i, vl := range got {
				if vl.RowIndex != i {
					t.Errorf("line %d: RowIndex = %d, want %d", i, vl.RowIndex, i)
				}
				if i > 0 && vl.LineIndex < got[i-1].LineIndex {
					t.Errorf("line %d: LineIndex = %d goes backwards from %d", i, vl.LineIndex, got[i-1].LineIndex)
				}
			}
		})
	}

	// The public API must agree at the top and bottom of the buffer.
	buf.ScrollToTop()
	if got, want := buf.GetVisibleLines(), referenceVisibleLines(buf, visibleRowRange{start: 0, end: viewHeight}); !reflect.DeepEqual(got, want) {
		t.Errorf("GetVisibleLines() at top does not match reference (%d lines)", len(got))
	}

	buf.ScrollToBottom()
	bottom := visibleRowRange{start: total - viewHeight, end: total}
	if got, want := buf.GetVisibleLines(), referenceVisibleLines(buf, bottom); !reflect.DeepEqual(got, want) {
		t.Errorf("GetVisibleLines() at bottom does not match reference (%d lines)", len(got))
	}
}

func TestBuffer_SearchHighlightParity(t *testing.T) {
	buf := NewBuffer(80, 24)
	buf.AppendLine("Hello HELLO hello HeLLo", LineStyle{}, "user")
	buf.AppendLine("World world WORLD", LineStyle{}, "user")
	buf.AppendLine("aaa", LineStyle{}, "user")
	buf.AppendLine("HELLOhello", LineStyle{}, "user")

	assertHighlights := func(t *testing.T, lines []VisibleLine, want [][]int) {
		t.Helper()
		if len(lines) != len(want) {
			t.Fatalf("got %d visible lines, want %d", len(lines), len(want))
		}
		for i, w := range want {
			if !reflect.DeepEqual(lines[i].SearchHighlights, w) {
				t.Errorf("line %d highlights = %v, want %v", i, lines[i].SearchHighlights, w)
			}
		}
	}

	// Case-insensitive matching: every casing of "hello" is highlighted.
	if count := buf.Search("hello"); count != 6 {
		t.Errorf("Search(hello) = %d matches, want 6", count)
	}
	if buf.searchQueryLower != "hello" {
		t.Errorf("searchQueryLower = %q, want %q", buf.searchQueryLower, "hello")
	}
	assertHighlights(t, buf.GetVisibleLines(), [][]int{
		{0, 6, 12, 18},
		nil,
		nil,
		{0, 5},
	})

	// Updating the query keeps the cached lowercase form in sync.
	if count := buf.Search("WORLD"); count != 3 {
		t.Errorf("Search(WORLD) = %d matches, want 3", count)
	}
	if buf.searchQueryLower != "world" {
		t.Errorf("searchQueryLower = %q, want %q", buf.searchQueryLower, "world")
	}
	assertHighlights(t, buf.GetVisibleLines(), [][]int{
		nil,
		{0, 6, 12},
		nil,
		nil,
	})

	if count := buf.Search("wOrLd"); count != 3 {
		t.Errorf("Search(wOrLd) = %d matches, want 3", count)
	}
	if buf.searchQueryLower != "world" {
		t.Errorf("searchQueryLower = %q, want %q", buf.searchQueryLower, "world")
	}
	assertHighlights(t, buf.GetVisibleLines(), [][]int{
		nil,
		{0, 6, 12},
		nil,
		nil,
	})

	// Highlights advance by one byte per match (preserved stride), so
	// "aa" produces overlapping highlights on "aaa".
	buf.Search("aa")
	assertHighlights(t, buf.GetVisibleLines(), [][]int{
		nil,
		nil,
		{0, 1},
		nil,
	})

	// Direct parity against the reference computation for a matrix of
	// queries and contents.
	contents := []string{"Hello HELLO hello", "aaa", "aaaa", "World world WORLD", "", "no match", "HELLOhello"}
	for _, query := range []string{"hello", "HELLO", "HeLLo", "aa", "a", "world", ""} {
		buf.Search(query)
		if buf.searchQueryLower != strings.ToLower(query) {
			t.Errorf("after Search(%q): searchQueryLower = %q, want %q", query, buf.searchQueryLower, strings.ToLower(query))
		}
		for _, content := range contents {
			got := buf.getSearchHighlights(0, 0, content)
			want := referenceSearchHighlights(query, content)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("getSearchHighlights(query=%q, content=%q) = %v, want %v", query, content, got, want)
			}
		}
	}

	// Clear resets both the query and its cached lowercase form, and new
	// content is not highlighted until a new search runs.
	buf.Search("hello")
	buf.Clear()
	if buf.searchQuery != "" || buf.searchQueryLower != "" {
		t.Errorf("after Clear: searchQuery=%q searchQueryLower=%q, want both empty", buf.searchQuery, buf.searchQueryLower)
	}
	if got := buf.getSearchHighlights(0, 0, "Hello hello"); got != nil {
		t.Errorf("getSearchHighlights after Clear = %v, want nil", got)
	}

	buf.AppendLine("Hello again hello", LineStyle{}, "user")
	lines := buf.GetVisibleLines()
	if len(lines) != 1 {
		t.Fatalf("after Clear+AppendLine: got %d visible lines, want 1", len(lines))
	}
	if lines[0].SearchHighlights != nil {
		t.Errorf("highlights before new search = %v, want nil", lines[0].SearchHighlights)
	}

	buf.Search("HELLO")
	if buf.searchQueryLower != "hello" {
		t.Errorf("after Search(HELLO): searchQueryLower = %q, want %q", buf.searchQueryLower, "hello")
	}
	assertHighlights(t, buf.GetVisibleLines(), [][]int{{0, 12}})
}

func TestBuffer_AppendTextEmptyNoOp(t *testing.T) {
	t.Run("empty buffer", func(t *testing.T) {
		buf := NewBuffer(80, 24)
		buf.AppendText("")

		if buf.LineCount() != 0 {
			t.Errorf("LineCount() = %d, want 0", buf.LineCount())
		}
		if buf.RowCount() != 0 {
			t.Errorf("RowCount() = %d, want 0", buf.RowCount())
		}
		if lines := buf.GetVisibleLines(); len(lines) != 0 {
			t.Errorf("GetVisibleLines() = %d lines, want 0", len(lines))
		}
	})

	t.Run("existing line unchanged", func(t *testing.T) {
		buf := NewBuffer(80, 24)
		buf.AppendLine("Hello", LineStyle{}, "assistant")
		buf.AppendText(" World")

		before := buf.GetVisibleLines()
		lineCount, rowCount, retainedBytes := buf.LineCount(), buf.RowCount(), buf.bytes
		lastContent := buf.lines[len(buf.lines)-1].Content

		buf.AppendText("")
		buf.AppendText("")

		if got := buf.LineCount(); got != lineCount {
			t.Errorf("LineCount() = %d, want unchanged %d", got, lineCount)
		}
		if got := buf.RowCount(); got != rowCount {
			t.Errorf("RowCount() = %d, want unchanged %d", got, rowCount)
		}
		if buf.bytes != retainedBytes {
			t.Errorf("bytes = %d, want unchanged %d", buf.bytes, retainedBytes)
		}
		if got := buf.lines[len(buf.lines)-1].Content; got != lastContent {
			t.Errorf("last line content = %q, want unchanged %q", got, lastContent)
		}
		if after := buf.GetVisibleLines(); !reflect.DeepEqual(after, before) {
			t.Errorf("visible lines changed after AppendText(\"\"): got %+v, want %+v", after, before)
		}

		// Non-empty appends still work afterwards.
		buf.AppendText("!")
		lines := buf.GetVisibleLines()
		if len(lines) != 1 || lines[0].Content != "Hello World!" {
			t.Errorf("after AppendText(\"!\"): got %+v, want one line %q", lines, "Hello World!")
		}
	})

	t.Run("styled line unchanged", func(t *testing.T) {
		buf := NewBuffer(80, 24)
		buf.AppendStyledLine("styled", []Span{{Text: "styled"}}, nil, "assistant", false, "")

		before := buf.GetVisibleLines()
		buf.AppendText("")

		if after := buf.GetVisibleLines(); !reflect.DeepEqual(after, before) {
			t.Errorf("visible lines changed after AppendText(\"\"): got %+v, want %+v", after, before)
		}
	})

	t.Run("targeted last line unchanged", func(t *testing.T) {
		buf := NewBuffer(80, 24)
		buf.AppendTargetMessage(42, []Line{{Content: "targeted"}})

		before := buf.GetVisibleLines()
		buf.AppendText("")

		if after := buf.GetVisibleLines(); !reflect.DeepEqual(after, before) {
			t.Errorf("visible lines changed after AppendText(\"\"): got %+v, want %+v", after, before)
		}
	})
}

func BenchmarkBuffer_VisibleLinesBottom(b *testing.B) {
	buf := buildPerfTestBuffer(b)
	total := buf.RowCount()
	buf.ScrollToBottom()
	rows := visibleRowRange{start: total - buf.height, end: total}

	b.ReportAllocs()
	b.ResetTimer()

	var sink []VisibleLine
	for i := 0; i < b.N; i++ {
		sink = buf.visibleLines(rows)
	}
	_ = sink
}

func BenchmarkBuffer_SearchHighlights(b *testing.B) {
	buf := NewBuffer(80, 24)
	for i := 0; i < 2000; i++ {
		buf.AppendLine(fmt.Sprintf("Hello world hello %04d HELLO", i), LineStyle{}, "user")
	}
	buf.Search("hello")

	b.ReportAllocs()
	b.ResetTimer()

	sink := 0
	for i := 0; i < b.N; i++ {
		for _, line := range buf.GetVisibleLines() {
			sink += len(line.SearchHighlights)
		}
	}
	_ = sink
}
