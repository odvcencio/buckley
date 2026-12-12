package builtin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"m31labs.dev/buckley/pkg/agentcoord"
)

func TestReadChildUsageFile_ValidInvalidAndAbsent(t *testing.T) {
	dir := t.TempDir()
	if got := readChildUsageFile(filepath.Join(dir, "missing")); got != nil {
		t.Fatalf("missing file = %v, want nil", got)
	}
	path := filepath.Join(dir, "usage.json")
	want := agentcoord.WorkerUsage{InputTokens: 11, OutputTokens: 7, ModelRequests: 2, StreamRetries: 1, ToolCalls: 3, Estimated: true}
	data, _ := json.Marshal(want)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	got := readChildUsageFile(path)
	if got == nil || *got != want {
		t.Fatalf("usage = %+v, want %+v", got, want)
	}
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readChildUsageFile(path); got != nil {
		t.Fatalf("invalid usage = %+v, want nil", got)
	}
	for name, payload := range map[string][]byte{
		"empty": {}, "null": []byte("null"), "missingTotals": []byte(`{"ModelRequests":1}`), "trailing": append(append([]byte{}, data...), []byte(` {}`)...),
	} {
		if err := os.WriteFile(path, payload, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatal(err)
		}
		if got := readChildUsageFile(path); got != nil {
			t.Fatalf("%s usage = %+v, want nil", name, got)
		}
	}
	// Non-regular and non-private inputs are rejected.
	if got := readChildUsageFile(dir); got != nil {
		t.Fatalf("directory usage = %+v, want nil", got)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if got := readChildUsageFile(link); got != nil {
		t.Fatalf("symlink usage = %+v, want nil", got)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readChildUsageFile(path); got != nil {
		t.Fatalf("world-readable usage = %+v, want nil", got)
	}
}
