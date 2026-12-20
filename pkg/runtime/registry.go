// Package runtime provides Buckley's shared runtime composition root for tool
// registries across TUI, Headless, Goal Engine, and CLI Agent surfaces.
package runtime

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/embeddings"
	"m31labs.dev/buckley/pkg/mcp"
	"m31labs.dev/buckley/pkg/policy"
	"m31labs.dev/buckley/pkg/telemetry"
	"m31labs.dev/buckley/pkg/tool"
	"m31labs.dev/buckley/pkg/types"
)

const (
	envBuckleyDataDir    = "BUCKLEY_DATA_DIR"
	projectTrustFileName = "project-trust.json"
)

// PermissionOptions configures the layered glob-permission middleware installed
// by BuildPermissionGate and InstallPermissionMiddleware.
type PermissionOptions struct {
	WorkDir         string
	Posture         string
	Evaluator       types.RuleEvaluator
	ParkedSink      policy.ParkedDecisionSink
	ApprovalHandler tool.PermissionApprovalHandler
	RequireApproval bool
}

// RegistryOptions controls how ConfigureToolRegistry configures a shared
// tool.Registry across Buckley execution surfaces.
type RegistryOptions struct {
	Config           *config.Config
	WorkDir          string
	SessionID        string
	Telemetry        *telemetry.Hub
	DefaultMaxOutput int

	// DB, when set, enables offline semantic search tools backed by the
	// shared embeddings table unless SkipSemanticSearch is set (or
	// embeddings are disabled in Config).
	DB                 *sql.DB
	SkipSemanticSearch bool

	// Permissions installs tool.NewPermissionMiddleware unless SkipPermissions is set.
	SkipPermissions bool
	Permissions     PermissionOptions

	// Plugins & hooks. Repo-local directories (./.buckley/plugins, ./plugins)
	// are auto-loaded only when the workspace is explicitly trusted.
	SkipPlugins         bool
	SkipHooks           bool
	DeferHookActivation bool
	ProjectTrusted      *bool
	PluginDirs          []string

	// MCP servers configured via Config.MCP.
	SkipMCP        bool
	FailOnMCPError bool

	// Dynamic tool discovery working set.
	SkipDynamicDiscovery bool
	DiscoveryCoreTools   []string
}

// RegistryHandles owns background resources attached to a configured tool
// registry (plugin hook processes and MCP client connections). Callers must
// Close it on shutdown. When DeferHookActivation is set, callers must call
// Activate once the session is published.
type RegistryHandles struct {
	mu             sync.Mutex
	Hooks          *tool.ConfiguredHooks
	MCPManager     *mcp.Manager
	MCPTools       []string
	ProjectTrusted bool
	Warnings       []string
	closed         bool
	closers        []io.Closer
	coordination   *tool.Registry
}

// Activate starts deferred plugin hooks, if any were prepared.
func (h *RegistryHandles) Activate() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	hooks := h.Hooks
	closed := h.closed
	h.mu.Unlock()
	if closed {
		return fmt.Errorf("runtime registry handles closed before activation")
	}
	if hooks == nil {
		return nil
	}
	return hooks.Activate()
}

// Close releases all attached plugin hooks, MCP server connections, and
// any additional closers registered during configuration (such as the
// semantic-search embedder).
// It is safe to call on nil handles or repeatedly.
func (h *RegistryHandles) Close() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	hooks := h.Hooks
	mcpMgr := h.MCPManager
	coordination := h.coordination
	closers := h.closers
	h.closers = nil
	h.mu.Unlock()

	var errs []error
	if hooks != nil {
		if err := hooks.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close plugin hooks: %w", err))
		}
	}
	if mcpMgr != nil {
		if err := mcpMgr.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close mcp manager: %w", err))
		}
	}
	if coordination != nil {
		if err := coordination.CloseCoordination(); err != nil {
			errs = append(errs, fmt.Errorf("close coordination: %w", err))
		}
	}
	for _, closer := range closers {
		if closer == nil {
			continue
		}
		if err := closer.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close registry handle: %w", err))
		}
	}
	return errors.Join(errs...)
}

