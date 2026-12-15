package builtin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
	"m31labs.dev/buckley/pkg/config"
	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
	"m31labs.dev/buckley/pkg/scratch"
)

// ScratchPutTool stores a note in the swarm scratch space. When a parent
// swarm control socket is configured the entry is forwarded to the parent;
// otherwise it is written to the local CorkScrewDB-backed scratch store.
type ScratchPutTool struct {
	workDirAware

	// DirectStore, when non-nil, is used in-process: Put is called directly
	// on it (and it is never closed by the tool), bypassing the swarm
	// control socket, gRPC endpoint, and local store opening.
	DirectStore    scratch.Store
	DirectSwarmID  string
	DirectWorkerID string
}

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
	var directStore scratch.Store
	var directSwarmID, directWorkerID string
	if t != nil {
		directStore = t.DirectStore
		directSwarmID = t.DirectSwarmID
		directWorkerID = t.DirectWorkerID
	}
	if directStore == nil && scratch.IsDisabledByEnv() {
		return &Result{Success: true, Data: map[string]any{"disabled": true}}, nil
	}
	text, _ := params["text"].(string)
	if strings.TrimSpace(text) == "" {
		return &Result{Success: false, Error: "text parameter must be a non-empty string"}, nil
	}
	entry := scratch.Entry{
		ID:       strings.TrimSpace(swarmStringParam(params, "id")),
		SwarmID:  swarmFirstNonEmpty(swarmStringParam(params, "swarm_id"), directSwarmID, os.Getenv("BUCKLEY_SCRATCH_NAMESPACE"), os.Getenv("BUCKLEY_SWARM_ID")),
		WorkerID: swarmFirstNonEmpty(swarmStringParam(params, "worker_id"), directWorkerID, os.Getenv("BUCKLEY_WORKER_ID")),
		Kind:     strings.TrimSpace(swarmStringParam(params, "kind")),
		Symbol:   strings.TrimSpace(swarmStringParam(params, "symbol")),
		File:     strings.TrimSpace(swarmStringParam(params, "file")),
		Text:     text,
		Metadata: swarmMetadataParam(params["metadata"]),
	}

	ctx, cancel := swarmExecContext(t)
	defer cancel()

	if directStore != nil {
		saved, err := directStore.Put(ctx, entry)
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("scratch_put: %v", err)}, nil
		}
		return &Result{
			Success: true,
			Data: map[string]any{
				"entry":   saved,
				"backend": directStore.Backend(),
			},
		}, nil
	}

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

	var (
		store scratch.Store
		err   error
	)
	if grpcAddr := swarmScratchGRPCAddr(); grpcAddr != "" {
		store, err = scratch.OpenRemote(grpcAddr, configuredScratchOptions())
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("scratch_put: connect grpc scratch: %v", err)}, nil
		}
	} else {
		store, err = scratch.Open(swarmScratchDir(swarmToolRoot(t)), configuredScratchOptions())
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("scratch_put: open scratch store: %v", err)}, nil
		}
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
type ScratchQueryTool struct {
	workDirAware

	// DirectStore, when non-nil, is queried in-process (and never closed by
	// the tool), bypassing the swarm control socket, gRPC endpoint, and
	// local store opening. DirectSwarmID defaults the swarm_id filter.
	DirectStore   scratch.Store
	DirectSwarmID string
}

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
	var directStore scratch.Store
	var directSwarmID string
	if t != nil {
		directStore = t.DirectStore
		directSwarmID = t.DirectSwarmID
	}
	if directStore == nil && scratch.IsDisabledByEnv() {
		return &Result{Success: true, Data: map[string]any{"disabled": true}}, nil
	}
	query, _ := params["query"].(string)
	if strings.TrimSpace(query) == "" {
		return &Result{Success: false, Error: "query parameter must be a non-empty string"}, nil
	}
	opts := scratch.QueryOptions{
		Query:       query,
		SwarmID:     swarmFirstNonEmpty(swarmStringParam(params, "swarm_id"), directSwarmID, os.Getenv("BUCKLEY_SCRATCH_NAMESPACE")),
		WorkerID:    strings.TrimSpace(swarmStringParam(params, "worker_id")),
		Kind:        strings.TrimSpace(swarmStringParam(params, "kind")),
		Symbol:      strings.TrimSpace(swarmStringParam(params, "symbol")),
		File:        strings.TrimSpace(swarmStringParam(params, "file")),
		Limit:       parseInt(params["limit"], 0),
		LexicalOnly: parseBool(params["lexical_only"], false),
	}

	ctx, cancel := swarmExecContext(t)
	defer cancel()

	if directStore != nil {
		hits, err := directStore.Query(ctx, opts)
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
				"backend": directStore.Backend(),
			},
		}, nil
	}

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

	var (
		store scratch.Store
		err   error
	)
	if grpcAddr := swarmScratchGRPCAddr(); grpcAddr != "" {
		store, err = scratch.OpenRemote(grpcAddr, configuredScratchOptions())
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("scratch_query: connect grpc scratch: %v", err)}, nil
		}
	} else {
		store, err = scratch.Open(swarmScratchDir(swarmToolRoot(t)), configuredScratchOptions())
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("scratch_query: open scratch store: %v", err)}, nil
		}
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
type RequestScopeTool struct {
	workDirAware

	// DirectSignalFn, when non-nil, is invoked in-process instead of via the
	// swarm control socket. DirectWorkerID defaults the worker_id.
	DirectWorkerID string
	DirectSignalFn func(ctx context.Context, workerID, action, message string, resources []string) (SwarmControlActionResult, error)
}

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

	var directWorkerID string
	var directSignalFn func(ctx context.Context, workerID, action, message string, resources []string) (SwarmControlActionResult, error)
	if t != nil {
		directWorkerID = t.DirectWorkerID
		directSignalFn = t.DirectSignalFn
	}
	workerID := swarmFirstNonEmpty(swarmStringParam(params, "worker_id"), directWorkerID, os.Getenv("BUCKLEY_WORKER_ID"))

	if directSignalFn != nil {
		ctx, cancel := swarmExecContext(t)
		defer cancel()
		resp, err := directSignalFn(ctx, workerID, action, message, resources)
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("request_scope: %v", err)}, nil
		}
		return &Result{
			Success: true,
			Data: map[string]any{
				"sent":     true,
				"response": resp,
			},
		}, nil
	}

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
		WorkerID:  workerID,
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

