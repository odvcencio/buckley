package main

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestRemoteAuthStore_NullJSONAndSave(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "remote-auth.json")
	if err := os.WriteFile(path, []byte("null"), 0o600); err != nil {
		t.Fatalf("write null auth store: %v", err)
	}
	t.Setenv("BUCKLEY_CONFIG_DIR", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("HOME", dir)

	store := newRemoteAuthStore()
	if store.entries == nil {
		t.Fatal("expected non-nil entries map after null JSON")
	}

	// Verify Save initializes a nil entries map safely even if constructed directly.
	direct := &remoteAuthStore{path: path}
	u, err := url.Parse("https://example.test/api")
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	cookies := []*http.Cookie{{Name: remoteSessionCookieName, Value: "tok-123"}}
	if err := direct.Save(u, cookies); err != nil {
		t.Fatalf("Save on nil entries map: %v", err)
	}
	if direct.entries == nil {
		t.Fatal("expected Save to initialize entries map")
	}
}

func TestResolveDoctorChatTranscriptPath_Containment(t *testing.T) {
	root := t.TempDir()
	runDir := filepath.Join(root, "run-1")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatalf("mkdir runDir: %v", err)
	}
	validFile := filepath.Join(runDir, "transcript.txt")
	if err := os.WriteFile(validFile, []byte("ok"), 0o644); err != nil {
		t.Fatalf("write valid transcript: %v", err)
	}
	outsideFile := filepath.Join(root, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("nope"), 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	linkPath := filepath.Join(runDir, "escape.txt")
	if err := os.Symlink(outsideFile, linkPath); err != nil {
		t.Fatalf("symlink escape: %v", err)
	}

	cases := []struct {
		name       string
		transcript string
		wantErr    bool
	}{
		{name: "valid relative", transcript: "transcript.txt", wantErr: false},
		{name: "parent traversal", transcript: "../secret.txt", wantErr: true},
		{name: "nested traversal", transcript: "a/../../secret.txt", wantErr: true},
		{name: "absolute path", transcript: outsideFile, wantErr: true},
		{name: "symlink escape", transcript: "escape.txt", wantErr: true},
		{name: "empty path", transcript: "  ", wantErr: true},
		{name: "run dir itself", transcript: ".", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveDoctorChatTranscriptPath(runDir, tc.transcript)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %q", tc.transcript, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", tc.transcript, err)
			}
			if got == "" {
				t.Fatalf("expected resolved path for %q", tc.transcript)
			}
		})
	}
}

func TestSignalEusociaProcessForStop_PropagatesError(t *testing.T) {
	sentinel := errors.New("permission denied")
	signaled, err := signalEusociaProcessForStop(4242, func(pid int) (bool, error) {
		if pid != 4242 {
			t.Fatalf("unexpected pid: %d", pid)
		}
		return false, sentinel
	})
	if signaled {
		t.Fatal("expected signaled=false on error")
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel error, got %v", err)
	}

	signaled, err = signalEusociaProcessForStop(0, func(int) (bool, error) {
		t.Fatal("signalFn must not be called for pid <= 0")
		return false, nil
	})
	if signaled || err != nil {
		t.Fatalf("expected (false, nil) for pid=0, got (%v, %v)", signaled, err)
	}
}
