package reviewstate

import (
	"path/filepath"
	"testing"
	"time"
)

func TestCountFindingsByReview_OnlyListedPage(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "reviews.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	now := time.Now().UTC()
	for _, id := range []string{"older", "mixed", "empty", "newer"} {
		findings := []Finding{{Title: "first", Status: FindingStatusOpen}, {Title: "second", Status: FindingStatusDismissed}}
		if id == "empty" {
			findings = nil
		}
		if err := store.SaveReview(t.Context(), ReviewRecord{ID: id, Repository: "repo", CreatedAt: now}, findings); err != nil {
			t.Fatal(err)
		}
	}
	page, err := store.ListReviews(t.Context(), ReviewFilter{Repository: "repo", Limit: 2, Offset: 1})
	if err != nil || len(page) != 2 || page[0].ID != "empty" || page[1].ID != "mixed" {
		t.Fatalf("reviews %+v, err %v", page, err)
	}
	counts, err := store.CountFindingsByReview(t.Context(), page)
	if err != nil || len(counts) != 1 || counts["empty"] != (FindingCounts{}) || counts["mixed"] != (FindingCounts{Open: 1, Total: 2}) {
		t.Fatalf("counts %+v, err %v", counts, err)
	}
}
