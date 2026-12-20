package tool

import (
	"m31labs.dev/buckley/pkg/evidence"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

// SetShellOutputEvidence enables durable capture for the built-in shell tool.
func (r *Registry) SetShellOutputEvidence(store evidence.Store, sessionID string) {
	if candidate, ok := r.Get("run_shell"); ok {
		if shell, ok := candidate.(*builtin.ShellCommandTool); ok {
			shell.SetOutputEvidence(store, sessionID)
		}
	}
}

// Register registers a tool
func (r *Registry) Register(t Tool) {
	if r == nil || t == nil {
		return
	}
	r.mu.Lock()
	r.tools[t.Name()] = t
	workDir := r.workDir
	readRoots := append([]string(nil), r.readRoots...)
	deniedReadPaths := append([]string(nil), r.deniedReadPaths...)
	deniedConfigured := r.deniedReadPathsConfigured
	envConfigured := r.envConfigured
	env := make(map[string]string, len(r.env))
	for key, value := range r.env {
		env[key] = value
	}
	r.mu.Unlock()

	if workDir != "" {
		if setter, ok := t.(interface{ SetWorkDir(string) }); ok {
			setter.SetWorkDir(workDir)
		}
	}
	if len(readRoots) > 0 {
		if setter, ok := t.(interface{ SetReadRoots([]string) }); ok {
			setter.SetReadRoots(readRoots)
		}
	}
	if deniedConfigured {
		if setter, ok := t.(interface{ SetDeniedReadPaths([]string) }); ok {
			setter.SetDeniedReadPaths(deniedReadPaths)
		}
	}
	if envConfigured {
		if setter, ok := t.(interface{ SetEnv(map[string]string) }); ok {
			setter.SetEnv(env)
		}
	}
}

// Remove unregisters a tool by name.
func (r *Registry) Remove(name string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.tools, name)
	delete(r.toolKinds, name)
}

// SetToolKind associates an ACP tool_call kind with a tool name.
// Valid kinds are defined in pkg/acp/types.go (read, edit, delete, execute, etc.).
func (r *Registry) SetToolKind(toolName, kind string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.toolKinds[toolName] = kind
}

// ToolKind returns the ACP tool_call kind for a tool, or empty string if not set.
func (r *Registry) ToolKind(toolName string) string {
	if r == nil {
		return ""
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.toolKinds[toolName]
}

// Filter removes tools that do not match the predicate.
func (r *Registry) Filter(keep func(Tool) bool) {
	if r == nil || keep == nil {
		return
	}
	tools := r.snapshotToolMap()
	var remove []string
	for name, t := range tools {
		if !keep(t) {
			remove = append(remove, name)
		}
	}
	if len(remove) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, name := range remove {
		delete(r.tools, name)
	}
}

// Get returns a tool by name
func (r *Registry) Get(name string) (Tool, bool) {
	if r == nil {
		return nil, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.tools[name]
	return t, ok
}

// List returns all registered tools
func (r *Registry) List() []Tool {
	return r.snapshotTools()
}

// Hooks returns the registry hook manager.
func (r *Registry) Hooks() *HookRegistry {
	if r == nil {
		return nil
	}
	return r.hooks
}

// Use registers a middleware on the registry.
func (r *Registry) Use(mw Middleware) {
	if r == nil || mw == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.middlewares = append(r.middlewares, mw)
	r.rebuildExecutorLocked()
}