// swarmScratchGRPCAddr returns the parent swarm CorkScrewDB gRPC endpoint, if any.
func swarmScratchGRPCAddr() string {
	return strings.TrimSpace(os.Getenv("BUCKLEY_SCRATCH_GRPC_ADDR"))
}

// RepoRecallTool searches or records persistent repository memories and
// gotchas in <workDir>/.buckley/repo.csdb.
type RepoRecallTool struct {
	workDirAware

	// DirectRepoStore, when non-nil, is used in-process for gotcha puts and
	// queries (and never closed by the tool), bypassing opening/closing
	// <workDir>/.buckley/repo.csdb and the on-disk existence check.
	DirectRepoStore scratch.Store
}

// NewRepoRecallTool returns a RepoRecallTool rooted at workDir (or cwd).
func NewRepoRecallTool(workDir ...string) *RepoRecallTool {
	t := &RepoRecallTool{}
	if len(workDir) > 0 {
		t.SetWorkDir(workDir[0])
	}
	return t
}

func (t *RepoRecallTool) Name() string { return "repo_recall" }

func (t *RepoRecallTool) Description() string {
	return "Query persistent CorkScrewDB repository memory (.buckley/repo.csdb) for historical findings or gotchas, or store a persistent gotcha with put_gotcha=true."
}

func (t *RepoRecallTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"query": {
				Type:        "string",
				Description: "Semantic or keyword query for recalling repository knowledge",
			},
			"put_gotcha": {
				Type:        "boolean",
				Description: "When true, store a persistent gotcha entry instead of searching",
				Default:     false,
			},
			"text": {
				Type:        "string",
				Description: "Gotcha text to persist when put_gotcha is true",
			},
			"kind": {
				Type:        "string",
				Description: "Optional kind filter (defaults to \"gotcha\" when storing)",
			},
			"file": {
				Type:        "string",
				Description: "Optional workspace-relative file filter or target",
			},
			"symbol": {
				Type:        "string",
				Description: "Optional symbol filter or target",
			},
			"limit": {
				Type:        "integer",
				Description: "Maximum number of hits to return (default 10)",
				Default:     10,
			},
			"lexical_only": {
				Type:        "boolean",
				Description: "Restrict search to lexical BM25 matching",
				Default:     false,
			},
		},
	}
}