// BuildPermissionGate constructs the canonical 3-layer permission gate
// (posture -> project -> user -> built-in defaults) from cfg and opts.
func BuildPermissionGate(cfg *config.Config, opts PermissionOptions) *tool.PermissionGate {
	postureName := strings.TrimSpace(opts.Posture)
	if postureName == "" && cfg != nil {
		postureName = cfg.Postures.Default
	}
	posture := policy.SelectPosture(postureName)

	var postureCfg config.PostureConfig
	var permissions config.PermissionsConfig
	if cfg != nil {
		postureCfg = cfg.Postures.Layers[posture]
		permissions = cfg.Permissions
	}

	workspaceRoot := strings.TrimSpace(opts.WorkDir)
	if cfg != nil && strings.TrimSpace(cfg.Sandbox.WorkspacePath) != "" {
		configuredRoot := strings.TrimSpace(cfg.Sandbox.WorkspacePath)
		if !filepath.IsAbs(configuredRoot) && workspaceRoot != "" {
			configuredRoot = filepath.Join(workspaceRoot, configuredRoot)
		}
		workspaceRoot = configuredRoot
	}

	return &tool.PermissionGate{
		Layers: []policy.PermissionLayer{
			{Name: "posture:" + posture, Rules: postureCfg.Rules},
			{Name: "project", Rules: permissions.Project},
			{Name: "user", Rules: permissions.User},
		},
		WorkspaceRoot:     workspaceRoot,
		Posture:           posture,
		ParkAskDecisions:  postureCfg.ParkAskDecisions,
		Evaluator:         opts.Evaluator,
		ParkedSink:        opts.ParkedSink,
		ApprovalHandler:   opts.ApprovalHandler,
		RequireApproval:   opts.RequireApproval,
		AllowAgentHarness: permissions.AllowAgentHarness,
	}
}

// InstallPermissionMiddleware attaches the canonical layered permission
// middleware to registry.
func InstallPermissionMiddleware(registry *tool.Registry, cfg *config.Config, opts PermissionOptions) {
	if registry == nil {
		return
	}
	registry.Use(tool.NewPermissionMiddleware(BuildPermissionGate(cfg, opts)))
}

