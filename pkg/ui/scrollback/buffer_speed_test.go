package scrollback

import (
	"reflect"
	"testing"
)

func TestBuffer_TargetReplacementSearchMatchesPreserved(t *testing.T) {
	b := NewBuffer(80, 10)
	b.AppendLine("outside needle", LineStyle{}, "user")
	b.AppendTargetMessage(1, []Line{{Content: "old needle"}, {Content: "needle old"}})
	b.AppendLine("after needle", LineStyle{}, "assistant")
	if got := b.Search("needle"); got != 4 {
		t.Fatalf("initial matches = %d, want 4", got)
	}
	b.ScrollToTop()
	b.StartSelection(0, 0)
	b.UpdateSelection(0, 6)

	if !b.ReplaceTargetMessage(1, []Line{{Content: "new needle"}, {Content: "again needle"}}) {
		t.Fatal("replacement failed")
	}
	want := []Position{{Line: 0, Column: 8}, {Line: 1, Column: 4}, {Line: 2, Column: 6}, {Line: 3, Column: 6}}
	if !reflect.DeepEqual(b.searchMatches, want) {
		t.Fatalf("matches = %#v, want %#v", b.searchMatches, want)
	}
	if !b.HasSelection() {
		t.Fatal("selection on unchanged line was lost")
	}
	if got := b.Search("needle"); !reflect.DeepEqual(b.searchMatches, want) || got != len(want) {
		t.Fatalf("rebuilt matches = %#v, count %d", b.searchMatches, got)
	}
}

func TestBuffer_TargetReplacementSearchMatchesAfterEviction(t *testing.T) {
	b := NewBuffer(80, 10)
	b.SetMaxLines(3)
	b.AppendLine("needle old", LineStyle{}, "user")
	b.AppendTargetMessage(1, []Line{{Content: "needle target"}})
	b.AppendLine("needle after", LineStyle{}, "assistant")
	b.Search("needle")
	if !b.ReplaceTargetMessage(1, []Line{{Content: "needle one"}, {Content: "needle two"}}) {
		t.Fatal("replacement failed")
	}
	want := []Position{{Line: 0, Column: 0}, {Line: 1, Column: 0}, {Line: 2, Column: 0}}
	if !reflect.DeepEqual(b.searchMatches, want) {
		t.Fatalf("matches = %#v, want %#v", b.searchMatches, want)
	}
}

func TestBuffer_ActiveSearchAfterMixedEdits(t *testing.T) {
	b := NewBuffer(12, 5)
	b.AppendLine("needle", LineStyle{}, "user")
	b.AppendTargetMessage(1, []Line{{Content: "old needle"}})
	b.Search("NEEDLE")
	b.AppendLine("later", LineStyle{}, "assistant")
	b.AppendText(" needle")
	b.ReplaceTargetMessage(1, []Line{{Content: "needle needle wrapped"}, {Content: "tail"}})
	if !b.NextMatch() {
		t.Fatal("next match missing")
	}
	if current, total := b.SearchMatches(); current != 2 || total != 4 {
		t.Fatalf("search navigation = %d/%d", current, total)
	}
	b.InsertTargetMessageBefore(2, 1, []Line{{Content: "new needle"}})
	b.ReplaceLastMessage([]Line{{Content: "changed needle needle"}})
	b.ReplaceTargetMessage(1, []Line{{Content: "shorter"}})
	got := b.searchMatches
	b.Search("NEEDLE")
	if !reflect.DeepEqual(got, b.searchMatches) || len(got) != 4 {
		t.Fatalf("incremental = %v, full search = %v", got, b.searchMatches)
	}

	b.Search("K")
	if got := b.getSearchHighlights(0, 0, "界kK"); !reflect.DeepEqual(got, []int{1, 2}) {
		t.Fatalf("highlight columns = %v", got)
	}
}

func BenchmarkBuffer_TargetReplacementActiveSearch(b *testing.B) {
	for _, query := range []string{"match", "absent"} {
		b.Run(query, func(b *testing.B) {
			buffer := NewBuffer(80, 24)
			for range 9000 {
				buffer.AppendLine("match retained content", LineStyle{}, "user")
			}
			buffer.AppendTargetMessage(1, []Line{{Content: "stream"}})
			buffer.Search(query)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				buffer.ReplaceTargetMessage(1, []Line{{Content: "stream match"}})
			}
		})
	}
}
