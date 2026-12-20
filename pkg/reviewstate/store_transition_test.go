package reviewstate

import (
	"context"
	"strings"
	"testing"
)

func TestSaveReview_TransitionCommits(t *testing.T) {
	store, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := store.SaveReview(ctx, ReviewRecord{ID: "prior", Repository: "org/repo", PRNumber: 7}, []Finding{{ID: "finding", Status: FindingStatusOpen}}); err != nil {
		t.Fatal(err)
	}

	err = store.SaveReview(ctx, ReviewRecord{ID: "next", Repository: "org/repo", PRNumber: 7}, nil, FindingTransition{
		FindingID: "finding", OldStatus: FindingStatusOpen, NewStatus: FindingStatusResolved, ResolvedInSHA: "head2",
	})
	if err != nil {
		t.Fatalf("SaveReview transition: %v", err)
	}
	finding, err := store.GetFinding(ctx, "finding")
	if err != nil {
		t.Fatal(err)
	}
	if finding.Status != FindingStatusResolved || finding.ResolvedInSHA != "head2" {
		t.Fatalf("unexpected transitioned finding: %+v", finding)
	}
	if _, _, err := store.GetReview(ctx, "next"); err != nil {
		t.Fatalf("transition review was not committed: %v", err)
	}
}

func TestSaveReview_TransitionZeroRowsRollsBack(t *testing.T) {
	for _, tc := range []struct {
		name       string
		findingID  string
		oldStatus  string
	}{
		{name: "missing finding", findingID: "missing", oldStatus: FindingStatusOpen},
		{name: "mismatched old status", findingID: "finding", oldStatus: FindingStatusResolved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			ctx := context.Background()
			if err := store.SaveReview(ctx, ReviewRecord{ID: "prior", Repository: "org/repo", PRNumber: 7}, []Finding{{ID: "finding", Status: FindingStatusOpen}}); err != nil {
				t.Fatal(err)
			}
			err = store.SaveReview(ctx, ReviewRecord{ID: "rolled-back", Repository: "org/repo", PRNumber: 7}, nil, FindingTransition{
				FindingID: tc.findingID, OldStatus: tc.oldStatus, NewStatus: FindingStatusResolved,
			})
			if err == nil || !strings.Contains(err.Error(), "affected 0 rows") {
				t.Fatalf("expected zero-rows transition error, got %v", err)
			}
			if _, _, err := store.GetReview(ctx, "rolled-back"); err == nil {
				t.Fatal("review transaction was not rolled back")
			}
			finding, err := store.GetFinding(ctx, "finding")
			if err != nil {
				t.Fatal(err)
			}
			if finding.Status != FindingStatusOpen {
				t.Fatalf("finding status changed despite rollback: %q", finding.Status)
			}
		})
	}
}
