package storage

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func openSQLiteBusyTestDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func holdSQLiteWriteLock(t *testing.T, db *sql.DB) *sql.Conn {
	t.Helper()
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	return conn
}

func TestWithSQLiteWriteTransaction_BusyContenderSucceedsAfterRetry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	holderDB := openSQLiteBusyTestDB(t, path)
	contenderDB := openSQLiteBusyTestDB(t, path)
	if _, err := holderDB.Exec("CREATE TABLE items (id INTEGER PRIMARY KEY, value TEXT)"); err != nil {
		t.Fatal(err)
	}
	holder := holdSQLiteWriteLock(t, holderDB)
	released := make(chan struct{})
	time.AfterFunc(75*time.Millisecond, func() {
		_, _ = holder.ExecContext(context.Background(), "COMMIT")
		_ = holder.Close()
		close(released)
	})
	calls := 0
	err := WithSQLiteWriteTransaction(context.Background(), contenderDB, func(conn *sql.Conn) error {
		calls++
		_, err := conn.ExecContext(context.Background(), "INSERT INTO items(value) VALUES ('ok')")
		return err
	})
	<-released
	if err != nil {
		t.Fatalf("WithSQLiteWriteTransaction: %v", err)
	}
	if calls != 1 {
		t.Fatalf("callback calls = %d, want 1", calls)
	}
	var value string
	if err := contenderDB.QueryRow("SELECT value FROM items").Scan(&value); err != nil {
		t.Fatal(err)
	}
	if value != "ok" {
		t.Fatalf("value = %q, want ok", value)
	}
}

func TestWithSQLiteWriteTransaction_BusyContextDeadlineExceeded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	holderDB := openSQLiteBusyTestDB(t, path)
	contenderDB := openSQLiteBusyTestDB(t, path)
	if _, err := holderDB.Exec("CREATE TABLE items (id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	holder := holdSQLiteWriteLock(t, holderDB)
	defer func() {
		_, _ = holder.ExecContext(context.Background(), "ROLLBACK")
		_ = holder.Close()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	calls := 0
	err := WithSQLiteWriteTransaction(ctx, contenderDB, func(conn *sql.Conn) error {
		calls++
		return nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if calls != 0 {
		t.Fatalf("callback calls = %d, want 0", calls)
	}
}

func TestWithSQLiteWriteTransaction_BusyErrorFromFnNotRetried(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db := openSQLiteBusyTestDB(t, path)
	otherDB := openSQLiteBusyTestDB(t, path)
	if _, err := db.Exec("CREATE TABLE items (id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	other, err := otherDB.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	calls := 0
	err = WithSQLiteWriteTransaction(context.Background(), db, func(conn *sql.Conn) error {
		calls++
		_, err := other.ExecContext(context.Background(), "BEGIN IMMEDIATE")
		return err
	})
	if !IsSQLiteBusyError(err) {
		t.Fatalf("err = %v, want SQLite busy error", err)
	}
	if calls != 1 {
		t.Fatalf("callback calls = %d, want 1", calls)
	}
}