func (t *RepoRecallTool) Execute(params map[string]any) (*Result, error) {
	var directStore scratch.Store
	if t != nil {
		directStore = t.DirectRepoStore
	}
	if directStore == nil && scratch.IsDisabledByEnv() {
		return &Result{Success: true, Data: map[string]any{"disabled": true}}, nil
	}
	root := swarmToolRoot(t)
	ctx, cancel := swarmExecContext(t)
	defer cancel()

	putGotcha := parseBool(params["put_gotcha"], false)
	text := strings.TrimSpace(swarmStringParam(params, "text"))
	file := strings.TrimSpace(swarmStringParam(params, "file"))
	symbol := strings.TrimSpace(swarmStringParam(params, "symbol"))
	kind := strings.TrimSpace(swarmStringParam(params, "kind"))

	if putGotcha || (text != "" && strings.TrimSpace(swarmStringParam(params, "query")) == "") {
		if text == "" {
			return &Result{Success: false, Error: "text parameter is required when storing a gotcha"}, nil
		}
		store := directStore
		var err error
		if store == nil {
			var opened scratch.Store
			opened, err = scratch.OpenRepoMemory(root, configuredScratchOptions())
			if err != nil {
				return &Result{Success: false, Error: fmt.Sprintf("repo_recall: open repo memory: %v", err)}, nil
			}
			defer opened.Close()
			store = opened
		}

		var saved scratch.Entry
		if kind == "" || kind == "gotcha" {
			saved, err = scratch.PutGotcha(ctx, store, file, symbol, text, nil)
		} else {
			saved, err = store.Put(ctx, scratch.Entry{
				Kind:   kind,
				File:   file,
				Symbol: symbol,
				Text:   text,
			})
		}
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("repo_recall: store entry: %v", err)}, nil
		}
		return &Result{
			Success: true,
			Data: map[string]any{
				"entry":   saved,
				"backend": store.Backend(),
			},
		}, nil
	}

	if directStore == nil && !scratch.RepoMemoryExists(root) {
		return &Result{
			Success: true,
			Data: map[string]any{
				"hits":   []scratch.Hit{},
				"count":  0,
				"exists": false,
			},
		}, nil
	}

	store := directStore
	if store == nil {
		opened, err := scratch.OpenRepoMemory(root, configuredScratchOptions())
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("repo_recall: open repo memory: %v", err)}, nil
		}
		defer opened.Close()
		store = opened
	}

	query := strings.TrimSpace(swarmStringParam(params, "query"))
	if query == "" {
		query = strings.TrimSpace(strings.TrimSpace(file) + " " + symbol)
	}
	if query == "" {
		query = "gotcha"
	}
	hits, err := store.Query(ctx, scratch.QueryOptions{
		Query:       query,
		Kind:        kind,
		File:        file,
		Symbol:      symbol,
		Limit:       parseInt(params["limit"], 10),
		LexicalOnly: parseBool(params["lexical_only"], false),
	})
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("repo_recall: %v", err)}, nil
	}
	if hits == nil {
		hits = []scratch.Hit{}
	}
	return &Result{
		Success: true,
		Data: map[string]any{
			"hits":    hits,
			"count":   len(hits),
			"exists":  true,
			"backend": store.Backend(),
		},
	}, nil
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
	case *RepoRecallTool:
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
	case *RepoRecallTool:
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

type escalateTool struct {
	workDirAware
	DirectWorkerID string
	DirectSignalFn func(ctx context.Context, workerID, action, message string, resources []string) (SwarmControlActionResult, error)
}

func newEscalateTool() *escalateTool {
	return &escalateTool{}
}

func (t *escalateTool) Name() string { return "escalate" }

func (t *escalateTool) Description() string {
	return "Emit a typed fault escalation trap when work cannot safely proceed within claimed resources or contract boundaries, pausing only dependent downstream workers while unrelated branches continue."
}

func (t *escalateTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"reason": {
				Type:        "string",
				Description: "Concise diagnostic explaining the boundary or contract fault",
			},
			"kind": {
				Type:        "string",
				Description: "Fault category (defaults to scope_fault)",
			},
			"requested_resources": {
				Type:        "array",
				Description: "Optional resources needed to unblock this subgraph",
				Items:       &PropertySchema{Type: "string"},
			},
		},
		Required: []string{"reason"},
	}
}

func (t *escalateTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}

