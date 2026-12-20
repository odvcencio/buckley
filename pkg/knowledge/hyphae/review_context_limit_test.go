package hyphae

import (
	"context"
	"runtime"
	"strings"
	"testing"
)

func TestRunCommand_RejectsOversizedStdout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX sh")
	}
	_, err := runCommand(context.Background(), "sh", "-c", "head -c 2200000 /dev/zero | tr '\\0' 'a'")
	if err == nil || !strings.Contains(err.Error(), "exceeded") {
		t.Fatalf("expected oversized stdout error, got %v", err)
	}
}
