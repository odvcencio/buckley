package graft

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNewClient_UsesResolvedBinary(t *testing.T) {
	binDir := t.TempDir()
	binary := filepath.Join(binDir, "graft")
	if os.PathSeparator != '/' {
		binary += ".exe"
	}
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	client := NewClient(t.TempDir(), "oak")
	if !client.Available() {
		t.Fatal("client should find graft executable")
	}
	if client.runner.workDir != client.WorkDir() || client.runner.binary != binary {
		t.Fatalf("runner binary = %q, want resolved path %q", client.runner.binary, binary)
	}
}

func TestNewClient_MissingBinary(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	client := NewClient(t.TempDir(), "oak")
	if client.Available() {
		t.Fatal("client should be unavailable when graft is missing")
	}
	if client.runner != nil {
		t.Fatal("missing graft should not initialize runner")
	}
}