func (t *escalateTool) ExecuteWithContext(ctx context.Context, params map[string]any) (*Result, error) {
	reason, _ := params["reason"].(string)
	if strings.TrimSpace(reason) == "" {
		reason, _ = params["message"].(string)
	}
	if strings.TrimSpace(reason) == "" {
		return &Result{Success: false, Error: "reason parameter must be a non-empty string"}, nil
	}
	kind := swarmStringParam(params, "kind")
	if kind == "" {
		kind = "scope_fault"
	}
	resources := swarmResourcesParam(params["requested_resources"])
	if len(resources) == 0 {
		resources = swarmResourcesParam(params["resources"])
	}

	var directWorkerID string
	var directSignalFn func(ctx context.Context, workerID, action, message string, resources []string) (SwarmControlActionResult, error)
	if t != nil {
		directWorkerID = t.DirectWorkerID
		directSignalFn = t.DirectSignalFn
	}
	workerID := swarmFirstNonEmpty(swarmStringParam(params, "worker_id"), directWorkerID, os.Getenv("BUCKLEY_WORKER_ID"))
	msg := reason
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(msg)), "["+strings.ToLower(kind)+"]") {
		msg = fmt.Sprintf("[%s] %s", kind, strings.TrimSpace(reason))
	}

	if directSignalFn != nil {
		callCtx, cancel := swarmExecContext(t)
		defer cancel()
		resp, err := directSignalFn(callCtx, workerID, "escalate", msg, resources)
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("escalate: %v", err)}, nil
		}
		return &Result{
			Success: true,
			Data: map[string]any{
				"escalated": true,
				"kind":      kind,
				"response":  resp,
			},
		}, nil
	}

	sock := swarmControlSocket()
	if sock == "" {
		return &Result{
			Success: true,
			Data: map[string]any{
				"escalated": false,
				"kind":      kind,
				"reason":    "no parent swarm control socket",
			},
		}, nil
	}

	callCtx, cancel := swarmExecContext(t)
	defer cancel()
	cli, err := NewSwarmControlClientFromSocket(sock)
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("escalate via swarm control socket: %v", err)}, nil
	}
	resp, err := cli.WorkerSignal(callCtx, SwarmWorkerSignalRequest{
		WorkerID:  workerID,
		Action:    "escalate",
		Kind:      kind,
		Message:   msg,
		Resources: resources,
	})
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("escalate via swarm control socket: %v", err)}, nil
	}
	return &Result{
		Success: true,
		Data: map[string]any{
			"escalated": true,
			"kind":      kind,
			"response":  resp,
		},
	}, nil
}

// eusociaCheckTool validates Eusocia (.eus) configs in-process for planner
// workers, reading edits from an active overlay session when present.
// spawnWorkerTool spawns additional swarm workers in-process via
// DirectAddWorkersFn (wired to the parent controller's addWorkersFn).
type spawnWorkerTool struct {
	workDirAware
	DirectWorkerID     string
	DirectAddWorkersFn func(SwarmAddRequest) (SwarmControlActionResult, error)
}

func newSpawnWorkerTool() *spawnWorkerTool {
	return &spawnWorkerTool{}
}

func (t *spawnWorkerTool) Name() string { return "spawn_worker" }

func (t *spawnWorkerTool) Description() string {
	return "Spawn one or more additional swarm workers. Pass either a workers array of worker specs or a single-worker shorthand (id, profile, initial_task, resources, depends_on, verification_command, effort)."
}

func spawnWorkerItemSchema() PropertySchema {
	return PropertySchema{
		Type:        "object",
		Description: "Worker spec (id, profile, initial_task, resources, depends_on, verification_command, effort)",
		Properties: map[string]PropertySchema{
			"id":                   {Type: "string", Description: "Optional worker ID"},
			"profile":              {Type: "string", Description: "Optional worker profile/role"},
			"initial_task":         {Type: "string", Description: "Task for the worker (required, non-empty)"},
			"resources":            {Type: "array", Description: "Optional declared resources", Items: &PropertySchema{Type: "string"}},
			"depends_on":           {Type: "array", Description: "Optional worker IDs/indices this worker depends on", Items: &PropertySchema{Type: "string"}},
			"verification_command": {Type: "string", Description: "Optional verification command"},
			"effort":               {Type: "string", Description: "Optional effort level"},
		},
		Required: []string{"initial_task"},
	}
}

