package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAgentCoord_BadArgs(t *testing.T) {
	tests := []struct {
		name string
		fn   func() error
	}{
		{"missing_subcommand", func() error { return runAgentCoord(nil) }},
		{"unknown_subcommand", func() error { return runAgentCoord([]string{"bogus"}) }},
		{"extra_positional", func() error { return runAgentCoordStatus([]string{"extra"}) }},
		{"missing_path_value", func() error { return runAgentCoordStatus([]string{"--path"}) }},
		{"unknown_flag", func() error { return runAgentCoordStatus([]string{"--nope"}) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.fn(); err == nil {
				t.Fatal("expected error, got nil")
			}
		})
	}
}

func TestAgentCoordStatus_TempDirWithoutMetadataCreation(t *testing.T) {
	dir := t.TempDir()
	status, err := fetchAgentCoordStatus(dir)
	if err != nil {
		t.Fatalf("fetchAgentCoordStatus: %v", err)
	}
	if status == nil {
		t.Fatal("expected non-nil status")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, filepath.Join(dir, e.Name()))
		}
		t.Fatalf("expected no metadata creation in temp dir, found %v", names)
	}
}
