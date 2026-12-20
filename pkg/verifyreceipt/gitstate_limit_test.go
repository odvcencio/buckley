package verifyreceipt

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitRejectsOversizedOutput(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nprintf '%9000000s' x\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	_, err := git(context.Background(), t.TempDir(), "large-output")
	if err == nil || !strings.Contains(err.Error(), "git large-output: stdout exceeds 8388608-byte limit") {
		t.Fatalf("git error = %v, want contextual output-limit error", err)
	}
}
