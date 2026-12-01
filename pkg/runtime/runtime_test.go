package runtime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/policy"
	"m31labs.dev/buckley/pkg/tool"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

func TestHelperMCPServer(t *testing.T) {
	if os.Getenv("BUCKLEY_RUNTIME_TEST_MCP_HELPER") != "1" {
		return
	}
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "runtime-test", Version: "1.0.0"}, nil)
	server.AddTool(&sdkmcp.Tool{
		Name:        "ping",
		Description: "Ping tool from runtime MCP test",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
		return &sdkmcp.CallToolResult{
			Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "pong"}},
		}, nil
	})
	if err := server.Run(context.Background(), &sdkmcp.StdioTransport{}); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func writeTestPlugin(t *testing.T, dir, name string) {
	t.Helper()
	pluginDir := filepath.Join(dir, name)
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("mkdir plugin: %v", err)
	}
	scriptPath := filepath.Join(pluginDir, "run.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\necho '{\"success\":true}'\n"), 0o755); err != nil {
		t.Fatalf("write plugin script: %v", err)
	}
	manifest := "name: " + name + "\ndescription: test plugin " + name + "\nexecutable: ./run.sh\n"
	if err := os.WriteFile(filepath.Join(pluginDir, "tool.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write tool.yaml: %v", err)
	}
}

func writeTrustFile(t *testing.T, dataDir, repoPath, status string) {
	t.Helper()
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatalf("mkdir data dir: %v", err)
	}
	raw, err := json.Marshal(projectTrustFile{
		Version: 1,
		Projects: []projectTrustRecord{
			{Path: repoPath, Status: status},
		},
	})
	if err != nil {
		t.Fatalf("marshal trust file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, projectTrustFileName), raw, 0o644); err != nil {
		t.Fatalf("write trust file: %v", err)
	}
}

