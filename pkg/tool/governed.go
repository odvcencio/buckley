package tool

import (
	"slices"
	"sort"
	"strings"

	"m31labs.dev/buckley/pkg/types"
)

// RequiredTierForTool infers the permission tier for a tool from its metadata.
func RequiredTierForTool(t Tool) types.PermissionTier {
	if t == nil {
		return types.TierReadOnly
	}

	return requiredTier(GetMetadata(t))
}

func requiredTier(meta ToolMetadata) types.PermissionTier {
	if meta.Impact == ImpactDestructive {
		return types.TierShellExec
	}

	switch meta.Category {
	case CategoryShell, CategoryBrowser, CategoryDelegation:
		return types.TierShellExec
	}

	if meta.Impact == ImpactModifying {
		return types.TierWorkspaceWrite
	}
	return types.TierReadOnly
}

// RequiredTier returns the inferred tier for a registered tool.
func (r *Registry) RequiredTier(name string) types.PermissionTier {
	if r == nil {
		return types.TierReadOnly
	}
	t, ok := r.Get(name)
	if !ok {
		return types.TierReadOnly
	}
	return RequiredTierForTool(t)
}

// GovernedToolNames returns the tool list after skill and arbiter filtering.
func GovernedToolNames(registry *Registry, evaluator types.RuleEvaluator, role, taskType string, baseAllowed []string, budgetUtil float64) []string {
	if registry == nil {
		return nil
	}

	tools := registry.governedTools(evaluator, role, taskType, baseAllowed, budgetUtil, false)
	names := make([]string, len(tools))
	for i, candidate := range tools {
		names[i] = strings.TrimSpace(candidate.Name())
	}
	sort.Strings(names)
	return names
}

// governedTools selects from one registry snapshot. Name-only callers need
// the full permitted pool, including tools that have yet to be discovered.
func (registry *Registry) governedTools(evaluator types.RuleEvaluator, role, taskType string, baseAllowed []string, budgetUtil float64, discoveredOnly bool) []Tool {
	if registry == nil {
		return nil
	}
	hasBaseFilter := baseAllowed != nil
	allowed := make(map[string]struct{}, len(baseAllowed))
	for _, name := range baseAllowed {
		name = strings.TrimSpace(name)
		if name != "" {
			allowed[name] = struct{}{}
		}
	}

	mode := registry.DefaultPoolMode()
	excluded := map[string]struct{}{}
	if evaluator != nil {
		result, err := evaluator.EvalStrategy("runtime/concurrency", "pool_policy", map[string]any{
			"role":        role,
			"task_type":   taskType,
			"budget_util": budgetUtil,
		})
		if err == nil {
			if resolvedMode := strings.TrimSpace(result.String("mode")); resolvedMode != "" {
				mode = resolvedMode
			}
			for _, name := range strings.Split(result.String("exclude_tools"), ",") {
				name = strings.TrimSpace(name)
				if name != "" {
					excluded[name] = struct{}{}
				}
			}
		}
	}
	if hasBaseFilter && len(allowed) == 0 {
		return nil
	}

	registry.mu.RLock()
	size := len(registry.tools)
	if hasBaseFilter {
		size = min(size, len(allowed))
	}
	discoveredOnly = discoveredOnly && registry.discoveryEnabled
	if discoveredOnly {
		size = min(size, len(registry.discoveryExposed))
	}
	tools := make([]Tool, 0, size)
	for key, candidate := range registry.tools {
		name := strings.TrimSpace(key)
		if candidate == nil || name == "" {
			continue
		}
		if _, ok := allowed[name]; hasBaseFilter && !ok {
			continue
		}
		if _, ok := excluded[name]; ok {
			continue
		}
		if _, ok := registry.discoveryExposed[name]; discoveredOnly && !ok {
			continue
		}
		tools = append(tools, candidate)
	}
	registry.mu.RUnlock()

	// Metadata can call into a plugin. Do not hold the registry lock here.
	mode = strings.ToLower(mode)
	if mode != "" && mode != "full" {
		tools = slices.DeleteFunc(tools, func(t Tool) bool { return !matchesPoolMode(GetMetadata(t), mode) })
	}
	return tools
}

// ToOpenAIFunctionsGoverned applies skill and arbiter filtering before exposing tools.
func (r *Registry) ToOpenAIFunctionsGoverned(evaluator types.RuleEvaluator, role, taskType string, baseAllowed []string, budgetUtil float64) []map[string]any {
	tools := r.governedTools(evaluator, role, taskType, baseAllowed, budgetUtil, true)
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name() < tools[j].Name() })
	functions := make([]map[string]any, len(tools))
	for i, t := range tools {
		functions[i] = ToOpenAIFunction(t)
	}
	return prioritizeOpenAIFunction(functions, "exec_program")
}

func prioritizeOpenAIFunction(functions []map[string]any, name string) []map[string]any {
	for i, function := range functions {
		definition, _ := function["function"].(map[string]any)
		if definition["name"] != name {
			continue
		}
		copy(functions[1:i+1], functions[:i])
		functions[0] = function
		break
	}
	return functions
}

func matchesPoolMode(meta ToolMetadata, mode string) bool {
	switch mode {
	case "read_only":
		return requiredTier(meta) == types.TierReadOnly
	case "standard":
		return meta.Impact != ImpactDestructive &&
			meta.Category != CategoryDelegation &&
			meta.Category != CategoryBrowser
	case "simple":
		if requiredTier(meta) == types.TierReadOnly {
			return true
		}
		switch meta.Category {
		case CategoryFilesystem, CategoryCodebase, CategoryRefactoring, CategoryAnalysis, CategoryTesting, CategoryDocumentation, CategoryPlanning, CategoryShell:
			return true
		default:
			return false
		}
	default:
		return true
	}
}
