package embeddings

import "testing"

func TestVectorIndexSearchFiltered_BoundedLimitTieBreak(t *testing.T) {
	v := NewVectorIndex()
	v.entries = []VectorEntry{
		{ID: "c", Vector: []float32{0, 1}},
		{ID: "b", Vector: []float32{1, 0}},
		{ID: "a", Vector: []float32{1, 0}},
		{ID: "d", Vector: []float32{-1, 0}},
	}
	full := v.Search([]float64{1, 0}, 0)
	got := v.Search([]float64{1, 0}, 2)
	if len(got) != 2 || len(full) != 4 {
		t.Fatalf("bounded=%v full len=%d", got, len(full))
	}
	if got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("bounded order = %s,%s want a,b; full=%v", got[0].ID, got[1].ID, full)
	}
	if got[0].Similarity != full[0].Similarity || got[1].ID != full[1].ID {
		t.Fatalf("bounded %v != prefix of full %v", got, full)
	}
}
