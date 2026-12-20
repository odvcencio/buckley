package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func runDBCommand(args []string) error {
	sub := ""
	if len(args) > 0 {
		sub = strings.TrimSpace(args[0])
	}
	switch sub {
	case "backup":
		return runDBBackup(args[1:])
	case "restore":
		return runDBRestore(args[1:])
	case "cleanup":
		return runDBCleanup(args[1:])
	default:
		return fmt.Errorf("usage: buckley db <backup|restore|cleanup> [flags]")
	}
}

func runDBBackup(args []string) error {
	fs := flag.NewFlagSet("db backup", flag.ContinueOnError)
	out := fs.String("out", "", "Output path for the backup .db file (required)")
	dbPathFlag := fs.String("db", "", "Source DB path (defaults to BUCKLEY_DB_PATH/BUCKLEY_DATA_DIR)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if strings.TrimSpace(*out) == "" {
		return fmt.Errorf("usage: buckley db backup --out <path>")
	}

	dbPath := strings.TrimSpace(*dbPathFlag)
	if dbPath == "" {
		resolved, err := resolveDBPath()
		if err != nil {
			return err
		}
		dbPath = resolved
	}

	outPath, err := expandHomePath(*out)
	if err != nil {
		return err
	}
	outPath, err = filepath.Abs(outPath)
	if err != nil {
		return err
	}

	if _, err := os.Stat(outPath); err == nil {
		return fmt.Errorf("backup destination already exists: %s", outPath)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat backup destination: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return fmt.Errorf("create backup directory: %w", err)
	}

	tmpPath := outPath + ".tmp"
	_ = os.Remove(tmpPath)

	if err := vacuumInto(dbPath, tmpPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("finalize backup: %w", err)
	}

	fmt.Printf("✅ Backed up %s -> %s\n", dbPath, outPath)
	return nil
}

func runDBRestore(args []string) error {
	fs := flag.NewFlagSet("db restore", flag.ContinueOnError)
	in := fs.String("in", "", "Input path to a .db backup file (required)")
	dbPathFlag := fs.String("db", "", "Destination DB path (defaults to BUCKLEY_DB_PATH/BUCKLEY_DATA_DIR)")
	force := fs.Bool("force", false, "Overwrite existing DB (required when destination exists)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if strings.TrimSpace(*in) == "" {
		return fmt.Errorf("usage: buckley db restore --in <path> [--force]")
	}

	inPath, err := expandHomePath(*in)
	if err != nil {
		return err
	}
	inPath, err = filepath.Abs(inPath)
	if err != nil {
		return err
	}
	if info, err := os.Stat(inPath); err != nil {
		return fmt.Errorf("stat input: %w", err)
	} else if info.IsDir() {
		return fmt.Errorf("input must be a file: %s", inPath)
	}
	// Validate before touching the destination in any way: a corrupt
	// restore source must leave an existing DB (and its backup slot) alone.
	if err := validateSQLiteRestoreSource(inPath); err != nil {
		return err
	}

	dbPath := strings.TrimSpace(*dbPathFlag)
	if dbPath == "" {
		resolved, err := resolveDBPath()
		if err != nil {
			return err
		}
		dbPath = resolved
	}
	dbPath, err = expandHomePath(dbPath)
	if err != nil {
		return err
	}
	dbPath, err = filepath.Abs(dbPath)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return fmt.Errorf("create db directory: %w", err)
	}

	_, destStatErr := os.Stat(dbPath)
	destExists := destStatErr == nil
	if destStatErr != nil && !os.IsNotExist(destStatErr) {
		return fmt.Errorf("stat destination: %w", destStatErr)
	}
	if destExists && !*force {
		return fmt.Errorf("destination exists: %s (re-run with --force after stopping Buckley)", dbPath)
	}

	// Stage the copy in the target directory (same filesystem, so the
	// promotion rename below is atomic) before moving any existing DB.
	// If staging fails, the existing DB is still untouched. The deferred
	// remove is a no-op after a successful promotion rename.
	tmpFile, err := os.CreateTemp(filepath.Dir(dbPath), ".buckley-restore-*.tmp")
	if err != nil {
		return fmt.Errorf("create restore temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer func() { _ = os.Remove(tmpPath) }()
	if err := copyFile(inPath, tmpPath, 0o600); err != nil {
		return err
	}

	backupPath := ""
	var movedSidecars []string
	if destExists {
		if err := ensureSQLiteDBNotInUse(dbPath); err != nil {
			return err
		}
		stamp := time.Now().UTC().Format("20060102T150405Z")
		backupPath = fmt.Sprintf("%s.bak.%s", dbPath, stamp)
		for suffix := 1; ; suffix++ {
			if _, err := os.Stat(backupPath); os.IsNotExist(err) {
				break
			} else if err != nil {
				return fmt.Errorf("stat backup destination: %w", err)
			}
			backupPath = fmt.Sprintf("%s.bak.%s.%d", dbPath, stamp, suffix)
		}
		movedSidecars, err = moveDBWithSidecars(dbPath, backupPath)
		if err != nil {
			return err
		}
		fmt.Printf("Moved existing DB to %s\n", backupPath)
	}

	if err := os.Rename(tmpPath, dbPath); err != nil {
		promotionErr := err
		if backupPath != "" {
			if restoreErr := restoreDBWithSidecars(dbPath, backupPath, movedSidecars); restoreErr != nil {
				return fmt.Errorf("finalize restore: %w (failed to restore backup %s: %v)", promotionErr, backupPath, restoreErr)
			}
			return fmt.Errorf("finalize restore: %w (restored backup %s)", promotionErr, backupPath)
		}
		return fmt.Errorf("finalize restore: %w", promotionErr)
	}

	// Clean up WAL files from any previous instance (safe when Buckley is stopped).
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")

	fmt.Printf("✅ Restored %s -> %s\n", inPath, dbPath)
	fmt.Println("Next: run `buckley migrate` before starting the server if you upgraded versions.")
	return nil
}

func moveDBWithSidecars(dbPath, backupPath string) ([]string, error) {
	if err := os.Rename(dbPath, backupPath); err != nil {
		return nil, fmt.Errorf("backup existing db: %w", err)
	}
	var moved []string
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Rename(dbPath+suffix, backupPath+suffix); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			if restoreErr := restoreDBWithSidecars(dbPath, backupPath, moved); restoreErr != nil {
				return nil, fmt.Errorf("backup existing db sidecar %s: %w (rollback failed: %v)", suffix, err, restoreErr)
			}
			return nil, fmt.Errorf("backup existing db sidecar %s: %w (restored backup %s)", suffix, err, backupPath)
		}
		moved = append(moved, suffix)
	}
	return moved, nil
}

