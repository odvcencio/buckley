package tool

import (
	"fmt"
	"slices"
	"testing"

	"m31labs.dev/buckley/pkg/tool/builtin"
	"m31labs.dev/buckley/pkg/types"
)

type governedTestTool struct {
	name     string
	metadata ToolMetadata
}

func (t *governedTestTool) Name() string {
	return t.name
}

func (t *governedTestTool) Description() string {
	return t.name
}

func (t *governedTestTool) Parameters() builtin.ParameterSchema {
	return builtin.ParameterSchema{Type: "object"}
}

func (t *governedTestTool) Execute(params map[string]any) (*builtin.Result, error) {
	return &builtin.Result{Success: true}, nil
}

func (t *governedTestTool) Metadata() ToolMetadata {
	return t.metadata
}

func TestGovernedToolNames_AppliesPoolModeAndExclusions(t *testing.T) {
	registry := NewEmptyRegistry()
	registry.Register(&governedTestTool{
		name: "read_file",
		metadata: ToolMetadata{
			Category: CategoryFilesystem,
			Impact:   ImpactReadOnly,
		},
	})
	registry.Register(&governedTestTool{
		name: "write_file",
		metadata: ToolMetadata{
			Category: CategoryFilesystem,
			Impact:   ImpactModifying,
		},
	})
	registry.Register(&governedTestTool{
		name: "buckley",
		metadata: ToolMetadata{
			Category: CategoryDelegation,
			Impact:   ImpactReadOnly,
		},
	})

	evaluator := &mockEvaluator{
		results: map[[2]string]types.StrategyResult{
			{"runtime/concurrency", "pool_policy"}: {
				Params: map[string]any{
					"mode":          "standard",
					"exclude_tools": "read_file",
				},
			},
		},
	}

	got := GovernedToolNames(registry, evaluator, "interactive", "coding", nil, 0)
	if len(got) != 1 || got[0] != "write_file" {
		t.Fatalf("GovernedToolNames() = %v, want [write_file]", got)
	}
}

func TestRegistry_ToOpenAIFunctionsGoverned_RespectsAllowedTools(t *testing.T) {
	registry := NewEmptyRegistry()
	registry.Register(&governedTestTool{name: "read_file"})
	registry.Register(&governedTestTool{name: "write_file"})

	functions := registry.ToOpenAIFunctionsGoverned(nil, "interactive", "coding", []string{"write_file"}, 0)
	if len(functions) != 1 {
		t.Fatalf("expected 1 function, got %d", len(functions))
	}

	functionDef, _ := functions[0]["function"].(map[string]any)
	if functionDef["name"] != "write_file" {
		t.Fatalf("unexpected function name: %+v", functionDef)
	}
}

func TestRegistry_ToOpenAIFunctionsGoverned_EmptyAllowedMeansNoTools(t *testing.T) {
	registry := NewEmptyRegistry()
	registry.Register(&governedTestTool{name: "read_file"})
	registry.Register(&governedTestTool{name: "write_file"})

	functions := registry.ToOpenAIFunctionsGoverned(nil, "interactive", "coding", []string{}, 0)
	if len(functions) != 0 {
		t.Fatalf("expected no functions for empty allowed list, got %d", len(functions))
	}
}

func newPoolModeTestRegistry() *Registry {
	registry := NewEmptyRegistry()
	registry.Register(&governedTestTool{
		name: "read_file",
		metadata: ToolMetadata{
			Category: CategoryFilesystem,
			Impact:   ImpactReadOnly,
		},
	})
	registry.Register(&governedTestTool{
		name: "write_file",
		metadata: ToolMetadata{
			Category: CategoryFilesystem,
			Impact:   ImpactModifying,
		},
	})
	registry.Register(&governedTestTool{
		name: "buckley",
		metadata: ToolMetadata{
			Category: CategoryDelegation,
			Impact:   ImpactReadOnly,
		},
	})
	return registry
}

func TestGovernedToolNames_NoEvaluatorNoConfigKeepsFullPool(t *testing.T) {
	registry := newPoolModeTestRegistry()

	got := GovernedToolNames(registry, nil, "interactive", "coding", nil, 0)
	if len(got) != 3 {
		t.Fatalf("GovernedToolNames() = %v, want all 3 tools (default pool mode unset must not change behavior)", got)
	}
}

func TestGovernedToolNames_DefaultPoolModeAppliesWhenEvaluatorNil(t *testing.T) {
	registry := newPoolModeTestRegistry()
	registry.SetDefaultPoolMode("standard")

	got := GovernedToolNames(registry, nil, "interactive", "coding", nil, 0)
	want := []string{"read_file", "write_file"}
	if len(got) != len(want) {
		t.Fatalf("GovernedToolNames() = %v, want %v (standard mode excludes delegation tools)", got, want)
	}
	for i, name := range want {
		if got[i] != name {
			t.Fatalf("GovernedToolNames() = %v, want %v", got, want)
		}
	}
}

