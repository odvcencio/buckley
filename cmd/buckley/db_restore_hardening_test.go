package main

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureSQLiteDBNotInUse_RejectsLockedDB(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "live.db")
	dsn := (&url.URL{Scheme: "file", Path: dbPath, RawQuery: "_pragma=busy_timeout(0)"}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	if _, err := db.Exec("CREATE TABLE t (id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(context.Background(), "BEGIN EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(context.Background(), "ROLLBACK")

	if err := ensureSQLiteDBNotInUse(dbPath); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("expected destination in-use error, got %v", err)
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("live db should remain untouched: %v", err)
	}
}
