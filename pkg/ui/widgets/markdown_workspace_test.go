package widgets

import (
	"strings"
	"testing"

	"m31labs.dev/fluffyui/compositor"
	"m31labs.dev/fluffyui/markdown"
)

func markdownSpanText(spans []markdown.StyledSpan) string {
	var out strings.Builder
	for _, span := range spans {
		out.WriteString(span.Text)
	}
	return out.String()
}

func compactTexts(spans []markdown.StyledSpan) (string, []markdown.StyledSpan) {
	out := compactMarkdownTableSpans(spans)
	return markdownSpanText(out), out
}

func TestCompactMarkdownTableSpans_MixedStyleAndUnicode(t *testing.T) {
	plain := compositor.DefaultStyle()
	bold := plain.WithBold(true)
	spans := []markdown.StyledSpan{{Text: "│ ", Style: plain}, {Text: " café ", Style: bold}, {Text: "日本 ", Style: plain}, {Text: "│", Style: plain}}
	if !isMarkdownTableRow(spans) {
		t.Fatal("expected table row")
	}
	text, out := compactTexts(spans)
	if text != "│ café 日本│" {
		t.Fatalf("got %q want %q", text, "│ café 日本│")
	}
	if len(out) != 3 {
		t.Fatalf("unexpected spans %+v", out)
	}
	if out[1].Text != " café " || !out[1].Style.Equal(bold) {
		t.Fatalf("middle span = %+v, want bold %q", out[1], " café ")
	}
}

func TestCompactMarkdownTableSpans_BorderRow(t *testing.T) {
	plain := compositor.DefaultStyle()
	spans := []markdown.StyledSpan{{Text: "├─", Style: plain}, {Text: "──┼──┤", Style: plain}}
	text, _ := compactTexts(spans)
	if text != "├─┼┤" {
		t.Fatalf("got %q want %q", text, "├─┼┤")
	}
}

func TestCompactMarkdownTableSpans_EmptyAndNoTable(t *testing.T) {
	plain := compositor.DefaultStyle()
	if isMarkdownTableRow(nil) || isMarkdownTableRow([]markdown.StyledSpan{{Text: "", Style: plain}}) {
		t.Fatal("empty should not be table")
	}
	if got := compactMarkdownTableSpans(nil); len(got) != 0 {
		t.Fatalf("nil got %+v", got)
	}
	if got := compactMarkdownTableSpans([]markdown.StyledSpan{}); len(got) != 0 {
		t.Fatalf("empty got %+v", got)
	}
	spans := []markdown.StyledSpan{{Text: "hello ", Style: plain}}
	if isMarkdownTableRow(spans) {
		t.Fatal("plain should not be table")
	}
	text, _ := compactTexts(spans)
	if text != "hello " {
		t.Fatalf("got %q", text)
	}
}

func TestCompactMarkdownTableSpans_SplitSpanAdjacency(t *testing.T) {
	plain := compositor.DefaultStyle()
	bold := plain.WithBold(true)
	cases := []struct {
		name  string
		spans []markdown.StyledSpan
		want  string
	}{
		{"padding split before cell across empty span", []markdown.StyledSpan{{Text: "│", Style: plain}, {Text: "", Style: bold}, {Text: " x ", Style: plain}, {Text: "", Style: bold}, {Text: "│", Style: plain}}, "│x│"},
		{"marker split from padding", []markdown.StyledSpan{{Text: "│ ", Style: plain}, {Text: "a", Style: bold}, {Text: " │", Style: plain}}, "│a│"},
		{"padding at end of span before marker in next", []markdown.StyledSpan{{Text: "│ a ", Style: plain}, {Text: "│", Style: bold}}, "│a│"},
		{"unicode split", []markdown.StyledSpan{{Text: "│ ", Style: plain}, {Text: "日", Style: bold}, {Text: "本 ", Style: bold}, {Text: "│", Style: plain}}, "│日本│"},
		{"inner spaces preserved", []markdown.StyledSpan{{Text: "│ a b │", Style: plain}}, "│a b│"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text, _ := compactTexts(tc.spans)
			if text != tc.want {
				t.Fatalf("got %q want %q", text, tc.want)
			}
		})
	}
}

func TestPrepareMarkdownForWorkspace_TableAndCode(t *testing.T) {
	plain := compositor.DefaultStyle()
	lines := []markdown.StyledLine{{Spans: []markdown.StyledSpan{{Text: "│ a │", Style: plain}}}, {IsCode: true, Spans: []markdown.StyledSpan{{Text: "│ a │", Style: plain}}}}
	out := prepareMarkdownForWorkspace(lines)
	if got := out[0].Spans[0].Text; got != "│a│" {
		t.Fatalf("table got %q", got)
	}
	if got := out[1].Spans[0].Text; got != "│ a │" {
		t.Fatalf("code got %q", got)
	}
}

func BenchmarkCompactMarkdownTableSpans(b *testing.B) {
	plain := compositor.DefaultStyle()
	bold := plain.WithBold(true)
	cell := strings.Repeat("x", 4096)
	spans := []markdown.StyledSpan{{Text: "│ ", Style: plain}, {Text: cell, Style: bold}, {Text: " │", Style: plain}}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = compactMarkdownTableSpans(spans)
	}
}
