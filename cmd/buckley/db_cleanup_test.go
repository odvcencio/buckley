package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPruneStaleBuckleyTempDirs_Scenarios(t *testing.T) {
	tmpRoot := t.TempDir()
	oldTime := time.Now().Add(-48 * time.Hour)

	staleOverlay := filepath.Join(tmpRoot, "buckley-overlay-123")
	staleGoTmp := filepath.Join(tmpRoot, "buckley-inproc-gotmp-456")
	staleDiag := filepath.Join(tmpRoot, "buckley-diagnostics-789")
	freshOverlay := filepath.Join(tmpRoot, "buckley-overlay-fresh")
	unrelatedOld := filepath.Join(tmpRoot, "other-dir-old")

	for _, dir := range []string{staleOverlay, staleGoTmp, staleDiag, freshOverlay, unrelatedOld} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "file"), []byte("payload-bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, stale := range []string{staleOverlay, staleGoTmp, staleDiag, unrelatedOld} {
		if err := os.Chtimes(stale, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
	}

	dryCount, dryBytes, err := pruneStaleBuckleyTempDirs(tmpRoot, 24*time.Hour, true)
	if err != nil {
		t.Fatalf("pruneStaleBuckleyTempDirs(dryRun): %v", err)
	}
	if dryCount != 3 || dryBytes != 3*int64(len("payload-bytes")) {
		t.Fatalf("dryRun got count=%d bytes=%d, want 3/%d", dryCount, dryBytes, 3*len("payload-bytes"))
	}
	for _, dir := range []string{staleOverlay, staleGoTmp, staleDiag} {
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("dryRun removed %s: %v", dir, err)
		}
	}

	count, bytes, err := pruneStaleBuckleyTempDirs(tmpRoot, 24*time.Hour, false)
	if err != nil {
		t.Fatalf("pruneStaleBuckleyTempDirs(real): %v", err)
	}
	if count != 3 || bytes != dryBytes {
		t.Fatalf("real got count=%d bytes=%d, want 3/%d", count, bytes, dryBytes)
	}
	for _, dir := range []string{staleOverlay, staleGoTmp, staleDiag} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("expected stale dir %s removed, err=%v", dir, err)
		}
	}
	for _, dir := range []string{freshOverlay, unrelatedOld} {
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("expected preserved dir %s, err=%v", dir, err)
		}
	}
}

func TestRunDBCleanup_CachesIntegration(t *testing.T) {
	home := t.TempDir()
	cacheHome := filepath.Join(home, ".cache")
	dataHome := filepath.Join(home, ".buckley")
	tmpRoot := filepath.Join(home, "tmp")
	for _, d := range []string{cacheHome, dataHome, tmpRoot} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", cacheHome)
	t.Setenv("BUCKLEY_DATA_DIR", dataHome)
	t.Setenv("TMPDIR", tmpRoot)

	staleSwarm := filepath.Join(cacheHome, "buckley", "swarms", "repo-abc", "swarm_old")
	if err := os.MkdirAll(staleSwarm, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staleSwarm, "state.json"), []byte(`{"swarm_id":"swarm_old","state":"completed"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-10 * 24 * time.Hour)
	if err := os.Chtimes(staleSwarm, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	if err := runDBCleanup([]string{"--dry-run"}); err != nil {
		t.Fatalf("runDBCleanup(--dry-run): %v", err)
	}
	if _, err := os.Stat(staleSwarm); err != nil {
		t.Fatalf("dry-run deleted stale swarm: %v", err)
	}
	if err := runDBCleanup([]string{}); err != nil {
		t.Fatalf("runDBCleanup(): %v", err)
	}
	if _, err := os.Stat(staleSwarm); !os.IsNotExist(err) {
		t.Fatalf("expected stale swarm pruned, err=%v", err)
	}
}
