package overlay

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSession_BwrapBaseArgsUsesReadOnlyRoot(t *testing.T) {
	s := &Session{absRoot: t.TempDir()}
	args := s.bwrapBaseArgs()
	joined := strings.Join(args, " ")

	if strings.Contains(joined, "--dev-bind / /") {
		t.Fatalf("bwrapBaseArgs must not mount writable host root: %v", args)
	}
	for _, want := range []string{"--ro-bind / /", "--dev /dev", "--proc /proc", "--tmpfs /tmp", "--setenv TMPDIR /tmp", "--setenv GOTMPDIR /tmp"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("bwrapBaseArgs missing %q: %v", want, args)
		}
	}
	if !slices.Contains(args, "--die-with-parent") {
		t.Fatalf("bwrapBaseArgs missing --die-with-parent: %v", args)
	}
}

func TestSession_BwrapReadOnlyRootProtectsHostDir(t *testing.T) {
	if !DetectBwrap() {
		t.Skip("bwrap not available in this environment")
	}
	root := t.TempDir()
	outside := t.TempDir()
	mustWriteOverlayTestFile(t, filepath.Join(root, "claimed.txt"), "initial\n", 0o644)

	s, err := PrepareSession(root, []string{"claimed.txt"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	out, err := runWrappedOverlayCommand(t, s, "touch "+filepath.Join(outside, "escape")+" 2>&1 || true")
	if err != nil {
		t.Fatalf("wrapped command failed: %v\n%s", err, out)
	}
	if _, statErr := os.Stat(filepath.Join(outside, "escape")); !os.IsNotExist(statErr) {
		t.Fatalf("outside host dir must remain read-only inside bwrap")
	}

	out, err = runWrappedOverlayCommand(t, s, "printf 'ok' > /tmp/bwrap-tmp-check && cat /tmp/bwrap-tmp-check")
	if err != nil || !strings.Contains(out, "ok") {
		t.Fatalf("expected /tmp writable inside bwrap, got err=%v out=%q", err, out)
	}

	out, err = runWrappedOverlayCommand(t, s, "printf 'updated' > claimed.txt && cat claimed.txt")
	if err != nil || !strings.Contains(out, "updated") {
		t.Fatalf("expected claimed workspace file writable, got err=%v out=%q", err, out)
	}
}
