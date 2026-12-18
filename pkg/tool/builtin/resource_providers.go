package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/evidence"
	"m31labs.dev/buckley/pkg/skill"
)

// WorkspaceResources uses the host registry so scoped agents cannot reach
// tools that the host removed from their workspace.
type WorkspaceResources struct{ Lookup func(string) any }

func (p WorkspaceResources) ReadResource(ctx context.Context, uri ResourceURI) (string, error) {
	u, err := ParseResourceURI(uri.String())
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	parts := strings.Split(u.Path, "/")
	switch u.Scheme {
	case "pr", "hypha":
		return readExternalResource(ctx, u, parts)
	}
	if p.Lookup == nil {
		return "", fmt.Errorf("resource registry unavailable")
	}
	switch u.Scheme {
	case "agent", "artifact":
		t, ok := p.Lookup("spawn_subagent").(*SubagentTool)
		if !ok || t == nil {
			break
		}
		session, _, _, _ := t.runtimeContext()
		if session == "" {
			break
		}
		run, err := t.runInCurrentSession(ctx, t.getCoordinator(), parts[0])
		if err != nil {
			return "", err
		}
		if u.Scheme == "agent" {
			text := run.Result.Summary
			if run.Result.Answer != nil {
				text = *run.Result.Answer
			}
			if len(parts) == 2 && parts[1] == "answer" {
				return text, nil
			}
			if len(parts) == 2 && parts[1] == "summary" {
				return run.Result.Summary, nil
			}
			return selectAnswer(text, parts[1:])
		}
		if !slices.Contains(run.Result.EvidenceRefs, parts[1]) {
			break
		}
		t.mu.Lock()
		store := t.evidence
		t.mu.Unlock()
		if store == nil {
			break
		}
		obj, err := store.Get(ctx, parts[1])
		if err != nil {
			return "", err
		}
		if obj.Sensitivity != evidence.SensitivityWorkspace && obj.Sensitivity != evidence.SensitivityPublic {
			break
		}
		return string(obj.InlineBody), nil
	case "skill":
		t, ok := p.Lookup("activate_skill").(*SkillActivationTool)
		if !ok || t == nil || t.Registry == nil {
			break
		}
		if s, ok := t.Registry.Get(u.Path).(*skill.Skill); ok && s != nil {
			return s.GetContent(), nil
		}
	case "conflict":
		t, ok := p.Lookup("list_merge_conflicts").(*ListMergeConflictsTool)
		if !ok || t == nil {
			break
		}
		n, _ := strconv.Atoi(parts[0])
		return readConflictSide(ctx, t, n, parts[1])
	}
	return "", fmt.Errorf("resource unavailable in this session")
}

func selectAnswer(answer string, path []string) (string, error) {
	if len(answer) > 2<<20 {
		return "", fmt.Errorf("answer exceeds 2 MiB")
	}
	var v any
	dec := json.NewDecoder(strings.NewReader(answer))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil || !json.Valid([]byte(answer)) {
		return "", fmt.Errorf("agent answer is not JSON")
	}
	for _, part := range path {
		switch a := v.(type) {
		case map[string]any:
			child, ok := a[part]
			if !ok {
				return "", fmt.Errorf("field %q not found", part)
			}
			v = child
		case []any:
			n, err := strconv.Atoi(part)
			if err != nil || n < 0 || n >= len(a) {
				return "", fmt.Errorf("invalid array index")
			}
			v = a[n]
		default:
			return "", fmt.Errorf("invalid field path")
		}
	}
	if s, ok := v.(string); ok {
		return s, nil
	}
	b, err := json.Marshal(v)
	return string(b), err
}

func readConflictSide(ctx context.Context, t *ListMergeConflictsTool, n int, side string) (string, error) {
	params := map[string]any{"limit": MaxConflictFiles}
	for n > 0 && n <= 1000 {
		page, err := t.ExecuteWithContext(ctx, params)
		if err != nil {
			return "", err
		}
		if !page.Success {
			return "", fmt.Errorf("list conflicts: %s", page.Error)
		}
		files, _ := page.Data["files"].([]map[string]any)
		if n <= len(files) {
			file := files[n-1]
			path, _ := file["path"].(string)
			if !filepath.IsLocal(path) {
				return "", fmt.Errorf("conflict outside workspace")
			}
			if err := t.readDeniedError(filepath.Join(t.workDir, path)); err != nil {
				return "", err
			}
			sections, _ := file["conflicts"].([]map[string]any)
			if len(sections) == 0 {
				break
			}
			section := sections[0]
			content, ok := section[side].(string)
			if !ok {
				break
			}
			truncated, _ := section["truncated_sides"].([]string)
			b, err := json.Marshal(map[string]any{"path": file["path"], "start_line": section["start_line"], "side": side, "excerpt": content, "truncated": slices.Contains(truncated, side), "section_count": file["conflict_count"]})
			return string(b), err
		}
		cursor, _ := page.Data["next_cursor"].(string)
		if cursor == "" || len(files) == 0 {
			break
		}
		n -= len(files)
		params["cursor"] = cursor
	}
	return "", fmt.Errorf("conflict side unavailable")
}

func readExternalResource(parent context.Context, u ResourceURI, parts []string) (string, error) {
	if os.Getenv("BUCKLEY_EXTERNAL_RESOURCES") != "1" {
		return "", fmt.Errorf("external resources require BUCKLEY_EXTERNAL_RESOURCES=1")
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if u.Scheme == "pr" {
		cmd = exec.CommandContext(ctx, "gh", "pr", "view", parts[2], "--repo", parts[0]+"/"+parts[1], "--json", "number,title,body,url,state,files,reviews")
	} else {
		cmd = exec.CommandContext(ctx, "hypha", "show", u.String(), "--body")
	}
	out := newLimitedBuffer(2 << 20)
	cmd.Stdout = out
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("read %s resource: %w", u.Scheme, err)
	}
	if out.Truncated() {
		return "", fmt.Errorf("resource exceeds 2 MiB")
	}
	return out.String(), nil
}
