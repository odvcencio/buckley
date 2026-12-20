package evidence

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSQLiteStoreMaterializeRejectsBlobIntegrityMismatch(t *testing.T) {
	blobs, err := NewBlobStore(filepath.Join(t.TempDir(), "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	body := []byte("trusted body")
	path, err := blobs.Write(ContentSHA256Hex(body), body)
	if err != nil {
		t.Fatal(err)
	}
	store := &SQLiteStore{blobs: blobs}

	obj := Object{ID: "hash-mismatch", Storage: StorageBlob, BlobPath: path, ByteCount: int64(len(body)), ContentSHA256: ContentSHA256Hex([]byte("other body"))}
	if _, err := store.materialize(obj); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("materialize hash mismatch error = %v, want ErrIntegrity", err)
	}

	obj.ID = "count-mismatch"
	obj.ContentSHA256 = ContentSHA256Hex(body)
	obj.ByteCount++
	if _, err := store.materialize(obj); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("materialize byte-count mismatch error = %v, want ErrIntegrity", err)
	}
}

func TestBlobStoreReadBoundedRejectsOversizedPayload(t *testing.T) {
	blobs, err := NewBlobStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	compressed, err := compressZstd([]byte("payload larger than limit"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(blobs.Root(), "oversized.zst")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, chunk := range compressed.chunks {
		if _, err := file.Write(chunk); err != nil {
			file.Close()
			t.Fatal(err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := blobs.ReadBounded(path, 4); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("ReadBounded error = %v, want ErrIntegrity", err)
	}
}
