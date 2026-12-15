package builtin

import (
	"slices"
	"strings"
	"testing"

	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
)

func TestSwarmPrompt_AllResourcesAreDecls(t *testing.T) {
	tests := []struct {
		name      string
		resources []string
		want      bool
	}{
		{name: "nil", resources: nil, want: false},
		{name: "empty", resources: []string{}, want: false},
		{name: "single decl", resources: []string{"sample.go::decl:Hello"}, want: true},
		{name: "multiple decls", resources: []string{"a.go::decl:Foo", "pkg/b.go::decl:Bar"}, want: true},
		{name: "decls with empty entry", resources: []string{"", "a.go::decl:Foo"}, want: true},
		{name: "whole file", resources: []string{"sample.go"}, want: false},
		{name: "mixed decl and whole file", resources: []string{"a.go::decl:Foo", "b.go"}, want: false},
		{name: "only empty entry", resources: []string{""}, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := allResourcesAreDecls(tc.resources); got != tc.want {
				t.Fatalf("allResourcesAreDecls(%q) = %v, want %v", tc.resources, got, tc.want)
			}
		})
	}
}

func TestSwarmPrompt_EntityEditorAllowedTools(t *testing.T) {
	declTools := []string{"read_decl", "edit_decl", "edit_decls", "run_verification", "scratch_query", "request_scope"}

	tests := []struct {
		name      string
		resources []string
		want      []string
	}{
		{
			name:      "all decls gets six tools",
			resources: []string{"a.go::decl:Foo", "b.go::decl:Bar"},
			want:      declTools,
		},
		{
			name:      "mixed resources append read_file",
			resources: []string{"a.go::decl:Foo", "b.go"},
			want:      append(slices.Clone(declTools), "read_file"),
		},
		{
			name:      "no resources append read_file",
			resources: nil,
			want:      append(slices.Clone(declTools), "read_file"),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := entityEditorAllowedTools(tc.resources)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("entityEditorAllowedTools(%q) = %q, want %q", tc.resources, got, tc.want)
			}
		})
	}

	if got := entityEditorAllowedTools([]string{"a.go::decl:Foo"}); len(got) != 6 {
		t.Fatalf("all-decl tools = %d, want 6: %q", len(got), got)
	}
	if got := entityEditorAllowedTools([]string{"a.go::decl:Foo", "b.go"}); len(got) != 7 || !slices.Contains(got, "read_file") {
		t.Fatalf("mixed tools = %q, want 7 tools including read_file", got)
	}
}

func TestSwarmPrompt_ApplySwarmRolePreset_NarrowsDeclWorkers(t *testing.T) {
	decls := []string{"a.go::decl:Foo", "b.go::decl:Bar"}
	wholeFiles := []string{"a.go", "b.go"}

	tests := []struct {
		name      string
		role      string
		resources []string
		wantLen   int
		wantTools []string
		wantNil   bool
	}{
		{name: "implementer with decls narrows to six", role: "implementer", resources: decls, wantLen: 6},
		{name: "empty role with decls narrows to six", role: "", resources: decls, wantLen: 6},
		{name: "implementer with whole files keeps seventeen", role: "implementer", resources: wholeFiles, wantLen: 17},
		{name: "implementer without resources keeps seventeen", role: "implementer", resources: nil, wantLen: 17},
		{name: "entity_editor with decls gets six", role: "entity_editor", resources: decls, wantLen: 6, wantTools: entityEditorAllowedTools(decls)},
		{name: "entity_editor with whole files gets seven", role: "entity_editor", resources: wholeFiles, wantLen: 7, wantTools: entityEditorAllowedTools(wholeFiles)},
		{name: "empty role with whole files stays unset", role: "", resources: wholeFiles, wantNil: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := &swarmWorker{role: tc.role, resources: slices.Clone(tc.resources)}
			applySwarmRolePreset(w)
			if tc.wantNil {
				if w.allowedTools != nil {
					t.Fatalf("allowedTools = %q, want nil", w.allowedTools)
				}
				return
			}
			if len(w.allowedTools) != tc.wantLen {
				t.Fatalf("allowedTools = %q (%d tools), want %d tools", w.allowedTools, len(w.allowedTools), tc.wantLen)
			}
			if tc.wantTools != nil && !slices.Equal(w.allowedTools, tc.wantTools) {
				t.Fatalf("allowedTools = %q, want %q", w.allowedTools, tc.wantTools)
			}
		})
	}

	// A worker with explicit tools is never narrowed by the preset.
	w := &swarmWorker{role: "implementer", resources: decls, allowedTools: []string{"read_file"}}
	applySwarmRolePreset(w)
	if !slices.Equal(w.allowedTools, []string{"read_file"}) {
		t.Fatalf("explicit allowedTools = %q, want unchanged", w.allowedTools)
	}
}

