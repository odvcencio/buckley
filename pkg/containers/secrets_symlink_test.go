package containers

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSecretsManager_LoadHostEnv_IgnoresSymlink(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.env")
	if err := os.WriteFile(outside, []byte("SYMLINK_SECRET=outside-value\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, ".env")); err != nil {
		t.Fatal(err)
	}
	if _, ok := NewSecretsManager(dir).loadHostEnv()["SYMLINK_SECRET"]; ok {
		t.Fatal("loaded values from symlinked .env")
	}
}

func TestSecretsManager_WriteEnvFile_DoesNotFollowSymlink(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.env")
	original := []byte("keep this file unchanged\n")
	if err := os.WriteFile(outside, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, ".env.container")); err != nil {
		t.Fatal(err)
	}
	if err := NewSecretsManager(dir).writeEnvFile(".env.container", map[string]string{"KEY": "value"}); err == nil {
		t.Fatal("writeEnvFile succeeded for symlink destination")
	}
	got, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(original) {
		t.Fatalf("symlink target was modified: %q", got)
	}
}

func TestSecretsManager_WriteEnvFile_RejectsUnsafeFilename(t *testing.T) {
	for _, name := range []string{"../outside", "sub/file", `sub\file`, "bad\x00name"} {
		if err := NewSecretsManager(t.TempDir()).writeEnvFile(name, nil); err == nil {
			t.Errorf("writeEnvFile accepted unsafe filename %q", name)
		}
	}
}
