// Package mcp implements a Model Context Protocol (MCP) client for
// connecting Buckley to external stdio tool servers. It wraps the official
// github.com/modelcontextprotocol/go-sdk client rather than hand-rolling the
// JSON-RPC 2.0 wire format: the SDK negotiates protocol revisions from
// 2024-11-05 through 2026-07-28 and falls back gracefully when a server only
// understands an older revision (most servers today speak 2025-06-18).
package mcp

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"m31labs.dev/buckley/pkg/config"
)

// buckleyClientVersion is reported to MCP servers during the initialize
// handshake. It is deliberately independent of Buckley's release version so
// wire compatibility never depends on a build tag.
const buckleyClientVersion = "1.0.0"

// DefaultTimeout is used for a server connection when Config.Timeout is
// unset.
const DefaultTimeout = 30 * time.Second

// Config describes how to launch and connect to a single MCP stdio server.
type Config struct {
	// Name identifies the server within a Manager; also used as the prefix
	// for bridged tool names.
	Name string
	// Command is the executable to run. It must be an absolute path or
	// resolvable via PATH (see ValidateCommand).
	Command string
	// Args are passed to Command.
	Args []string
	// Env supplies additional environment variables for the server
	// process, layered on top of a scrubbed safe base environment.
	Env map[string]string
	// Timeout bounds the initialize handshake and a complete discovery operation.
	Timeout time.Duration
	// MaxMessageBytes bounds encoded messages and retained catalog JSON (default 8 MiB, maximum 64 MiB).
	MaxMessageBytes int
	// MaxTools defaults to 20; the hard per-server ceiling is 1024.
	MaxTools int
}

// Client wraps a single MCP server connection over stdio.
type Client struct {
	cfg Config
	sdk *sdkmcp.Client

	mu        sync.RWMutex
	transport *commandTransport
	session   *sdkmcp.ClientSession
	tools     []*sdkmcp.Tool
	catalog   ToolCatalogStatus
}

// NewClient starts the configured server process and performs the MCP
// initialize handshake (the SDK's Client.Connect call). A successful return
// means the server responded to initialize and is ready for tools/list and
// tools/call.
func NewClient(ctx context.Context, cfg Config) (*Client, error) {
	if strings.TrimSpace(cfg.Command) == "" {
		return nil, fmt.Errorf("mcp: command is required")
	}
	limit, err := config.ResolveMCPMessageLimit(cfg.MaxMessageBytes)
	if err != nil {
		return nil, fmt.Errorf("mcp: %w", err)
	}
	cfg.MaxMessageBytes = limit
	cfg.MaxTools, err = config.ResolveMCPToolLimit(cfg.MaxTools)
	if err != nil {
		return nil, err
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultTimeout
	}
	if ctx == nil {
		ctx = context.Background()
	}

	cmd := exec.Command(cfg.Command, cfg.Args...)
	cmd.Env = buildProcessEnv(os.Environ(), cfg.Env)

	sdk := sdkmcp.NewClient(&sdkmcp.Implementation{
		Name:    "buckley",
		Version: buckleyClientVersion,
	}, nil)
	if err := installDiscoveryMethods(sdk); err != nil {
		return nil, err
	}

	connectCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()

	transport := &commandTransport{command: cmd, limit: limit}
	session, err := sdk.Connect(connectCtx, transport, nil)
	if err != nil {
		transport.close()
		return nil, fmt.Errorf("mcp: connect to server %q: %w", cfg.Name, transport.connectionError(err))
	}

	return &Client{cfg: cfg, sdk: sdk, transport: transport, session: session}, nil
}

