package builtin

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/evidence"
	"m31labs.dev/buckley/pkg/skill"
)

func TestParseResourceURI(t *testing.T) {
	valid := []string{"agent://abc/path/file", "artifact://run/id", "skill://guide", "conflict://2/ours", "pr://o/r/12", "hypha://team/space/object/item"}
	for _, raw := range valid {
		if _, err := ParseResourceURI(raw); err != nil {
			t.Errorf("%s: %v", raw, err)
		}
	}
	invalid := []string{"file:///etc/passwd", "agent://a/../secret", "artifact://run", "conflict://1/mine", "skill://a/b", "agent://a/path?x=1", "hypha://team/item", "pr://owner/repo/0", "skill://user@host", "agent://id/%2e%2e", "conflict://0/ours"}
	for _, raw := range invalid {
		if _, err := ParseResourceURI(raw); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

type readerCoordinator struct {
	agentcoord.Coordinator
	run agentcoord.Run
}

func (c readerCoordinator) Status(context.Context, string) (agentcoord.Run, error) { return c.run, nil }

type readerEvidence struct {
	evidence.Store
	sensitivity evidence.Sensitivity
}

func (s readerEvidence) Get(context.Context, string) (evidence.Object, error) {
	return evidence.Object{Sensitivity: s.sensitivity, InlineBody: []byte("report")}, nil
}

func TestWorkspaceResources_EnforcesLineageAndEvidence(t *testing.T) {
	answer := `{"findings":[{"path":"foo.go"}]}`
	child := &SubagentTool{}
	coord := readerCoordinator{run: agentcoord.Run{ID: "r", ParentSessionID: "own", Result: agentcoord.Result{Answer: &answer, EvidenceRefs: []string{"public"}}}}
	provider := WorkspaceResources{Lookup: func(name string) any {
		if name == "spawn_subagent" {
			return child
		}
		return nil
	}}
	t.Setenv("BUCKLEY_EXTERNAL_RESOURCES", "")
	for _, tc := range []struct {
		session, uri, want string
		sensitivity        evidence.Sensitivity
	}{
		{"own", "agent://r/findings/0/path", "foo.go", ""},
		{"other", "agent://r/answer", "", ""},
		{"", "agent://r/answer", "", ""},
		{"own", "agent://r/findings/1/path", "", ""},
		{"own", "artifact://r/public", "report", evidence.SensitivityWorkspace},
		{"own", "artifact://r/public", "", evidence.SensitivitySecretDetected},
		{"own", "artifact://r/missing", "", evidence.SensitivityPublic},
		{"own", "pr://org/repo/7", "", ""},
	} {
		child = &SubagentTool{}
		child.SetTelemetry(nil, tc.session)
		child.SetDurability(nil, readerEvidence{sensitivity: tc.sensitivity})
		child.SetCoordinator(coord)
		u, err := ParseResourceURI(tc.uri)
		if err != nil {
			t.Fatal(err)
		}
		got, err := provider.ReadResource(context.Background(), u)
		if got != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("%s %s: got %q err=%v", tc.session, tc.uri, got, err)
		}
	}
}

func TestWorkspaceResources_SkillAndConflict(t *testing.T) {
	skills := skill.NewRegistry()
	if err := skills.Register(&skill.Skill{Name: "guide", Description: "test", Content: "read me"}); err != nil {
		t.Fatal(err)
	}
	root := resolutionTestRepo(t, "a.go", "", "diff3")
	writeFile(t, filepath.Join(root, "a.go"), conflictTestSection("left", "middle", "right", 7))
	conflicts := &ListMergeConflictsTool{}
	conflicts.SetWorkDir(root)
	sources := map[string]any{"activate_skill": &SkillActivationTool{Registry: skills}, "list_merge_conflicts": conflicts}
	reader := ResourceReadTool{Provider: WorkspaceResources{Lookup: func(name string) any { return sources[name] }}}
	for _, tc := range []struct{ uri, want string }{{"skill://guide", "read me"}, {"skill://missing", ""}, {"conflict://1/ours", "left"}, {"conflict://1/base", "middle"}, {"conflict://1/theirs", "right"}} {
		result, err := reader.Execute(map[string]any{"uri": tc.uri})
		if err != nil || result.Success != (tc.want != "") || result.Success && !strings.Contains(result.Data["content"].(string), tc.want) {
			t.Errorf("%s got %+v, %v", tc.uri, result, err)
		}
	}
	if skills.IsActive("guide") {
		t.Fatal("reading activated the skill")
	}
}