func restoreDBWithSidecars(dbPath, backupPath string, movedSidecars []string) error {
	var errs []error
	if backupPath != "" {
		if restoreErr := os.Rename(backupPath, dbPath); restoreErr != nil {
			errs = append(errs, fmt.Errorf("restore backup %s: %w", backupPath, restoreErr))
		}
	}
	for _, suffix := range movedSidecars {
		if restoreErr := os.Rename(backupPath+suffix, dbPath+suffix); restoreErr != nil {
			errs = append(errs, fmt.Errorf("restore sidecar %s: %w", backupPath+suffix, restoreErr))
		}
	}
	return errors.Join(errs...)
}

// ensureSQLiteDBNotInUse rejects restore when another connection holds a lock
// on the destination SQLite database.
func ensureSQLiteDBNotInUse(dbPath string) error {
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return fmt.Errorf("resolve destination database path: %w", err)
	}
	dsn := (&url.URL{Scheme: "file", Path: absPath, RawQuery: "_pragma=busy_timeout(0)"}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return fmt.Errorf("check destination database lock: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("destination database is in use; stop Buckley before restoring: %w", err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "BEGIN EXCLUSIVE"); err != nil {
		return fmt.Errorf("destination database is in use; stop Buckley before restoring: %w", err)
	}
	_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
	return nil
}

// validateSQLiteRestoreSource rejects inputs that are not healthy SQLite
// databases before restore staging or any destination handling begins.
func validateSQLiteRestoreSource(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open restore source: %w", err)
	}
	header := make([]byte, 16)
	if _, err := io.ReadFull(file, header); err != nil {
		_ = file.Close()
		return fmt.Errorf("restore source is not a SQLite database: %w", err)
	}
	_ = file.Close()
	if !bytes.Equal(header, []byte("SQLite format 3\x00")) {
		return fmt.Errorf("restore source is not a SQLite database: missing SQLite header")
	}

	absolute, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("restore source path: %w", err)
	}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: absolute, RawQuery: "mode=ro"}).String())
	if err != nil {
		return fmt.Errorf("open restore source: %w", err)
	}
	defer db.Close()

	rows, err := db.Query("PRAGMA quick_check")
	if err != nil {
		return fmt.Errorf("restore source failed SQLite quick_check: %w", err)
	}
	defer rows.Close()
	seen := false
	for rows.Next() {
		seen = true
		var result string
		if err := rows.Scan(&result); err != nil {
			return fmt.Errorf("restore source failed SQLite quick_check: %w", err)
		}
		if result != "ok" {
			return fmt.Errorf("restore source failed SQLite quick_check: %s", result)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("restore source failed SQLite quick_check: %w", err)
	}
	if !seen {
		return fmt.Errorf("restore source failed SQLite quick_check: no result")
	}
	return nil
}

func vacuumInto(dbPath string, outPath string) error {
	dbPath = strings.TrimSpace(dbPath)
	outPath = strings.TrimSpace(outPath)
	if dbPath == "" {
		return fmt.Errorf("db path cannot be empty")
	}
	if outPath == "" {
		return fmt.Errorf("output path cannot be empty")
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return fmt.Errorf("open db: %w", err)
	}
	defer db.Close()

	if _, err := db.Exec("PRAGMA busy_timeout = 5000"); err != nil {
		return fmt.Errorf("set busy timeout: %w", err)
	}

	stmt := fmt.Sprintf("VACUUM INTO '%s'", escapeSQLiteString(outPath))
	if _, err := db.Exec(stmt); err != nil {
		return fmt.Errorf("VACUUM INTO failed: %w", err)
	}
	return nil
}

func escapeSQLiteString(value string) string {
	return strings.ReplaceAll(value, "'", "''")
}

func copyFile(src, dst string, perm os.FileMode) error {
	src = strings.TrimSpace(src)
	dst = strings.TrimSpace(dst)
	if src == "" || dst == "" {
		return fmt.Errorf("copy paths cannot be empty")
	}

	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open source: %w", err)
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return fmt.Errorf("open destination: %w", err)
	}
	defer func() {
		_ = out.Close()
	}()

	if _, err := io.Copy(out, in); err != nil {
		return fmt.Errorf("copy: %w", err)
	}
	if err := out.Sync(); err != nil {
		return fmt.Errorf("sync: %w", err)
	}
	return out.Close()
}