// safeBaseEnvKeys are the non-secret ambient environment variables forwarded
// to MCP stdio child processes by default so API keys and tokens in Buckley's
// process environment are not leaked unless explicitly configured in Config.Env.
var safeBaseEnvKeys = map[string]bool{
	"PATH":            true,
	"HOME":            true,
	"USER":            true,
	"LOGNAME":         true,
	"SHELL":           true,
	"TMPDIR":          true,
	"TMP":             true,
	"TEMP":            true,
	"LANG":            true,
	"LC_ALL":          true,
	"LC_CTYPE":        true,
	"TERM":            true,
	"COLORTERM":       true,
	"NO_COLOR":        true,
	"TZ":              true,
	"XDG_CONFIG_HOME": true,
	"XDG_CACHE_HOME":  true,
	"XDG_DATA_HOME":   true,
	"XDG_STATE_HOME":  true,
	"XDG_RUNTIME_DIR": true,
	"SSL_CERT_FILE":   true,
	"SSL_CERT_DIR":    true,
	"SystemRoot":      true,
	"COMSPEC":         true,
	"USERPROFILE":     true,
	"APPDATA":         true,
	"LOCALAPPDATA":    true,
	"PATHEXT":         true,
}

// buildProcessEnv constructs a scrubbed child environment from ambient
// variables, keeping only safeBaseEnvKeys plus explicitly configured overrides.
func buildProcessEnv(ambient []string, explicit map[string]string) []string {
	merged := make(map[string]string, len(safeBaseEnvKeys)+len(explicit))
	for _, entry := range ambient {
		key, val, ok := strings.Cut(entry, "=")
		if !ok || !safeBaseEnvKeys[key] {
			continue
		}
		merged[key] = val
	}
	for k, v := range explicit {
		if strings.TrimSpace(k) == "" {
			continue
		}
		merged[k] = v
	}
	return envSlice(merged)
}

// envSlice renders a map of environment variables as KEY=VALUE entries.
func envSlice(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(env))
	for _, k := range keys {
		out = append(out, fmt.Sprintf("%s=%s", k, env[k]))
	}
	return out
}

// CallTool invokes a tool on the connected server.
func (c *Client) CallTool(ctx context.Context, name string, arguments map[string]any) (*sdkmcp.CallToolResult, error) {
	if c == nil {
		return nil, fmt.Errorf("mcp: nil client")
	}
	c.mu.RLock()
	session := c.session
	c.mu.RUnlock()
	if session == nil {
		return nil, fmt.Errorf("mcp: not connected")
	}

	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline && c.cfg.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.cfg.Timeout)
		defer cancel()
	}

	res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      name,
		Arguments: arguments,
	})
	if err != nil {
		return nil, fmt.Errorf("mcp: tools/call %q failed: %w", name, c.transport.connectionError(err))
	}
	return res, nil
}

// Tools returns the most recently cached tool list (populated by
// ListTools).
func (c *Client) Tools() []*sdkmcp.Tool {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.tools
}

// ServerInfo returns the implementation info the server reported during
// initialize, or nil if the client is not connected.
func (c *Client) ServerInfo() *sdkmcp.Implementation {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	session := c.session
	c.mu.RUnlock()
	if session == nil || session.InitializeResult() == nil {
		return nil
	}
	return session.InitializeResult().ServerInfo
}

// ProtocolVersion returns the protocol revision negotiated with the server
// during initialize, or "" if not connected.
func (c *Client) ProtocolVersion() string {
	if c == nil {
		return ""
	}
	c.mu.RLock()
	session := c.session
	c.mu.RUnlock()
	if session == nil || session.InitializeResult() == nil {
		return ""
	}
	return session.InitializeResult().ProtocolVersion
}

// ServerID returns the configured server name.
func (c *Client) ServerID() string {
	if c == nil {
		return ""
	}
	return c.cfg.Name
}

// Wait blocks until the underlying connection closes, returning any error
// that caused the close. It is used by Manager to detect a crashed server
// process and trigger a restart.
func (c *Client) Wait() error {
	if c == nil {
		return fmt.Errorf("mcp: nil client")
	}
	c.mu.RLock()
	session := c.session
	c.mu.RUnlock()
	if session == nil {
		return fmt.Errorf("mcp: not connected")
	}
	return c.transport.connectionError(session.Wait())
}

// Close terminates the MCP session and, if the server process has not
// exited, escalates from graceful EOF to process termination and forced cleanup.
func (c *Client) Close() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	session := c.session
	c.session = nil
	c.mu.Unlock()
	if session == nil {
		return nil
	}
	return session.Close()
}