func (t *spawnWorkerTool) Parameters() ParameterSchema {
	item := spawnWorkerItemSchema()
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"workers":              {Type: "array", Description: "Array of worker spec maps; each must have a non-empty initial_task", Items: &item},
			"id":                   {Type: "string", Description: "Single-worker shorthand: optional worker ID"},
			"profile":              {Type: "string", Description: "Single-worker shorthand: optional worker profile/role"},
			"initial_task":         {Type: "string", Description: "Single-worker shorthand: task for the worker (required, non-empty)"},
			"resources":            {Type: "array", Description: "Single-worker shorthand: optional declared resources", Items: &PropertySchema{Type: "string"}},
			"depends_on":           {Type: "array", Description: "Single-worker shorthand: optional dependencies", Items: &PropertySchema{Type: "string"}},
			"verification_command": {Type: "string", Description: "Single-worker shorthand: optional verification command"},
			"effort":               {Type: "string", Description: "Single-worker shorthand: optional effort level"},
		},
	}
}

func parseSpawnWorkers(params map[string]any) ([]map[string]any, string) {
	if raw, present := params["workers"]; present && raw != nil {
		var workers []map[string]any
		switch list := raw.(type) {
		case []map[string]any:
			workers = list
		case []any:
			for i, item := range list {
				m, ok := item.(map[string]any)
				if !ok {
					return nil, fmt.Sprintf("workers[%d] must be an object", i)
				}
				workers = append(workers, m)
			}
		default:
			return nil, "workers must be an array of worker spec objects"
		}
		if len(workers) == 0 {
			return nil, "workers must be a non-empty array"
		}
		out := make([]map[string]any, 0, len(workers))
		for _, w := range workers {
			cp := make(map[string]any, len(w))
			for k, v := range w {
				cp[k] = v
			}
			out = append(out, cp)
		}
		return out, ""
	}
	// Single-worker shorthand.
	keys := []string{"id", "profile", "initial_task", "resources", "depends_on", "verification_command", "effort"}
	worker := make(map[string]any)
	for _, k := range keys {
		if v, ok := params[k]; ok && v != nil {
			worker[k] = v
		}
	}
	if len(worker) == 0 {
		return nil, "workers must be a non-empty array, or pass a single-worker shorthand with initial_task"
	}
	return []map[string]any{worker}, ""
}

func (t *spawnWorkerTool) Execute(params map[string]any) (*Result, error) {
	workers, errStr := parseSpawnWorkers(params)
	if errStr != "" {
		return &Result{Success: false, Error: errStr}, nil
	}
	for i, w := range workers {
		if strings.TrimSpace(swarmStringParam(w, "initial_task")) == "" {
			return &Result{Success: false, Error: fmt.Sprintf("workers[%d].initial_task must be a non-empty string", i)}, nil
		}
	}
	var addFn func(SwarmAddRequest) (SwarmControlActionResult, error)
	if t != nil {
		addFn = t.DirectAddWorkersFn
	}
	if addFn == nil {
		return &Result{Success: false, Error: "spawn_worker: spawning is disabled (DirectAddWorkersFn is nil)"}, nil
	}
	resp, err := addFn(SwarmAddRequest{Workers: workers})
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("spawn_worker: %v", err)}, nil
	}
	if !resp.Success && strings.TrimSpace(resp.Error) != "" {
		return &Result{Success: false, Error: fmt.Sprintf("spawn_worker: %s", resp.Error)}, nil
	}
	addedIDs := resp.Added
	if addedIDs == nil {
		addedIDs = []string{}
	}
	addedIndices := resp.Targets
	if addedIndices == nil {
		addedIndices = []int{}
	}
	count := len(addedIDs)
	if count == 0 {
		count = len(addedIndices)
	}
	if count == 0 {
		count = len(workers)
	}
	return &Result{
		Success: true,
		Data: map[string]any{
			"added_ids":     addedIDs,
			"added_indices": addedIndices,
			"worker_count":  count,
		},
	}, nil
}

type eusociaCheckTool struct {
	workDirAware
}

func (t *eusociaCheckTool) Name() string { return "eusocia_check" }

func (t *eusociaCheckTool) Description() string {
	return "Validate a Eusocia (.eus) configuration in-process (syntax, dialect types, static claim disjointness, and worker claimed LOC sizing), reading active overlay edits when present."
}

func (t *eusociaCheckTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"path": {
				Type:        "string",
				Description: "Workspace-relative path to the .eus file to validate",
			},
			"check_claims": {
				Type:        "boolean",
				Description: "Validate static resource-claim disjointness across workers (default true)",
				Default:     true,
			},
		},
		Required: []string{"path"},
	}
}

