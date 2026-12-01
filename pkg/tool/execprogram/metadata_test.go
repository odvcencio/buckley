package execprogram

import (
	"testing"

	"m31labs.dev/buckley/pkg/execmode"
	"m31labs.dev/buckley/pkg/tool"
)

func TestProgramTool_MetadataReflectsCapabilities(t *testing.T) {
	tests := []struct {
		name         string
		capabilities []string
		wantImpact   tool.Impact
		wantCategory tool.Category
	}{
		{
			name:         "readonly capability set",
			capabilities: execmode.ReadOnlySet,
			wantImpact:   tool.ImpactReadOnly,
			wantCategory: tool.CategoryCodebase,
		},
		{
			name:         "minimal capability set",
			capabilities: execmode.MinimalSet,
			wantImpact:   tool.ImpactReadOnly,
			wantCategory: tool.CategoryCodebase,
		},
		{
			name:         "write capability granted",
			capabilities: append(append([]string(nil), execmode.ReadOnlySet...), "files.write"),
			wantImpact:   tool.ImpactModifying,
			wantCategory: tool.CategoryShell,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pt := &ProgramTool{capabilities: tc.capabilities}
			meta := tool.GetMetadata(pt)
			if meta.Impact != tc.wantImpact {
				t.Fatalf("impact = %q, want %q", meta.Impact, tc.wantImpact)
			}
			if meta.Category != tc.wantCategory {
				t.Fatalf("category = %q, want %q", meta.Category, tc.wantCategory)
			}
			if meta == tool.DefaultMetadata() {
				t.Fatalf("ProgramTool metadata fell back to DefaultMetadata()")
			}
		})
	}
}
