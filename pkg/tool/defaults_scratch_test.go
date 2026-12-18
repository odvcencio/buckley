package tool

import (
	"os"
	"path/filepath"
	"testing"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

func TestApplyToolMiddlewareConfig_ScratchReload(t *testing.T) {
	for _, key := range []string{"BUCKLEY_SCRATCH_DISABLED", "BUCKLEY_SCRATCH", "BUCKLEY_SWARM_CONTROL_SOCKET", "BUCKLEY_SCRATCH_GRPC_ADDR", "BUCKLEY_SCRATCH_EMBEDDER", "BUCKLEY_SCRATCH_MODELS_DIR"} {
		t.Setenv(key, "")
	}
	root := t.TempDir()
	// Opening a store here would fail. A disabled tool never opens it.
	blocked := filepath.Join(root, "file")
	if err := os.WriteFile(blocked, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BUCKLEY_SCRATCH_DIR", filepath.Join(blocked, "scratch"))
	registry := NewEmptyRegistry()
	put, query, recall := builtin.NewScratchPutTool(), builtin.NewScratchQueryTool(), builtin.NewRepoRecallTool()
	registry.Register(put)
	registry.Register(query)
	registry.Register(recall)
	cfg := config.DefaultConfig()
	enabled := false
	cfg.Scratch.Enabled = &enabled
	ApplyToolMiddlewareConfig(registry, cfg)
	registry.SetWorkDir(root)
	enabled = true
	for _, tool := range []Tool{put, query, recall} {
		result, err := tool.Execute(map[string]any{"text": "example", "query": "example", "put_gotcha": true})
		if err != nil || !result.Success || result.Data["backend"] != "disabled" {
			t.Fatalf("initial %s settings: %+v %v", tool.Name(), result, err)
		}
	}
	ApplyToolMiddlewareConfig(registry, cfg)
	if result, err := put.Execute(map[string]any{"text": "enabled"}); err != nil || result.Success {
		t.Fatalf("reload should have attempted the blocked store: %+v %v", result, err)
	}
}