func (t *eusociaCheckTool) Execute(params map[string]any) (*Result, error) {
	rawPath := strings.TrimSpace(swarmStringParam(params, "path"))
	if rawPath == "" {
		return &Result{Success: false, Error: "path parameter must be a non-empty string"}, nil
	}
	if filepath.IsAbs(rawPath) {
		return &Result{Success: false, Error: fmt.Sprintf("path %q must be workspace-relative", rawPath)}, nil
	}
	absPath, err := t.resolveRead(rawPath)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	src, err := os.ReadFile(absPath)
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("read %s: %v", rawPath, err)}, nil
	}

	workDir := t.currentWorkDir()
	checkClaims := parseBool(params["check_claims"], true)
	res, compileErr := pkgeusocia.CompileEUS(rawPath, src, pkgeusocia.CompileOptions{
		CheckClaims: checkClaims,
		WorkDir:     workDir,
	})

	diagSeen := make(map[string]struct{}, len(res.Diagnostics))
	diags := make([]string, 0, len(res.Diagnostics))
	for _, d := range res.Diagnostics {
		formatted := strings.TrimSpace(d.Format())
		if formatted == "" {
			continue
		}
		if _, dup := diagSeen[formatted]; dup {
			continue
		}
		diagSeen[formatted] = struct{}{}
		diags = append(diags, formatted)
	}

	valid := compileErr == nil && !eusocia.HasErrors(res.Diagnostics)
	if !valid && len(diags) == 0 && compileErr != nil {
		diags = append(diags, compileErr.Error())
	}

	workerCount, warnings := summarizeCompiledEUSWorkers(workDir, res)
	data := map[string]any{
		"valid":              valid,
		"path":               rawPath,
		"has_swarm":          res.HasSwarm,
		"has_pipeline_nodes": res.HasPipelineNodes,
		"worker_count":       workerCount,
		"diagnostics":        diags,
	}
	if len(warnings) > 0 {
		data["warnings"] = warnings
	}

	errMsg := ""
	if !valid {
		if len(diags) > 0 {
			errMsg = strings.Join(diags, "\n")
		} else if compileErr != nil {
			errMsg = compileErr.Error()
		}
	}
	return &Result{
		Success: valid,
		Error:   errMsg,
		Data:    data,
	}, nil
}

func summarizeCompiledEUSWorkers(workDir string, res pkgeusocia.CompileResult) (int, []string) {
	defaultProfile, _ := res.Params["profile"].(string)
	var warnings []string
	workerCount := 0
	if rawWorkers, ok := res.Params["workers"].([]any); ok {
		for idx, raw := range rawWorkers {
			wm, ok := raw.(map[string]any)
			if !ok || wm == nil {
				continue
			}
			workerCount++
			label, _ := wm["id"].(string)
			label = strings.TrimSpace(label)
			if label == "" {
				label = fmt.Sprintf("workers[%d]", idx)
			}
			profName, _ := wm["profile"].(string)
			if strings.TrimSpace(profName) == "" {
				profName = defaultProfile
			}
			writeScope := string(pkgeusocia.ProfileWriteCode)
			if prof, ok := pkgeusocia.ResolveWorkerProfile(profName); ok {
				writeScope = string(prof.WriteScope)
			}
			resources := swarmResourcesParam(wm["resources"])
			claimedLOC, claimedFiles := measureClaimedResources(workDir, resources)
			if warn := claimedLOCWarning(label, writeScope, claimedLOC, claimedFiles); warn != "" {
				warnings = append(warnings, warn)
			}
		}
	}
	if workerCount == 0 && res.IR != nil {
		specs := pkgeusocia.CollectSwarmWorkerSpecs(res.IR, nil, workDir)
		workerCount = len(specs)
		writeScope := string(pkgeusocia.ProfileWriteCode)
		if prof, ok := pkgeusocia.ResolveWorkerProfile(defaultProfile); ok {
			writeScope = string(prof.WriteScope)
		}
		for _, spec := range specs {
			claimedLOC, claimedFiles := measureClaimedResources(workDir, spec.Resources)
			if warn := claimedLOCWarning(spec.ID, writeScope, claimedLOC, claimedFiles); warn != "" {
				warnings = append(warnings, warn)
			}
		}
	}
	return workerCount, warnings
}