func TestSwarmPrompt_BuildCompactWorkerSystemPrompt_DeterministicAndBounded(t *testing.T) {
	roles := []string{"", "recon", "scout", "planner", "architect", "implementer", "entity_editor", "tester", "red", "repairer", "refactorer", "review", "reviewer", "auditor", "debugger", "verifier", "docs"}
	for _, role := range roles {
		for _, entityMode := range []bool{false, true} {
			first := buildCompactWorkerSystemPrompt(role, entityMode)
			if len(first) == 0 {
				t.Fatalf("role %q entityMode %v: empty prompt", role, entityMode)
			}
			if len(first) > 1200 {
				t.Fatalf("role %q entityMode %v: prompt is %d bytes, want <= 1200", role, entityMode, len(first))
			}
			for i := 0; i < 5; i++ {
				if got := buildCompactWorkerSystemPrompt(role, entityMode); got != first {
					t.Fatalf("role %q entityMode %v: prompt not deterministic on call %d", role, entityMode, i)
				}
			}
			prof, hasProf := pkgeusocia.ResolveWorkerProfile(role)
			isReadOnly := hasProf && prof.WriteScope == pkgeusocia.ProfileWriteNone
			if isReadOnly {
				if strings.Contains(first, "Make the smallest correct change") || strings.Contains(first, "edit_decl") {
					t.Fatalf("read-only role %q (entityMode=%v) should not get edit instructions:\n%s", role, entityMode, first)
				}
				if !strings.Contains(strings.ToLower(first), "do not modify") {
					t.Fatalf("read-only role %q missing no-edit wording:\n%s", role, first)
				}
				if (prof.Name == "verifier" || prof.Name == "debugger") && !strings.Contains(first, "run_verification") {
					t.Fatalf("verifier role missing run_verification wording:\n%s", first)
				}
			} else if entityMode {
				for _, tool := range []string{"read_decl", "edit_decl", "edit_decls", "run_verification"} {
					if !strings.Contains(first, tool) {
						t.Fatalf("entity prompt (role %q) missing %q:\n%s", role, tool, first)
					}
				}
			}
		}
	}

	// Entity-mode prompts are identical for every worker sharing the mode.
	if a, b := buildCompactWorkerSystemPrompt("implementer", true), buildCompactWorkerSystemPrompt("implementer", true); a != b {
		t.Fatalf("entity prompts differ:\n%q\n%q", a, b)
	}
}

func TestBuildCompactWorkerSystemPrompt_ParallelAndBatchedEditsGuidance(t *testing.T) {
	for _, tc := range []struct {
		role       string
		entityMode bool
		wantEdit   bool
	}{
		{role: "implementer", entityMode: false, wantEdit: true},
		{role: "", entityMode: false, wantEdit: true},
		{role: "implementer", entityMode: true, wantEdit: true},
		{role: "entity_editor", entityMode: false, wantEdit: true},
		{role: "recon", entityMode: false, wantEdit: false},
		{role: "verifier", entityMode: false, wantEdit: false},
	} {
		prompt := buildCompactWorkerSystemPrompt(tc.role, tc.entityMode)
		if !strings.Contains(prompt, "in parallel in a single turn") {
			t.Fatalf("role %q entityMode=%v: missing parallel read/search guidance:\n%s", tc.role, tc.entityMode, prompt)
		}
		if tc.wantEdit {
			for _, want := range []string{"batch multiple edits to one file", "edit_file's edits array", "edit_decls"} {
				if !strings.Contains(prompt, want) {
					t.Fatalf("role %q entityMode=%v: missing %q guidance:\n%s", tc.role, tc.entityMode, want, prompt)
				}
			}
		} else if strings.Contains(prompt, "batch multiple edits") {
			t.Fatalf("read-only role %q should not get edit-batching guidance:\n%s", tc.role, prompt)
		}
		if again := buildCompactWorkerSystemPrompt(tc.role, tc.entityMode); again != prompt {
			t.Fatalf("role %q entityMode=%v: prompt not byte-identical across calls", tc.role, tc.entityMode)
		}
	}
}

