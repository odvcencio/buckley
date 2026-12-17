package jobrunner

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteResultAtomicSyncsDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "result.json")
	res := JobResult{JobID: "fsync-test"}
	if err := WriteResultAtomic(path, res); err != nil {
		t.Fatalf("WriteResultAtomic() error = %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("result manifest was not persisted: %v", err)
	}
}

func TestSyncDirectory(t *testing.T) {
	if err := syncDirectory(t.TempDir()); err != nil {
		t.Fatalf("syncDirectory() error = %v", err)
	}
}

