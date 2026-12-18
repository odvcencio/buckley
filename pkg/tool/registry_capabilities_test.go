package tool

import (
	"testing"

	"m31labs.dev/buckley/pkg/skill"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

func TestRegistry_WorkspaceCapabilities(t *testing.T) {
	r := NewRegistry()
	t.Cleanup(func() { _ = r.Close() })
	for _, tc := range []struct {
		name, kind string
		impact     Impact
	}{
		{"read_resource", "read", ImpactReadOnly},
		{"web_search", "fetch", ImpactReadOnly},
		{"debug", "execute", ImpactDestructive},
		{"language_server", "edit", ImpactModifying},
		{"structural_edit", "edit", ImpactModifying},
	} {
		tool, ok := r.Get(tc.name)
		if !ok || r.ToolKind(tc.name) != tc.kind || GetMetadata(tool).Impact != tc.impact {
			t.Errorf("incorrect registration for %s", tc.name)
		}
	}
	skills := skill.NewRegistry()
	if err := skills.Register(&skill.Skill{Name: "guide", Description: "test", Content: "sample"}); err != nil {
		t.Fatal(err)
	}
	r.Register(&builtin.SkillActivationTool{Registry: skills})
	params := map[string]any{"uri": "skill://guide"}
	got, err := r.Execute("read_resource", params)
	if err != nil || !got.Success || got.Data["content"] != "sample" {
		t.Fatalf("resource read: %v %v", got, err)
	}
	r.Remove("activate_skill")
	if got, err := r.Execute("read_resource", params); err == nil && got.Success {
		t.Fatal("removed skill tool remained reachable")
	}
}