func TestConfigureToolRegistry_EnforcesPermissionMiddleware(t *testing.T) {
	workDir := t.TempDir()
	dataDir := t.TempDir()
	t.Setenv(envBuckleyDataDir, dataDir)
	t.Setenv("HOME", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.Postures.Default = policy.PostureUnattended
	cfg.Permissions.Project = []policy.PermissionRule{
		{ID: "deny-secret-read", Tool: "read_file", ArgPattern: "**/secret.txt", Action: policy.PermissionDeny},
	}

	registry := tool.NewEmptyRegistry()
	registry.Register(&builtin.ReadFileTool{})
	registry.Register(&builtin.ShellCommandTool{})

	parked := policy.NewParkedDecisionLog()
	handles, err := ConfigureToolRegistry(context.Background(), registry, RegistryOptions{
		Config:  cfg,
		WorkDir: workDir,
		Permissions: PermissionOptions{
			ParkedSink: parked,
		},
	})
	if err != nil {
		t.Fatalf("ConfigureToolRegistry: %v", err)
	}
	t.Cleanup(func() { _ = handles.Close() })

	// Project deny rule blocks file read.
	res, err := registry.Execute("read_file", map[string]any{"path": filepath.Join(workDir, "secret.txt")})
	if err != nil {
		t.Fatalf("Execute read_file: %v", err)
	}
	if res == nil || res.Success || !strings.Contains(res.Error, "permission denied") {
		t.Fatalf("expected permission denied, got %+v", res)
	}

	// Unattended posture parks outward shell calls.
	res, err = registry.Execute("run_shell", map[string]any{"command": "git push origin main"})
	if err != nil {
		t.Fatalf("Execute run_shell: %v", err)
	}
	if res == nil || res.Success {
		t.Fatalf("expected parked shell call, got %+v", res)
	}
	if gotParked, _ := res.Data["parked"].(bool); !gotParked {
		t.Fatalf("expected parked=true, got %+v", res.Data)
	}
	if len(parked.List()) != 1 {
		t.Fatalf("parked sink count = %d, want 1", len(parked.List()))
	}
}

func TestConfigureToolRegistry_ProjectTrustGatesRepoLocalPlugins(t *testing.T) {
	homeDir := t.TempDir()
	dataDir := t.TempDir()
	workDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv(envBuckleyDataDir, dataDir)

	writeTestPlugin(t, filepath.Join(homeDir, ".buckley", "plugins"), "user_plugin")
	writeTestPlugin(t, filepath.Join(workDir, ".buckley", "plugins"), "repo_dot_plugin")
	writeTestPlugin(t, filepath.Join(workDir, "plugins"), "repo_local_plugin")

	// Untrusted workspace: only user plugin loads, repo-local plugins are skipped.
	untrustedReg := tool.NewEmptyRegistry()
	handles, err := ConfigureToolRegistry(context.Background(), untrustedReg, RegistryOptions{
		Config:               config.DefaultConfig(),
		WorkDir:              workDir,
		SkipDynamicDiscovery: true,
	})
	if err != nil {
		t.Fatalf("ConfigureToolRegistry untrusted: %v", err)
	}
	t.Cleanup(func() { _ = handles.Close() })
	if handles.ProjectTrusted {
		t.Fatal("expected ProjectTrusted=false for unknown workspace")
	}
	if _, ok := untrustedReg.Get("user_plugin"); !ok {
		t.Fatal("expected user-level plugin to load")
	}
	if _, ok := untrustedReg.Get("repo_dot_plugin"); ok {
		t.Fatal("repo .buckley/plugins must not auto-load in untrusted workspace")
	}
	if _, ok := untrustedReg.Get("repo_local_plugin"); ok {
		t.Fatal("repo ./plugins must not auto-load in untrusted workspace")
	}

	// Mark workspace trusted: repo-local plugins now load cleanly.
	writeTrustFile(t, dataDir, workDir, "trusted")
	trustedReg := tool.NewEmptyRegistry()
	trustedHandles, err := ConfigureToolRegistry(context.Background(), trustedReg, RegistryOptions{
		Config:               config.DefaultConfig(),
		WorkDir:              workDir,
		SkipDynamicDiscovery: true,
	})
	if err != nil {
		t.Fatalf("ConfigureToolRegistry trusted: %v", err)
	}
	t.Cleanup(func() { _ = trustedHandles.Close() })
	if !trustedHandles.ProjectTrusted {
		t.Fatal("expected ProjectTrusted=true for trusted workspace")
	}
	for _, want := range []string{"user_plugin", "repo_dot_plugin", "repo_local_plugin"} {
		if _, ok := trustedReg.Get(want); !ok {
			t.Fatalf("expected plugin %q to load in trusted workspace", want)
		}
	}
}

func TestConfigureToolRegistry_WiresConfiguredMCPServersAndDynamicDiscovery(t *testing.T) {
	workDir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv(envBuckleyDataDir, t.TempDir())

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	cfg := config.DefaultConfig()
	cfg.MCP = config.MCPConfig{
		Enabled: true,
		Servers: []config.MCPServerConfig{
			{
				Name:    "localtest",
				Command: exe,
				Args:    []string{"-test.run=TestHelperMCPServer"},
				Env:     map[string]string{"BUCKLEY_RUNTIME_TEST_MCP_HELPER": "1"},
				Enabled: true,
			},
		},
	}

	registry := tool.NewRegistry()
	handles, err := ConfigureToolRegistry(context.Background(), registry, RegistryOptions{
		Config:         cfg,
		WorkDir:        workDir,
		FailOnMCPError: true,
	})
	if err != nil {
		t.Fatalf("ConfigureToolRegistry with MCP: %v", err)
	}
	t.Cleanup(func() { _ = handles.Close() })

	if !slices.Contains(handles.MCPTools, "mcp_localtest_ping") {
		t.Fatalf("MCPTools = %v, want mcp_localtest_ping", handles.MCPTools)
	}
	if _, ok := registry.Get("mcp_localtest_ping"); !ok {
		t.Fatal("bridged MCP tool not registered in registry")
	}
	if _, ok := registry.Get("discover_tools"); !ok {
		t.Fatal("expected dynamic discovery to register discover_tools")
	}
}

func TestIsProjectTrusted_RespectsTrustStoreAndTrustedPaths(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv(envBuckleyDataDir, dataDir)
	t.Setenv("HOME", t.TempDir())

	trustedRoot := t.TempDir()
	restrictedRoot := t.TempDir()
	unknownRoot := t.TempDir()

	writeTrustFile(t, dataDir, restrictedRoot, "restricted")

	cfg := config.DefaultConfig()
	cfg.Approval.TrustedPaths = []string{trustedRoot, restrictedRoot}

	if !IsProjectTrusted(trustedRoot, cfg) {
		t.Fatal("expected path in Approval.TrustedPaths to be trusted")
	}
	if IsProjectTrusted(restrictedRoot, cfg) {
		t.Fatal("explicit restricted status in trust store must override TrustedPaths")
	}
	if IsProjectTrusted(unknownRoot, cfg) {
		t.Fatal("unknown workspace must fail closed as untrusted")
	}
}