func TestSwarmPrompt_BuildCacheAlignedWorkerPrompt_Ordering(t *testing.T) {
	tests := []struct {
		name         string
		sharedPrefix string
		workerCtx    string
		task         string
		want         string
	}{
		{name: "all parts", sharedPrefix: "SHARED", workerCtx: "WORKER", task: "TASK", want: "SHARED\n\nWORKER\n\nTASK"},
		{name: "empty worker context skipped", sharedPrefix: "SHARED", workerCtx: "", task: "TASK", want: "SHARED\n\nTASK"},
		{name: "empty shared prefix skipped", sharedPrefix: "", workerCtx: "WORKER", task: "TASK", want: "WORKER\n\nTASK"},
		{name: "empty task skipped", sharedPrefix: "SHARED", workerCtx: "WORKER", task: "", want: "SHARED\n\nWORKER"},
		{name: "all empty", sharedPrefix: "", workerCtx: "", task: "", want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := buildCacheAlignedWorkerPrompt(tc.sharedPrefix, tc.workerCtx, tc.task); got != tc.want {
				t.Fatalf("buildCacheAlignedWorkerPrompt = %q, want %q", got, tc.want)
			}
		})
	}

	got := buildCacheAlignedWorkerPrompt("SHARED", "WORKER", "TASK")
	if strings.Index(got, "SHARED") > strings.Index(got, "WORKER") || strings.Index(got, "WORKER") > strings.Index(got, "TASK") {
		t.Fatalf("prompt ordering wrong: %q", got)
	}
}

func TestParseSwarmWorker_ProfileResolutionAndPresets(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")

	if _, err := parseSwarmWorker(map[string]any{
		"model":        "m1",
		"initial_task": "x",
		"profile":      "recon",
		"role":         "tester",
	}, 0, 60, swarmDefaults{}); err == nil || !strings.Contains(err.Error(), "conflicting") {
		t.Fatalf("expected conflicting profile/role error, got %v", err)
	}

	w, err := parseSwarmWorker(map[string]any{
		"model":        "m1",
		"initial_task": "audit pkg",
		"profile":      "architect",
	}, 0, 60, swarmDefaults{})
	if err != nil {
		t.Fatalf("parseSwarmWorker(architect): %v", err)
	}
	if w.profile != "planner" || w.role != "planner" {
		t.Fatalf("w = (profile=%q, role=%q), want (planner, planner)", w.profile, w.role)
	}
	if w.contextFoldToolCalls == nil || *w.contextFoldToolCalls != 10 || w.onScopeFault != "escalate" {
		t.Fatalf("planner defaults not applied: fold=%v fault=%q", w.contextFoldToolCalls, w.onScopeFault)
	}

	fake := newSwarmQueueFake(2)
	res, err := (&SubagentTool{}).swarm(t.Context(), fake, map[string]any{
		"dry_run": true,
		"profile": "auditor",
		"model":   "m1",
		"workers": []any{
			map[string]any{"id": "a1", "initial_task": "audit a"},
			map[string]any{"id": "t1", "profile": "tester", "initial_task": "test t"},
		},
	}, false)
	if err != nil || !res.Success {
		t.Fatalf("dry_run profile swarm: res=%+v err=%v", res, err)
	}
	previews := res.Data["workers"].([]map[string]any)
	if previews[0]["profile"] != "auditor" || previews[0]["write_scope"] != "none" {
		t.Fatalf("worker 0 preview = %+v", previews[0])
	}
	if previews[1]["profile"] != "tester" || previews[1]["write_scope"] != "tests" {
		t.Fatalf("worker 1 preview = %+v", previews[1])
	}
}
