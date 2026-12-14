package storage

import (
	"context"
	"path/filepath"
	"testing"
)

func TestNewStoreSQLitePragmas(t *testing.T) {
	store, err := New(filepath.Join(t.TempDir(), "buckley.db"))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	conn, err := store.DB().Conn(ctx)
	if err != nil {
		t.Fatalf("acquire pinned connection: %v", err)
	}
	defer func() { _ = conn.Close() }()

	tests := []struct {
		name   string
		pragma string
		want   int64
	}{
		{name: "synchronous NORMAL", pragma: "PRAGMA synchronous", want: 1},
		{name: "temp_store MEMORY", pragma: "PRAGMA temp_store", want: 2},
		{name: "cache_size", pragma: "PRAGMA cache_size", want: -32000},
		{name: "foreign_keys", pragma: "PRAGMA foreign_keys", want: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got int64
			if err := conn.QueryRowContext(ctx, tc.pragma).Scan(&got); err != nil {
				t.Fatalf("%s: %v", tc.pragma, err)
			}
			if got != tc.want {
				t.Fatalf("%s = %d, want %d", tc.pragma, got, tc.want)
			}
		})
	}
}
