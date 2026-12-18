package builtin

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/overlay"
)

func TestBuildCombinedVerifyFn_UnavailableVerifier(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix shell")
	}
	root := t.TempDir()
	run := func(ctx context.Context, command string) error {
		verify := buildCombinedVerifyFn(root, command, "", 2, 1)
		return verify(ctx, nil, overlay.StructuralDelta{})
	}
	for _, tc := range []struct {
		status      int
		unavailable bool
	}{
		{1, false}, {2, false}, {7, false}, {124, true}, {126, true}, {127, true}, {137, true}, {255, false},
	} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			err := run(t.Context(), fmt.Sprintf("printf 'diagnostic' >&2; exit %d", tc.status))
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != tc.status || errors.Is(err, overlay.ErrVerificationUnavailable) != tc.unavailable {
				t.Fatalf("exit %d, unavailable=%v, got %v", tc.status, tc.unavailable, err)
			}
			want := fmt.Sprintf("combined verification failed: exit status %d: diagnostic", tc.status)
			if err.Error() != want {
				t.Fatalf("diagnostic=%q, want %q", err, want)
			}
		})
	}
	t.Run("launch failure", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		err := run(t.Context(), "true")
		var launch *exec.Error
		if !errors.As(err, &launch) || !errors.Is(err, exec.ErrNotFound) || !errors.Is(err, overlay.ErrVerificationUnavailable) {
			t.Fatalf("launch failure lost cause or classification: %v", err)
		}
	})
	t.Run("signal", func(t *testing.T) {
		err := run(t.Context(), "kill -TERM $$")
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != -1 || !errors.Is(err, overlay.ErrVerificationUnavailable) {
			t.Fatalf("signal lost cause or classification: %v", err)
		}
	})
	t.Run("deadline", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		err := run(ctx, "exec sleep 5")
		if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, overlay.ErrVerificationUnavailable) || !strings.Contains(err.Error(), "deadline exceeded") {
			t.Fatalf("timeout lost cause or classification: %v", err)
		}
	})
}
