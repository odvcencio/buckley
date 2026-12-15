package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/storage"
)

func TestDBBackupAndRestore(t *testing.T) {
	tmpDir := t.TempDir()

	dbPath := filepath.Join(tmpDir, "buckley.db")
	store, err := storage.New(dbPath)
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	_ = store.Close()

	backupPath := filepath.Join(tmpDir, "backup", "buckley.backup.db")
	if err := runDBBackup([]string{"--db", dbPath, "--out", backupPath}); err != nil {
		t.Fatalf("runDBBackup: %v", err)
	}
	if _, err := os.Stat(backupPath); err != nil {
		t.Fatalf("expected backup to exist: %v", err)
	}

	restorePath := filepath.Join(tmpDir, "restore", "buckley.db")
	if err := runDBRestore([]string{"--db", restorePath, "--in", backupPath}); err != nil {
		t.Fatalf("runDBRestore: %v", err)
	}
	if _, err := os.Stat(restorePath); err != nil {
		t.Fatalf("expected restored db to exist: %v", err)
	}

	// Destination exists should require --force.
	if err := runDBRestore([]string{"--db", restorePath, "--in", backupPath}); err == nil {
		t.Fatalf("expected restore to fail without --force when destination exists")
	}

	if err := runDBRestore([]string{"--db", restorePath, "--in", backupPath, "--force"}); err != nil {
		t.Fatalf("runDBRestore with --force: %v", err)
	}
	if _, err := os.Stat(restorePath); err != nil {
		t.Fatalf("expected restored db to exist after --force: %v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(restorePath))
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	foundBak := false
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "buckley.db.bak.") {
			foundBak = true
			break
		}
	}
	if !foundBak {
		t.Fatalf("expected .bak file in %s", filepath.Dir(restorePath))
	}
}

func TestDBRestoreRejectsCorruptInputLeavingExistingDBUntouched(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "buckley.db")
	store, err := storage.New(dbPath)
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	_ = store.Close()
	before, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read existing db: %v", err)
	}
	if len(before) == 0 {
		t.Fatal("existing db fixture is empty")
	}

	validHeader := []byte("SQLite format 3\x00")
	corruptPayload := append(append([]byte{}, validHeader...), bytes.Repeat([]byte{0xff}, 4096)...)
	cases := map[string][]byte{
		"not sqlite":         []byte("this is definitely not a sqlite database file"),
		"short":              []byte("SQLite"),
		"empty":              {},
		"header but corrupt": corruptPayload,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			corruptPath := filepath.Join(tmpDir, strings.ReplaceAll(name, " ", "_")+".db")
			if err := os.WriteFile(corruptPath, content, 0o600); err != nil {
				t.Fatalf("write corrupt input: %v", err)
			}
			if err := runDBRestore([]string{"--db", dbPath, "--in", corruptPath, "--force"}); err == nil {
				t.Fatal("expected corrupt restore input to be rejected")
			}
			after, err := os.ReadFile(dbPath)
			if err != nil {
				t.Fatalf("existing db missing after rejected restore: %v", err)
			}
			if !bytes.Equal(before, after) {
				t.Fatal("rejected restore modified the existing db")
			}
			entries, err := os.ReadDir(tmpDir)
			if err != nil {
				t.Fatalf("ReadDir: %v", err)
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), "buckley.db.bak.") {
					t.Fatalf("rejected restore created backup %s", entry.Name())
				}
				if strings.HasPrefix(entry.Name(), ".buckley-restore-") {
					t.Fatalf("rejected restore left staged temp file %s", entry.Name())
				}
			}
		})
	}
}
