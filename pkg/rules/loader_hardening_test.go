package rules

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoaderRejectsTraversalAndSymlinkEscape(t *testing.T) {
	overrideDir := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.arb")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	loader := NewLoader(overrideDir)

	for _, bad := range []string{"", "../secret", "/etc/passwd", `a\b`, "sub/../x", "./foo", "bad\x00name"} {
		if _, err := loader.Load(bad); err == nil {
			t.Errorf("Load(%q) expected error", bad)
		}
	}

	link := filepath.Join(overrideDir, "linked.arb")
	if err := os.Symlink(secret, link); err == nil {
		if _, err := loader.Load("linked"); err == nil {
			t.Fatal("expected symlink escape in overrideDir to be rejected")
		}
	}

	nested := filepath.Join(overrideDir, "permissions")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "escalation.arb"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := loader.Load("permissions/escalation")
	if err != nil || string(got) != "ok" {
		t.Fatalf("valid nested override failed: got=%q err=%v", got, err)
	}
}
