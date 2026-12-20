package tool

import "strings"

// ToOpenAIFunctions converts all tools to OpenAI function calling format
func (r *Registry) ToOpenAIFunctions() []map[string]any {
	tools := r.snapshotTools()
	functions := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		functions = append(functions, ToOpenAIFunction(t))
	}
	return functions
}

// ToOpenAIFunctionsFiltered converts only allowed tools to OpenAI function format.
// A nil allowed list returns all tools; an explicitly empty list returns none.
func (r *Registry) ToOpenAIFunctionsFiltered(allowed []string) []map[string]any {
	if allowed == nil {
		return r.ToOpenAIFunctions()
	}
	if len(allowed) == 0 {
		return []map[string]any{}
	}
	allowedNames := make(map[string]struct{}, len(allowed))
	for _, name := range allowed {
		allowedNames[strings.TrimSpace(name)] = struct{}{}
	}
	tools := r.snapshotTools()
	functions := make([]map[string]any, 0, len(allowed))
	for _, t := range tools {
		if _, ok := allowedNames[strings.TrimSpace(t.Name())]; ok {
			functions = append(functions, ToOpenAIFunction(t))
		}
	}
	return functions
}