func TestGovernedToolNames_EvaluatorModeOverridesConfiguredDefault(t *testing.T) {
	registry := newPoolModeTestRegistry()
	registry.SetDefaultPoolMode("standard")

	evaluator := &mockEvaluator{
		results: map[[2]string]types.StrategyResult{
			{"runtime/concurrency", "pool_policy"}: {
				Params: map[string]any{"mode": "full"},
			},
		},
	}

	got := GovernedToolNames(registry, evaluator, "interactive", "coding", nil, 0)
	if len(got) != 3 {
		t.Fatalf("GovernedToolNames() = %v, want all 3 tools (evaluator mode must override configured default)", got)
	}
}

type mockEvaluator struct {
	results map[[2]string]types.StrategyResult
}

func (m *mockEvaluator) EvalStrategy(domain, name string, facts map[string]any) (types.StrategyResult, error) {
	if r, ok := m.results[[2]string{domain, name}]; ok {
		return r, nil
	}
	return types.StrategyResult{Params: map[string]any{"timeout_seconds": float64(120)}}, nil
}

type governedMetadataCounter struct {
	governedTestTool
	reads int
}

func (t *governedMetadataCounter) Metadata() ToolMetadata {
	t.reads++
	return t.metadata
}

func TestGovernedTools_RefreshSelectionAndReadMetadataOnce(t *testing.T) {
	registry := NewEmptyRegistry()
	read := &governedMetadataCounter{governedTestTool: governedTestTool{name: "read_file", metadata: ToolMetadata{Impact: ImpactReadOnly}}}
	write := &governedMetadataCounter{governedTestTool: governedTestTool{name: "write_file", metadata: ToolMetadata{Impact: ImpactModifying, Category: CategoryFilesystem}}}
	registry.Register(read)
	registry.Register(write)
	registry.EnableDynamicDiscovery([]string{"read_file"})
	registry.SetDefaultPoolMode(" READ_only ")
	allowed := []string{" write_file ", "read_file", "read_file"}
	build := func() []string {
		return functionNames(registry.ToOpenAIFunctionsGoverned(nil, "", "", allowed, 0))
	}
	if names := build(); !slices.Equal(names, []string{"read_file"}) || read.reads != 1 || write.reads != 0 {
		t.Fatalf("initial names %v, metadata reads %d and %d", names, read.reads, write.reads)
	}
	registry.SetDiscoveredTools("write_file")
	registry.SetDefaultPoolMode("SimPle")
	if names := build(); !slices.Equal(names, []string{"read_file", "write_file"}) || read.reads != 2 || write.reads != 1 {
		t.Fatalf("updated names %v, metadata reads %d and %d", names, read.reads, write.reads)
	}
	registry.SetDefaultPoolMode("read_only")
	if names := build(); !slices.Equal(names, []string{"read_file"}) || read.reads != 3 || write.reads != 2 {
		t.Fatalf("restricted names %v, metadata reads %d and %d", names, read.reads, write.reads)
	}
	allowed = []string{}
	if names := build(); len(names) != 0 {
		t.Fatalf("explicit empty allowlist exposed %v", names)
	}
}

func TestPrioritizeOpenAIFunction_PreservesOtherTools(t *testing.T) {
	for _, names := range [][]string{{"a", "b"}, {"exec_program", "a", "b"}, {"a", "exec_program", "b"}, {"a", "b", "exec_program"}} {
		var functions []map[string]any
		for _, name := range names {
			functions = append(functions, ToOpenAIFunction(&governedTestTool{name: name}))
		}
		want := []string{"a", "b"}
		if len(names) == 3 {
			want = []string{"exec_program", "a", "b"}
		}
		got := prioritizeOpenAIFunction(functions, "exec_program")
		if &got[0] != &functions[0] || !slices.Equal(functionNames(got), want) {
			t.Fatalf("promoting %v gave %v, want %v in the original slice", names, functionNames(got), want)
		}
	}
}

func BenchmarkToOpenAIFunctionsGoverned(b *testing.B) {
	registry := NewEmptyRegistry()
	for i := range 128 {
		registry.Register(&governedTestTool{name: fmt.Sprintf("tool_%03d", i)})
	}
	for _, tc := range []struct {
		name    string
		allowed []string
	}{{"full", nil}, {"narrow", []string{"tool_005", "tool_017", "tool_100"}}} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				registry.ToOpenAIFunctionsGoverned(nil, "interactive", "coding", tc.allowed, 0)
			}
		})
	}
}
