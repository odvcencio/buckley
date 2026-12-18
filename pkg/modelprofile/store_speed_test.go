package modelprofile

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestMemoryStore_LatestMatchesListOrdering(t *testing.T) {
	store := NewMemoryStore()
	ctx := context.Background()
	measured := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	profiles := []Profile{
		{ModelID: "model", Version: "later", MeasuredAt: measured.Add(time.Hour)},
		{ModelID: "model", Version: "z-tie", MeasuredAt: measured},
		{ModelID: "model", Version: "a-tie", MeasuredAt: measured},
		{ModelID: "other", Version: "unrelated", MeasuredAt: measured.Add(2 * time.Hour)},
	}
	for _, profile := range profiles {
		if err := store.Put(ctx, profile); err != nil {
			t.Fatal(err)
		}
	}
	list, err := store.List(ctx, " model ")
	if err != nil {
		t.Fatal(err)
	}
	latest, ok, err := store.Latest(ctx, " model ")
	if err != nil || !ok {
		t.Fatalf("Latest() = (%v, %v, %v)", latest, ok, err)
	}
	if len(list) == 0 || latest.Version != list[len(list)-1].Version {
		t.Fatalf("Latest version %q does not match List ordering", latest.Version)
	}
	if _, ok, err := store.Latest(ctx, "absent"); err != nil || ok {
		t.Fatalf("Latest(absent) = (%v, %v)", ok, err)
	}
}

func TestMemoryStore_LatestConcurrentWrites(t *testing.T) {
	store := NewMemoryStore()
	ctx := context.Background()
	const writers = 8
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			profile := Profile{ModelID: "model", Version: fmt.Sprintf("v%d", i), MeasuredAt: time.Unix(int64(i), 0)}
			if err := store.Put(ctx, profile); err != nil {
				t.Errorf("Put(): %v", err)
			}
			if _, _, err := store.Latest(ctx, "model"); err != nil {
				t.Errorf("Latest(): %v", err)
			}
		}(i)
	}
	wg.Wait()
	latest, ok, err := store.Latest(ctx, "model")
	if err != nil || !ok || latest.Version != "v7" {
		t.Fatalf("Latest() = (%q, %v, %v), want v7", latest.Version, ok, err)
	}
}
