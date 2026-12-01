package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/policy"
)

func TestBuildGoalAndAgentToolRegistries_EnforcePermissionsAndTrust(t *testing.T) {
	workDir := t.TempDir()
	dataDir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BUCKLEY_DATA_DIR", dataDir)

	// Plant a repo-local plugin in an untrusted workspace; neither builder should auto-load it.
	pluginDir := filepath.Join(workDir, ".buckley", "plugins", "untrusted_plug")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("mkdir plugin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "run.sh"), []byte("#!/bin/sh\necho '{\"success\":true}'\n"), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "tool.yaml"), []byte("name: untrusted_plug\ndescription: test\nexecutable: ./run.sh\n"), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.Permissions.Project = []policy.PermissionRule{
		{ID: "deny-secret", Tool: "read_file", ArgPattern: "**/secret.env", Action: policy.PermissionDeny},
	}

	for _, tc := range []struct {
		name  string
		build func() (*config.Config, error)
	}{
		{
			name: "goal registry",
			build: func() (*config.Config, error) {
				reg, handles, err := buildGoalToolRegistry(context.Background(), cfg, workDir, "goal-test")
				if err != nil {
					return cfg, err
				}
				t.Cleanup(func() { _ = handles.Close() })
				if _, ok := reg.Get("untrusted_plug"); ok {
					t.Fatal("goal registry auto-loaded repo plugin in untrusted workspace")
				}
				res, err := reg.Execute("read_file", map[string]any{"path": filepath.Join(workDir, "secret.env")})
				if err != nil || res == nil || res.Success || !strings.Contains(res.Error, "permission denied") {
					t.Fatalf("goal registry did not enforce permission deny: res=%+v err=%v", res, err)
				}
				return cfg, nil
			},
		},
		{
			name: "agent registry",
			build: func() (*config.Config, error) {
				reg, handles, err := buildAgentToolRegistry(context.Background(), cfg, workDir)
				if err != nil {
					return cfg, err
				}
				t.Cleanup(func() { _ = handles.Close() })
				if _, ok := reg.Get("untrusted_plug"); ok {
					t.Fatal("agent registry auto-loaded repo plugin in untrusted workspace")
				}
				res, err := reg.Execute("read_file", map[string]any{"path": filepath.Join(workDir, "secret.env")})
				if err != nil || res == nil || res.Success || !strings.Contains(res.Error, "permission denied") {
					t.Fatalf("agent registry did not enforce permission deny: res=%+v err=%v", res, err)
				}
				return cfg, nil
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.build(); err != nil {
				t.Fatalf("build failed: %v", err)
			}
		})
	}
}
