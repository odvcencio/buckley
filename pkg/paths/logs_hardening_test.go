package paths

import (
	"path/filepath"
	"testing"
)

func TestBuckleyLogsDirHardening(t *testing.T) {
	t.Setenv(EnvBuckleyLogDir, filepath.Join(".buckley", "logs"))
	base := BuckleyLogsBaseDir()
	for _, id := range []string{"..", ".", "../outside", `..\outside`, "a/b", `a\b`, "bad\x00name", "/absolute", `\absolute`} {
		if got := BuckleyLogsDir(id); got != base {
			t.Errorf("BuckleyLogsDir(%q) = %q, want base %q", id, got, base)
		}
	}
	for _, id := range []string{"run-123", "build.v2", "_session"} {
		if got, want := BuckleyLogsDir(id), filepath.Join(base, id); got != want {
			t.Errorf("BuckleyLogsDir(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestBuckleyLogsDirUnsafeWithAbsoluteBase(t *testing.T) {
	base := t.TempDir()
	t.Setenv(EnvBuckleyLogDir, base)
	if got := BuckleyLogsDir("../../outside"); got != base {
		t.Fatalf("BuckleyLogsDir escaped base: got %q, want %q", got, base)
	}
}

func TestBuckleyLogsDirEmptyIdentifier(t *testing.T) {
	t.Setenv(EnvBuckleyLogDir, ".buckley/logs")
	if got := BuckleyLogsDir(""); got != BuckleyLogsBaseDir() {
		t.Fatalf("got %q, want base", got)
	}
}
