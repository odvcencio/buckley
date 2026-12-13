package builtin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/scratch"
)

// ScratchPutTool stores a note in the swarm scratch space. When a parent
// swarm control socket is configured the entry is forwarded to the parent;
// otherwise it is written to the local CorkScrewDB-backed scratch store.
type ScratchPutTool struct{ workDirAware }

// NewScratchPutTool returns a ScratchPutTool rooted at workDir (or the
// current working directory when omitted).
func NewScratchPutTool(workDir ...string) *ScratchPutTool {
	t := &ScratchPutTool{}
	if len(workDir) > 0 {
		t.SetWorkDir(workDir[0])
	}
	return t
}

// configuredScratchOptions loads the shared Buckley config and returns the
// scratch embedder settings from it, falling back to defaults when the
// config cannot be loaded.
func configuredScratchOptions() scratch.Options {
	opts := scratch.Options{}
	cfg, err := config.Load()
	if err == nil && cfg != nil {
		opts.Disabled = !cfg.Scratch.IsEnabled()
		opts.Embedder = cfg.Scratch.EffectiveEmbedder()
		opts.EmbedderDim = cfg.Scratch.EmbedderDim
		opts.ModelsDir = cfg.Scratch.EffectiveModelsDir()
	}
	return opts
}

func (t *ScratchPutTool) Name() string { return "scratch_put" }

func (t *ScratchPutTool) Description() string {
	return "Store a note in the shared swarm scratch space (local CorkScrewDB store, or the parent swarm via the control socket when configured)."
}

func (t *ScratchPutTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"text": {
				Type:        "string",
				Description: "Text of the scratch entry to store",
			},
			"id": {
				Type:        "string",
				Description: "Optional stable entry ID (generated when omitted)",
			},
			"kind": {
				Type:        "string",
				Description: "Optional entry kind/category used as a query filter",
			},
			"symbol": {
				Type:        "string",
				Description: "Optional symbol the entry relates to",
			},
			"file": {
				Type:        "string",
				Description: "Optional file the entry relates to",
			},
			"swarm_id": {
				Type:        "string",
				Description: "Optional swarm ID (defaults to BUCKLEY_SWARM_ID)",
			},
			"worker_id": {
				Type:        "string",
				Description: "Optional worker ID (defaults to BUCKLEY_WORKER_ID)",
			},
			"metadata": {
				Type:                 "object",
				Description:          "Optional string metadata attached to the entry",
				AdditionalProperties: true,
			},
		},
		Required: []string{"text"},
	}
}

func (t *ScratchPutTool) Execute(params map[string]any) (*Result, error) {
	if scratch.IsDisabledByEnv() {
		return &Result{Success: true, Data: map[string]any{"disabled": true}}, nil
	}
	text, _ := params["text"].(string)
	if strings.TrimSpace(text) == "" {
		return &Result{Success: false, Error: "text parameter must be a non-empty string"}, nil
	}
	entry := scratch.Entry{
		ID:       strings.TrimSpace(swarmStringParam(params, "id")),
		SwarmID:  swarmFirstNonEmpty(swarmStringParam(params, "swarm_id"), os.Getenv("BUCKLEY_SWARM_ID")),
		WorkerID: swarmFirstNonEmpty(swarmStringParam(params, "worker_id"), os.Getenv("BUCKLEY_WORKER_ID")),
		Kind:     strings.TrimSpace(swarmStringParam(params, "kind")),
		Symbol:   strings.TrimSpace(swarmStringParam(params, "symbol")),
		File:     strings.TrimSpace(swarmStringParam(params, "file")),
		Text:     text,
		Metadata: swarmMetadataParam(params["metadata"]),
	}

	ctx, cancel := swarmExecContext(t)
	defer cancel()

	if sock := swarmControlSocket(); sock != "" {
		cli, err := NewSwarmControlClientFromSocket(sock)
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("scratch_put via swarm control socket: %v", err)}, nil
		}
		resp, err := cli.ScratchPut(ctx, entry)
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("scratch_put via swarm control socket: %v", err)}, nil
		}
		backend := resp.Backend
		if strings.TrimSpace(backend) == "" {
			backend = "swarm-control"
		}
		return &Result{
			Success: true,
			Data: map[string]any{
				"entry":   resp.Entry,
				"backend": backend,
			},
		}, nil
	}

	store, err := scratch.Open(swarmScratchDir(swarmToolRoot(t)), configuredScratchOptions())
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("scratch_put: open scratch store: %v", err)}, nil
	}
	defer store.Close()

	saved, err := store.Put(ctx, entry)
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("scratch_put: %v", err)}, nil
	}
	return &Result{
		Success: true,
		Data: map[string]any{
			"entry":   saved,
			"backend": store.Backend(),
		},
	}, nil
}