// ConfigureToolRegistry uniformly wires middleware configuration, container
// sandboxing, project-trust-gated plugins and hooks, configured MCP servers,
// working directory, layered permissions, and dynamic discovery onto registry.
func ConfigureToolRegistry(ctx context.Context, registry *tool.Registry, opts RegistryOptions) (*RegistryHandles, error) {
	if registry == nil {
		return nil, fmt.Errorf("runtime: tool registry is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	workDir := strings.TrimSpace(opts.WorkDir)
	trusted := IsProjectTrusted(workDir, opts.Config)
	if opts.ProjectTrusted != nil {
		trusted = *opts.ProjectTrusted
	}

	handles := &RegistryHandles{
		ProjectTrusted: trusted,
	}

	tool.ApplyToolMiddlewareConfig(registry, opts.Config)
	if (opts.Config == nil || opts.Config.ToolMiddleware.MaxResultBytes <= 0) && opts.DefaultMaxOutput > 0 {
		registry.SetMaxOutputBytes(opts.DefaultMaxOutput)
	}
	if opts.Config != nil && workDir != "" {
		registry.ConfigureContainers(opts.Config, workDir)
	}

	pluginDirs := resolvePluginDirs(opts.PluginDirs, workDir, trusted)
	if !opts.SkipPlugins && len(pluginDirs) > 0 {
		if err := registry.LoadExternalFromMultipleDirs(pluginDirs); err != nil {
			msg := fmt.Sprintf("failed to load some plugins: %v", err)
			handles.Warnings = append(handles.Warnings, msg)
			slog.Warn("runtime plugin discovery failed", "error", err)
		}
	}

	// Apply telemetry and session lineage after plugin registration so a plugin
	// cannot replace built-ins with an unscoped spawn tool.
	if strings.TrimSpace(opts.SessionID) != "" && opts.Telemetry != nil {
		registry.EnableTelemetry(opts.Telemetry, opts.SessionID)
	} else if strings.TrimSpace(opts.SessionID) != "" {
		registry.EnableTelemetry(nil, opts.SessionID)
	}

	if !opts.SkipSemanticSearch && opts.DB != nil && (opts.Config == nil || opts.Config.Embeddings.IsEnabled()) {
		localOpts := embeddings.LocalOptions{}
		if opts.Config != nil {
			localOpts.Model = opts.Config.Embeddings.EffectiveModel()
			localOpts.Dim = opts.Config.Embeddings.Dim
			localOpts.ModelsDir = opts.Config.Embeddings.EffectiveModelsDir()
		}
		searcher, prov, err := embeddings.NewLocalSearcher(opts.DB, localOpts)
		if err != nil {
			msg := fmt.Sprintf("failed to initialize semantic search: %v", err)
			handles.Warnings = append(handles.Warnings, msg)
			slog.Warn("runtime semantic search initialization failed", "error", err)
		} else {
			registry.EnableSemanticSearch(searcher)
			handles.closers = append(handles.closers, prov)
		}
	}

	if !opts.SkipMCP && opts.Config != nil && opts.Config.MCP.Enabled {
		manager, err := mcp.ManagerFromConfig(ctx, opts.Config.MCP)
		if manager != nil {
			handles.MCPManager = manager
			handles.MCPTools = tool.RegisterMCPTools(registry, manager, opts.Config.MCP)
		}
		if err != nil {
			if opts.FailOnMCPError {
				_ = handles.Close()
				return nil, fmt.Errorf("configure MCP servers: %w", err)
			}
			msg := fmt.Sprintf("failed to connect some MCP servers: %v", err)
			handles.Warnings = append(handles.Warnings, msg)
			slog.Warn("runtime MCP initialization had errors", "error", err)
		}
	}

	if workDir != "" {
		registry.SetWorkDir(workDir)
		if opts.Config != nil {
			registry.SetDeniedReadPaths(append(append([]string(nil), opts.Config.Approval.DeniedPaths...), opts.Config.Sandbox.DeniedPaths...))
			if roots, err := config.ResolveReadRoots(workDir, opts.Config.Tools.ReadRoots); err == nil {
				registry.SetReadRoots(roots)
			}
		}
	}

	if !opts.SkipPermissions {
		permOpts := opts.Permissions
		if strings.TrimSpace(permOpts.WorkDir) == "" {
			permOpts.WorkDir = workDir
		}
		InstallPermissionMiddleware(registry, opts.Config, permOpts)
	}

	if !opts.SkipDynamicDiscovery {
		registry.EnableDynamicDiscovery(opts.DiscoveryCoreTools)
	}

	if !opts.SkipHooks && opts.Config != nil && opts.Config.Hooks.Enabled && len(pluginDirs) > 0 {
		timeout := time.Duration(opts.Config.Hooks.DefaultTimeoutMs) * time.Millisecond
		hooks, err := registry.PrepareConfiguredHooksFromDirs(true, timeout, pluginDirs)
		if err != nil {
			_ = handles.Close()
			return nil, fmt.Errorf("prepare plugin hooks: %w", err)
		}
		handles.Hooks = hooks
		if !opts.DeferHookActivation && hooks != nil {
			if err := hooks.Activate(); err != nil {
				_ = handles.Close()
				return nil, fmt.Errorf("activate plugin hooks: %w", err)
			}
		}
	}

	if strings.TrimSpace(opts.SessionID) != "" {
		expose := !(opts.Config != nil && slices.Contains(opts.Config.Approval.DeniedTools, "graft_coord"))
		handles.coordination = registry
		if err := registry.StartCoordination(workDir, opts.SessionID, opts.SessionID, "", nil, expose); err != nil {
			_ = handles.Close()
			return nil, fmt.Errorf("start coordination: %w", err)
		}
	}

	return handles, nil
}

func resolvePluginDirs(explicit []string, workDir string, trusted bool) []string {
	if explicit != nil {
		return append([]string(nil), explicit...)
	}
	dirs := append([]string(nil), tool.UserPluginDirs()...)
	if trusted {
		dirs = append(dirs, tool.ProjectPluginDirs(workDir)...)
	} else if workDir != "" {
		slog.Debug("skipping repo-local plugins and hooks for untrusted workspace", "workdir", workDir)
	}
	return dirs
}

type projectTrustRecord struct {
	Path   string `json:"path"`
	Status string `json:"status"`
}

type projectTrustFile struct {
	Version  int                  `json:"version"`
	Projects []projectTrustRecord `json:"projects"`
}

// IsProjectTrusted reports whether workDir is explicitly trusted in Buckley's
// project-trust store or configured trusted paths. It fails closed (returns
// false) for unknown or restricted workspaces.
func IsProjectTrusted(workDir string, cfg *config.Config) bool {
	root := normalizeTrustRoot(workDir)
	if root == "" {
		return false
	}

	if storePath, err := resolveProjectTrustStorePath(); err == nil && storePath != "" {
		if status, ok := lookupProjectTrustStatus(storePath, root); ok {
			return status == "trusted"
		}
	}

	if cfg != nil {
		for _, trustedPath := range cfg.Approval.TrustedPaths {
			if pathWithinTrustedDir(trustedPath, root) {
				return true
			}
		}
	}

	return false
}

func resolveProjectTrustStorePath() (string, error) {
	if dir := strings.TrimSpace(os.Getenv(envBuckleyDataDir)); dir != "" {
		expanded, err := expandLeadingTilde(dir)
		if err != nil {
			return "", err
		}
		return filepath.Join(expanded, projectTrustFileName), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".buckley", projectTrustFileName), nil
}

func expandLeadingTilde(path string) (string, error) {
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		if path == "~" {
			return home, nil
		}
		return filepath.Join(home, path[2:]), nil
	}
	return path, nil
}

func lookupProjectTrustStatus(storePath, normalizedRoot string) (string, bool) {
	data, err := os.ReadFile(storePath)
	if err != nil {
		return "", false
	}
	var raw projectTrustFile
	if err := json.Unmarshal(data, &raw); err != nil {
		slog.Warn("failed to parse project trust store; failing closed", "path", storePath, "error", err)
		return "", false
	}
	for _, rec := range raw.Projects {
		if normalizeTrustRoot(rec.Path) == normalizedRoot {
			status := strings.ToLower(strings.TrimSpace(rec.Status))
			if status == "trusted" || status == "restricted" {
				return status, true
			}
		}
	}
	return "", false
}

func normalizeTrustRoot(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return ""
		}
		path = cwd
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	abs = filepath.Clean(abs)
	if repoRoot := findGitRoot(abs); repoRoot != "" {
		return repoRoot
	}
	return abs
}

func findGitRoot(start string) string {
	cur := start
	for {
		if _, err := os.Stat(filepath.Join(cur, ".git")); err == nil {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
}

func pathWithinTrustedDir(base, target string) bool {
	base = strings.TrimSpace(base)
	if base == "" {
		return false
	}
	expanded, err := expandLeadingTilde(base)
	if err != nil {
		return false
	}
	absBase, err := filepath.Abs(expanded)
	if err != nil {
		return false
	}
	resolvedBase, err := filepath.EvalSymlinks(absBase)
	if err != nil {
		return false
	}
	resolvedTarget, err := resolvePathSymlinks(target)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(resolvedBase), filepath.Clean(resolvedTarget))
	if err != nil {
		return false
	}
	rel = filepath.Clean(rel)
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// resolvePathSymlinks resolves existing path components while preserving any
// non-existent suffix. This lets callers safely check paths that may be created
// later without overlooking symlinks in their existing ancestors.
func resolvePathSymlinks(path string) (string, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	current := filepath.Clean(absPath)
	var suffix []string
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			return filepath.Clean(resolved), nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", err
		}
		suffix = append(suffix, filepath.Base(current))
		current = parent
	}
}
