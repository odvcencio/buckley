package commands

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestPRStdoutSpool_SmallStaysInMemory(t *testing.T) {
	s := newPRStdoutSpool()
	t.Cleanup(s.Cleanup)
	if _, err := s.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if s.file != nil {
		t.Fatal("small output must not spool")
	}
	b, err := s.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "hello" {
		t.Fatalf("got %q", b)
	}
}

func TestPRStdoutSpool_RoundtripAfterSpill(t *testing.T) {
	s := newPRStdoutSpool()
	s.threshold = 8
	s.maxBytes = 1 << 20
	t.Cleanup(s.Cleanup)
	want := bytes.Repeat([]byte("abcdefghij"), 10000)
	for i := 0; i < len(want); i += 4096 {
		end := min(i+4096, len(want))
		if _, err := s.Write(want[i:end]); err != nil {
			t.Fatal(err)
		}
	}
	if s.file == nil {
		t.Fatal("large output must spool")
	}
	info, err := os.Stat(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("temp perm = %o, want 600", perm)
	}
	b, err := s.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, want) {
		t.Fatal("spool roundtrip corruption")
	}
	s.Cleanup()
	if _, err := os.Stat(s.path); !os.IsNotExist(err) {
		t.Fatalf("cleanup left temp file: %v", err)
	}
}

func TestPRStdoutSpool_QuotaOverflowPreservesPreviewAndFails(t *testing.T) {
	s := newPRStdoutSpool()
	s.threshold = 4
	s.maxBytes = 16
	defer func() {
		if s.path != "" {
			_ = os.Remove(s.path)
		}
	}()
	if _, err := s.Write([]byte("0123456789abcdef")); err != nil {
		t.Fatal(err)
	}
	_, err := s.Write([]byte("XYZ"))
	if !errors.Is(err, errPRCommandStdoutTooLarge) {
		t.Fatalf("err = %v, want too large", err)
	}
	if s.path == "" || !strings.Contains(err.Error(), s.path) {
		t.Fatalf("error must cite evidence path, got %q path %q", err, s.path)
	}
	preview, readErr := os.ReadFile(s.path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(preview) != "0123456789abcdef" {
		t.Fatalf("preview = %q", preview)
	}
	if b, bErr := s.Bytes(); b != nil || !errors.Is(bErr, errPRCommandStdoutTooLarge) {
		t.Fatalf("overflow must not return partial as valid: b=%q err=%v", b, bErr)
	}
}

func TestNormalizePRCommandResultWithStreams_StderrNeverValidJSON(t *testing.T) {
	err := reviewCommandExitError{code: 1}
	args := []string{"pr", "checks", "7", "--json", "--required"}
	out, nErr := normalizePRCommandResultWithStreams("gh", args, []byte("not json"), []byte(`[{"name":"ci"}]`), err)
	if out != nil || nErr == nil || !strings.Contains(nErr.Error(), "ci") {
		t.Fatalf("stderr JSON must be diagnostic only: out=%q err=%v", out, nErr)
	}
	// Valid stdout JSON is still preserved for failing checks.
	out, nErr = normalizePRCommandResultWithStreams("gh", args, []byte(`[]`), []byte("noise"), err)
	if nErr != nil || string(out) != "[]" {
		t.Fatalf("stdout JSON: out=%q err=%v", out, nErr)
	}
}
