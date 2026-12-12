package commands

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestDefaultPRCommandRunnerWithContext_Cancellation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := defaultPRCommandRunnerWithContext(ctx, "sh", "-c", "sleep 5")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v want DeadlineExceeded", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("cancellation too slow: %v", time.Since(start))
	}
}

func TestDefaultPRCommandRunnerWithContext_StderrCappedAndStdoutPreserved(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell test")
	}
	out, err := defaultPRCommandRunnerWithContext(context.Background(), "sh", "-c", "printf hello; printf '%s' \"$(head -c 20000 /dev/zero | tr '\\0' 'x')\" >&2; exit 1")
	if err == nil {
		t.Fatal("expected error")
	}
	if out != nil {
		t.Fatalf("stdout on error=%q", out)
	}
	if len(err.Error()) > prCommandStderrLimit+1024 {
		t.Fatalf("stderr not capped: len=%d", len(err.Error()))
	}
	if !strings.Contains(err.Error(), "xxx") {
		t.Fatalf("missing stderr detail: %q", err.Error()[:min(100, len(err.Error()))])
	}
	out, err = defaultPRCommandRunnerWithContext(context.Background(), "sh", "-c", "printf hello; printf diag >&2")
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if string(out) != "hello" {
		t.Fatalf("stdout=%q want hello", out)
	}
}
