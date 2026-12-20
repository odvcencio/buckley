package main

import (
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func createMinimalSQLiteDB(t *testing.T, path string) {
	t.Helper()
	dsn := (&url.URL{Scheme: "file", Path: path}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE t(id INTEGER PRIMARY KEY); INSERT INTO t VALUES (1);`); err != nil {
		_ = db.Close()
		t.Fatalf("exec sqlite: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}
}

func TestRunDBRestore_MoveAndRollbackSidecars(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "buckley.db")
	backupPath := dbPath + ".bak.1"

	if err := os.WriteFile(dbPath, []byte("db-bytes"), 0o600); err != nil {
		t.Fatalf("write db: %v", err)
	}
	if err := os.WriteFile(dbPath+"-wal", []byte("wal-bytes"), 0o600); err != nil {
		t.Fatalf("write wal: %v", err)
	}
	if err := os.WriteFile(dbPath+"-shm", []byte("shm-bytes"), 0o600); err != nil {
		t.Fatalf("write shm: %v", err)
	}

	moved, err := moveDBWithSidecars(dbPath, backupPath)
	if err != nil {
		t.Fatalf("moveDBWithSidecars: %v", err)
	}
	if len(moved) != 2 {
		t.Fatalf("expected 2 moved sidecars, got %v", moved)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if _, err := os.Stat(backupPath + suffix); err != nil {
			t.Fatalf("expected backup%s to exist: %v", suffix, err)
		}
		if _, err := os.Stat(dbPath + suffix); !os.IsNotExist(err) {
			t.Fatalf("expected db%s to be moved away, err=%v", suffix, err)
		}
	}

	if err := restoreDBWithSidecars(dbPath, backupPath, moved); err != nil {
		t.Fatalf("restoreDBWithSidecars: %v", err)
	}
	for suffix, want := range map[string]string{"": "db-bytes", "-wal": "wal-bytes", "-shm": "shm-bytes"} {
		got, err := os.ReadFile(dbPath + suffix)
		if err != nil || string(got) != want {
			t.Fatalf("restored db%s = %q err=%v, want %q", suffix, string(got), err, want)
		}
	}

	// End-to-end restore replaces DB cleanly and removes active sidecars.
	dbPath2 := filepath.Join(dir, "real.db")
	inPath := filepath.Join(dir, "backup.db")
	createMinimalSQLiteDB(t, dbPath2)
	createMinimalSQLiteDB(t, inPath)
	if err := runDBRestore([]string{"--db", dbPath2, "--in", inPath, "--force"}); err != nil {
		t.Fatalf("runDBRestore: %v", err)
	}
	if _, err := os.Stat(dbPath2 + "-wal"); !os.IsNotExist(err) {
		t.Fatalf("expected active -wal absent after restore, err=%v", err)
	}
	if _, err := os.Stat(dbPath2 + "-shm"); !os.IsNotExist(err) {
		t.Fatalf("expected active -shm absent after restore, err=%v", err)
	}
}
