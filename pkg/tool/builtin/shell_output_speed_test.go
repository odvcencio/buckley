package builtin

import (
	"bytes"
	"context"
	"os"
	"testing"

	"m31labs.dev/buckley/pkg/evidence"
)

func TestShellOutputCaptureRecordStoresBoundedSpool(t *testing.T) {
	store, err := evidence.New(t.TempDir()+"/capture.db", evidence.WithBlobRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var preview limitedBuffer
	preview.max = 8
	capture := &shellOutputCapture{preview: &preview, retain: true}
	payload := bytes.Repeat([]byte("x"), 1024)
	if _, err := capture.Write(payload); err != nil {
		t.Fatal(err)
	}
	defer capture.close()
	if capture.written != int64(len(payload)) {
		t.Fatalf("spooled %d bytes, want %d", capture.written, len(payload))
	}

	ctx := evidence.WithCommandOutputScope(context.Background(), evidence.CommandOutputScope{Store: store})
	data := map[string]any{}
	capture.record(ctx, evidence.CommandOutputScopeFromContext(ctx), "stdout", data)
	if data["stdout_retained_bytes"] != int64(len(payload)) {
		t.Fatalf("retained bytes = %v", data["stdout_retained_bytes"])
	}
	if data["stdout_omitted_bytes"] != int64(0) {
		t.Fatalf("omitted bytes = %v", data["stdout_omitted_bytes"])
	}
	if data["stdout_evidence_id"] == nil {
		t.Fatalf("missing evidence id: %#v", data)
	}
}

func TestShellOutputCaptureRecordShortSpoolReadFails(t *testing.T) {
	var preview limitedBuffer
	preview.max = 1
	preview.Write([]byte("ab"))
	file, err := os.CreateTemp(t.TempDir(), "short-spool")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	capture := &shellOutputCapture{preview: &preview, spool: file, written: 2}
	data := map[string]any{}
	capture.record(context.Background(), evidence.CommandOutputScope{}, "stderr", data)
	if data["stderr_retention_error"] != "could not store captured command output" {
		t.Fatalf("retention error = %v", data["stderr_retention_error"])
	}
	if data["stderr_retained_bytes"] != int64(1) {
		t.Fatalf("retained bytes = %v", data["stderr_retained_bytes"])
	}
}