// ScratchQueryTool searches the swarm scratch space, forwarding to the
// parent swarm via the control socket when configured.
type ScratchQueryTool struct{ workDirAware }

// NewScratchQueryTool returns a ScratchQueryTool rooted at workDir (or the
// current working directory when omitted).
func NewScratchQueryTool(workDir ...string) *ScratchQueryTool {
	t := &ScratchQueryTool{}
	if len(workDir) > 0 {
		t.SetWorkDir(workDir[0])
	}
	return t
}

func (t *ScratchQueryTool) Name() string { return "scratch_query" }

func (t *ScratchQueryTool) Description() string {
	return "Search the shared swarm scratch space (local CorkScrewDB store, or the parent swarm via the control socket when configured)."
}

func (t *ScratchQueryTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"query": {
				Type:        "string",
				Description: "Search query text",
			},
			"kind": {
				Type:        "string",
				Description: "Optional kind/category filter",
			},
			"worker_id": {
				Type:        "string",
				Description: "Optional worker ID filter",
			},
			"swarm_id": {
				Type:        "string",
				Description: "Optional swarm ID filter",
			},
			"symbol": {
				Type:        "string",
				Description: "Optional symbol filter",
			},
			"file": {
				Type:        "string",
				Description: "Optional file filter",
			},
			"limit": {
				Type:        "integer",
				Description: "Maximum number of hits to return (default 10)",
				Default:     10,
			},
			"lexical_only": {
				Type:        "boolean",
				Description: "Restrict search to lexical (BM25) matching",
				Default:     false,
			},
		},
		Required: []string{"query"},
	}
}

func (t *ScratchQueryTool) Execute(params map[string]any) (*Result, error) {
	if scratch.IsDisabledByEnv() {
		return &Result{Success: true, Data: map[string]any{"disabled": true}}, nil
	}
	query, _ := params["query"].(string)
	if strings.TrimSpace(query) == "" {
		return &Result{Success: false, Error: "query parameter must be a non-empty string"}, nil
	}
	opts := scratch.QueryOptions{
		Query:       query,
		SwarmID:     strings.TrimSpace(swarmStringParam(params, "swarm_id")),
		WorkerID:    strings.TrimSpace(swarmStringParam(params, "worker_id")),
		Kind:        strings.TrimSpace(swarmStringParam(params, "kind")),
		Symbol:      strings.TrimSpace(swarmStringParam(params, "symbol")),
		File:        strings.TrimSpace(swarmStringParam(params, "file")),
		Limit:       parseInt(params["limit"], 0),
		LexicalOnly: parseBool(params["lexical_only"], false),
	}

	ctx, cancel := swarmExecContext(t)
	defer cancel()

	if sock := swarmControlSocket(); sock != "" {
		cli, err := NewSwarmControlClientFromSocket(sock)
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("scratch_query via swarm control socket: %v", err)}, nil
		}
		resp, err := cli.ScratchQuery(ctx, opts)
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("scratch_query via swarm control socket: %v", err)}, nil
		}
		hits := resp.Hits
		if hits == nil {
			hits = []scratch.Hit{}
		}
		count := resp.Count
		if count == 0 {
			count = len(hits)
		}
		backend := resp.Backend
		if strings.TrimSpace(backend) == "" {
			backend = "swarm-control"
		}
		return &Result{
			Success: true,
			Data: map[string]any{
				"hits":    hits,
				"count":   count,
				"backend": backend,
			},
		}, nil
	}

	store, err := scratch.Open(swarmScratchDir(swarmToolRoot(t)), configuredScratchOptions())
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("scratch_query: open scratch store: %v", err)}, nil
	}
	defer store.Close()

	hits, err := store.Query(ctx, opts)
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("scratch_query: %v", err)}, nil
	}
	if hits == nil {
		hits = []scratch.Hit{}
	}
	return &Result{
		Success: true,
		Data: map[string]any{
			"hits":    hits,
			"count":   len(hits),
			"backend": store.Backend(),
		},
	}, nil
}

// RequestScopeTool signals the parent swarm that a worker needs to expand
// its scope, ask the parent/operator something, or is blocked.
type RequestScopeTool struct{ workDirAware }

// NewRequestScopeTool returns a RequestScopeTool rooted at workDir (or the
// current working directory when omitted).
func NewRequestScopeTool(workDir ...string) *RequestScopeTool {
	t := &RequestScopeTool{}
	if len(workDir) > 0 {
		t.SetWorkDir(workDir[0])
	}
	return t
}

func (t *RequestScopeTool) Name() string { return "request_scope" }

func (t *RequestScopeTool) Description() string {
	return "Signal the parent swarm: expand_scope requests broader resources, ask asks the parent/operator a question, and blocked reports that the worker cannot proceed."
}

func (t *RequestScopeTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"action": {
				Type:        "string",
				Description: "One of expand_scope, ask, or blocked",
				Enum:        []string{"expand_scope", "ask", "blocked"},
			},
			"message": {
				Type:        "string",
				Description: "Explanation of the request or blocker",
			},
			"resources": {
				Type:        "array",
				Description: "Optional resource paths/URLs needed",
				Items:       &PropertySchema{Type: "string"},
			},
		},
		Required: []string{"action", "message"},
	}
}

func (t *RequestScopeTool) Execute(params map[string]any) (*Result, error) {
	action := strings.TrimSpace(swarmStringParam(params, "action"))
	switch action {
	case "expand_scope", "ask", "blocked":
	default:
		return &Result{Success: false, Error: "action parameter must be one of expand_scope, ask, blocked"}, nil
	}
	message, _ := params["message"].(string)
	if strings.TrimSpace(message) == "" {
		return &Result{Success: false, Error: "message parameter must be a non-empty string"}, nil
	}
	resources := swarmResourcesParam(params["resources"])

	sock := swarmControlSocket()
	if sock == "" {
		return &Result{
			Success: true,
			Data: map[string]any{
				"sent":   false,
				"reason": "no parent swarm control socket",
			},
		}, nil
	}

	ctx, cancel := swarmExecContext(t)
	defer cancel()

	cli, err := NewSwarmControlClientFromSocket(sock)
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("request_scope via swarm control socket: %v", err)}, nil
	}
	resp, err := cli.WorkerSignal(ctx, SwarmWorkerSignalRequest{
		WorkerID:  os.Getenv("BUCKLEY_WORKER_ID"),
		Action:    action,
		Message:   message,
		Resources: resources,
	})
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("request_scope via swarm control socket: %v", err)}, nil
	}
	return &Result{
		Success: true,
		Data: map[string]any{
			"sent":     true,
			"response": resp,
		},
	}, nil
}

// swarmControlSocket returns the configured parent swarm control socket, if any.
func swarmControlSocket() string {
	return strings.TrimSpace(os.Getenv("BUCKLEY_SWARM_CONTROL_SOCKET"))
}

// swarmToolRoot resolves the effective work directory for a tool whose
// embedded workDirAware may be unset (nil tools fall back to the cwd).
func swarmToolRoot(t any) string {
	var workDir string
	switch tool := t.(type) {
	case *ScratchPutTool:
		if tool != nil {
			workDir = tool.workDir
		}
	case *ScratchQueryTool:
		if tool != nil {
			workDir = tool.workDir
		}
	case *RequestScopeTool:
		if tool != nil {
			workDir = tool.workDir
		}
	}
	root := strings.TrimSpace(workDir)
	if root != "" {
		return root
	}
	if cwd, err := os.Getwd(); err == nil && strings.TrimSpace(cwd) != "" {
		return cwd
	}
	return "."
}

func swarmExecContext(t any) (context.Context, context.CancelFunc) {
	switch tool := t.(type) {
	case *ScratchPutTool:
		if tool != nil {
			return tool.execContext()
		}
	case *ScratchQueryTool:
		if tool != nil {
			return tool.execContext()
		}
	case *RequestScopeTool:
		if tool != nil {
			return tool.execContext()
		}
	}
	return context.WithCancel(context.Background())
}

// swarmScratchDir resolves the local scratch store directory, honoring
// BUCKLEY_SCRATCH_DIR before defaulting to <root>/.buckley/scratch.csdb.
func swarmScratchDir(root string) string {
	if dir := strings.TrimSpace(os.Getenv("BUCKLEY_SCRATCH_DIR")); dir != "" {
		return dir
	}
	return filepath.Join(root, ".buckley", "scratch.csdb")
}

func swarmStringParam(params map[string]any, key string) string {
	if params == nil {
		return ""
	}
	if s, ok := params[key].(string); ok {
		return s
	}
	return ""
}

func swarmFirstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func swarmMetadataParam(v any) map[string]string {
	switch m := v.(type) {
	case map[string]string:
		if len(m) == 0 {
			return nil
		}
		out := make(map[string]string, len(m))
		for k, val := range m {
			out[k] = val
		}
		return out
	case map[string]any:
		if len(m) == 0 {
			return nil
		}
		out := make(map[string]string, len(m))
		for k, val := range m {
			if val == nil {
				continue
			}
			if s, ok := val.(string); ok {
				out[k] = s
			} else {
				out[k] = fmt.Sprint(val)
			}
		}
		return out
	default:
		return nil
	}
}

func swarmResourcesParam(v any) []string {
	resources := []string{}
	appendString := func(s string) {
		if strings.TrimSpace(s) != "" {
			resources = append(resources, s)
		}
	}
	switch r := v.(type) {
	case []string:
		for _, s := range r {
			appendString(s)
		}
	case []any:
		for _, item := range r {
			if s, ok := item.(string); ok {
				appendString(s)
			}
		}
	case string:
		appendString(r)
	}
	return resources
}
