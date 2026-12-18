// Package acp implements the Agent Client Protocol (ACP) for editor integration.
// ACP is a JSON-RPC 2.0 protocol over stdio that standardizes communication between
// editors (clients) and AI coding agents (servers like Buckley).
//
// See: https://agentclientprotocol.com
package acp

import (
	"encoding/json"
	"fmt"
)

// ProtocolVersion is the ACP protocol version we implement.
const ProtocolVersion uint16 = 1

// JSON-RPC 2.0 Message Types

type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type Notification struct {
	JSONRPC string          `json:"jsonrpc"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type Response struct {
	JSONRPC string `json:"jsonrpc"`
	ID      any    `json:"id"`
	Result  any    `json:"result,omitempty"`
	Error   *Error `json:"error,omitempty"`
}

type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// Standard JSON-RPC error codes.
const (
	ErrCodeParse          = -32700
	ErrCodeInvalidRequest = -32600
	ErrCodeMethodNotFound = -32601
	ErrCodeInvalidParams  = -32602
	ErrCodeInternal       = -32603

	// ACP-specific error codes
	ErrCodeSessionNotFound = -32000
	ErrCodeToolDenied      = -32001
	ErrCodeAuthRequired    = -32002
	ErrCodeCancelled       = -32003
)

// Initialization Types

type InitializeParams struct {
	ProtocolVersion    uint16              `json:"protocolVersion"`
	ClientInfo         *Implementation     `json:"clientInfo,omitempty"`
	ClientCapabilities *ClientCapabilities `json:"clientCapabilities,omitempty"`
}

type InitializeResult struct {
	ProtocolVersion   uint16            `json:"protocolVersion"`
	AgentInfo         *Implementation   `json:"agentInfo,omitempty"`
	AgentCapabilities AgentCapabilities `json:"agentCapabilities,omitempty"`
	AuthMethods       []AuthMethod      `json:"authMethods,omitempty"`
}

// Implementation describes a client or agent implementation.
type Implementation struct {
	Name    string  `json:"name"`
	Version string  `json:"version"`
	Title   *string `json:"title,omitempty"`
}

// ClientCapabilities describes what the client supports.
type ClientCapabilities struct {
	FS       FileSystemCapability `json:"fs,omitempty"`
	Terminal bool                 `json:"terminal,omitempty"`
}

// FileSystemCapability describes filesystem support.
type FileSystemCapability struct {
	ReadTextFile  bool `json:"readTextFile,omitempty"`
	WriteTextFile bool `json:"writeTextFile,omitempty"`
}

// AgentCapabilities describes what the agent supports.
type AgentCapabilities struct {
	LoadSession         bool                `json:"loadSession,omitempty"`
	McpCapabilities     McpCapabilities     `json:"mcpCapabilities,omitempty"`
	PromptCapabilities  PromptCapabilities  `json:"promptCapabilities,omitempty"`
	SessionCapabilities SessionCapabilities `json:"sessionCapabilities,omitempty"`
}

type McpCapabilities struct {
	HTTP bool `json:"http,omitempty"`
	SSE  bool `json:"sse,omitempty"`
}

type PromptCapabilities struct {
	Audio           bool `json:"audio,omitempty"`
	EmbeddedContext bool `json:"embeddedContext,omitempty"`
	Image           bool `json:"image,omitempty"`
}

// SessionCapabilities advertises the optional session methods the host provides.
type SessionCapabilities struct {
	List   *struct{} `json:"list,omitempty"`
	Resume *struct{} `json:"resume,omitempty"`
	Fork   *struct{} `json:"fork,omitempty"`
}

// AuthMethod is a placeholder for ACP auth method definitions.
// The current Buckley ACP integration does not advertise auth methods.
type AuthMethod json.RawMessage

// Session Types

type NewSessionParams struct {
	Cwd        string      `json:"cwd"`
	McpServers []McpServer `json:"mcpServers"`
}

type NewSessionResult struct {
	SessionID string            `json:"sessionId"`
	Modes     *SessionModeState `json:"modes,omitempty"`
	// ConfigOptions advertises session config options (S8) -- e.g. a model
	// picker -- the same way client support is signaled: by presence in the
	// response, not a separate capability flag (matching Modes above).
	ConfigOptions []SessionConfigOption `json:"configOptions,omitempty"`
}

type LoadSessionParams struct {
	SessionID  string      `json:"sessionId"`
	Cwd        string      `json:"cwd"`
	McpServers []McpServer `json:"mcpServers"`
}

// McpServer describes one entry in session/new's (or session/load's)
// mcpServers array (S5). Per the ACP schema, stdio is the untagged default
// variant -- a stdio declaration carries no "type" field on the wire, only
// name/command/args/env. The http and sse variants carry an explicit
// "type": "http" | "sse" discriminator plus a url and headers. A single
// flat struct decodes all three shapes since their field sets do not
// collide; McpServerKind reports which one a decoded value represents.
type McpServer struct {
	Type    string        `json:"type,omitempty"`
	Name    string        `json:"name"`
	Command string        `json:"command,omitempty"`
	Args    []string      `json:"args,omitempty"`
	Env     []EnvVariable `json:"env,omitempty"`
	URL     string        `json:"url,omitempty"`
}

// EnvVariable is one KEY/VALUE pair to set when launching a stdio MCP
// server (McpServer.Env).
type EnvVariable struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// McpServer transport kinds, matched against McpServer.Type. Stdio is the
// zero-value "" case since it is untagged on the wire.
const (
	McpServerKindStdio = ""
	McpServerKindHTTP  = "http"
	McpServerKindSSE   = "sse"
)

type LoadSessionResult struct {
	Modes         *SessionModeState     `json:"modes,omitempty"`
	ConfigOptions []SessionConfigOption `json:"configOptions,omitempty"`
}

// SessionModeState describes the current mode and available modes.
type SessionModeState struct {
	CurrentModeID  string        `json:"currentModeId"`
	AvailableModes []SessionMode `json:"availableModes"`
}

// SessionMode describes a selectable mode.
type SessionMode struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// Session Config Options (S8)
//
// Buckley keeps permission modes as modes (SessionModeState above) and
// exposes models as a config option instead of a mode: CodeCompanion picks
// models ONLY via session/set_config_option, so models-as-modes are
// invisible there. See:
// https://agentclientprotocol.com/protocol/session-setup#session-configuration

// SessionConfigOptionCategory is a semantic hint (UX only, never required
// for correctness) telling the client what kind of selector this is, so it
// can place a model picker differently from a generic select box.
const (
	SessionConfigCategoryMode         = "mode"
	SessionConfigCategoryModel        = "model"
	SessionConfigCategoryModelConfig  = "model_config"
	SessionConfigCategoryThoughtLevel = "thought_level"
)

// SessionConfigOption's type-specific "kind" discriminator: a select-style
// dropdown or a boolean on/off toggle. Flattened onto SessionConfigOption
// itself on the wire (no nested "kind" object), matching the ACP schema's
// `#[serde(flatten)]` on SessionConfigKind.
const (
	SessionConfigKindSelect  = "select"
	SessionConfigKindBoolean = "boolean"
)

// SessionConfigOption describes one session-scoped configuration control:
// a model picker (category=model, type=select) is the S8 acceptance case,
// but the shape is generic per the ACP schema.
type SessionConfigOption struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Category    string `json:"category,omitempty"`
	// Type is the flattened kind discriminator: "select" or "boolean".
	Type string `json:"type"`
	// CurrentValue holds a string value id for a "select" option or a bool
	// for a "boolean" option, matching Type.
	CurrentValue any `json:"currentValue,omitempty"`
	// Options lists the selectable values for a "select" option; unused for
	// "boolean".
	Options []SessionConfigSelectOption `json:"options,omitempty"`
}

// SessionConfigSelectOption is one selectable value for a "select"
// SessionConfigOption (e.g. one model in a model picker).
type SessionConfigSelectOption struct {
	Value       string `json:"value"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// NewModelConfigOption builds a "select" SessionConfigOption for a model
// picker: category=model, type=select. This is the shape CodeCompanion's
// model picker looks for via session/set_config_option.
func NewModelConfigOption(id, name, currentValue string, options []SessionConfigSelectOption) SessionConfigOption {
	return SessionConfigOption{
		ID:           id,
		Name:         name,
		Category:     SessionConfigCategoryModel,
		Type:         SessionConfigKindSelect,
		CurrentValue: currentValue,
		Options:      options,
	}
}

// SetConfigOptionParams is session/set_config_option's request params. The
// ACP schema flattens the value's own "type"/"value" discriminator onto
// this object: Type is "boolean" for a boolean value, or absent/any other
// string for a value-id (the default, untagged fallback) -- see
// ParseConfigOptionValue.
type SetConfigOptionParams struct {
	SessionID string          `json:"sessionId"`
	ConfigID  string          `json:"configId"`
	Type      string          `json:"type,omitempty"`
	Value     json.RawMessage `json:"value"`
}

// ConfigOptionValue is a parsed session/set_config_option value: exactly
// one of ValueID (a select option's chosen value id) or Boolean is set.
type ConfigOptionValue struct {
	ValueID string
	Boolean *bool
}

// ParseConfigOptionValue decodes SetConfigOptionParams' flattened
// type/value pair into a ConfigOptionValue. A "boolean" type decodes Value
// as a bool; any other type (including absent, the wire default) decodes
// Value as a string value id, matching the schema's untagged ValueId
// fallback variant.
func ParseConfigOptionValue(params SetConfigOptionParams) (ConfigOptionValue, error) {
	if params.Type == "boolean" {
		var b bool
		if err := json.Unmarshal(params.Value, &b); err != nil {
			return ConfigOptionValue{}, fmt.Errorf("parse boolean config value: %w", err)
		}
		return ConfigOptionValue{Boolean: &b}, nil
	}
	var s string
	if err := json.Unmarshal(params.Value, &s); err != nil {
		return ConfigOptionValue{}, fmt.Errorf("parse value-id config value: %w", err)
	}
	return ConfigOptionValue{ValueID: s}, nil
}

// SetConfigOptionResult is the response body for
// "session/set_config_option": the full updated set of configuration
// options and their current values.
type SetConfigOptionResult struct {
	ConfigOptions []SessionConfigOption `json:"configOptions"`
}

// Prompt Types

type PromptParams struct {
	SessionID string         `json:"sessionId"`
	Prompt    []ContentBlock `json:"prompt"`
}

type PromptResult struct {
	StopReason string `json:"stopReason"`
}

// Session Update Types (notifications from agent to client)

type SessionUpdateNotification struct {
	SessionID string        `json:"sessionId"`
	Update    SessionUpdate `json:"update"`
}

// SessionUpdate is the update payload for a session/update notification.
type SessionUpdate struct {
	SessionUpdate string `json:"sessionUpdate"`
	Content       any    `json:"content,omitempty"`
	// CurrentModeID is populated for current_mode_update notifications. The
	// wire field is "currentModeId" per the ACP schema -- not "modeId" (that
	// name is reserved for the session/set_mode request parameter).
	CurrentModeID string `json:"currentModeId,omitempty"`
	// AvailableCommands is populated for available_commands_update notifications.
	AvailableCommands []AvailableCommand `json:"availableCommands,omitempty"`
	// ConfigOptions is populated for config_option_update notifications (S8):
	// the full updated set of session config options after a change.
	ConfigOptions []SessionConfigOption `json:"configOptions,omitempty"`
	// UsageUsed/UsageSize/UsageCost are populated for usage_update
	// notifications (N1). Wire field names are "used"/"size"/"cost" --
	// prefixed here to stay unambiguous alongside every other kind's
	// fields on this shared struct. Pointers (rather than bare
	// zero-value-omits-on-marshal ints) so a genuine 0 still serializes.
	UsageUsed *uint64 `json:"used,omitempty"`
	UsageSize *uint64 `json:"size,omitempty"`
	UsageCost *Cost   `json:"cost,omitempty"`

	ToolCallID string             `json:"toolCallId,omitempty"`
	Title      string             `json:"title,omitempty"`
	Kind       string             `json:"kind,omitempty"`
	Status     string             `json:"status,omitempty"`
	RawInput   any                `json:"rawInput,omitempty"`
	RawOutput  any                `json:"rawOutput,omitempty"`
	Locations  []ToolCallLocation `json:"locations,omitempty"`
	// ToolName is the internal tool name, for local progress reporting only.
	ToolName string `json:"-"`
}

// ContentBlock represents a piece of content (text, image, resource, etc).
type ContentBlock struct {
	Type        string          `json:"type"`
	Text        string          `json:"text,omitempty"`
	Data        string          `json:"data,omitempty"`
	MimeType    string          `json:"mimeType,omitempty"`
	URI         string          `json:"uri,omitempty"`
	Name        string          `json:"name,omitempty"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description,omitempty"`
	Size        *int64          `json:"size,omitempty"`
	Resource    json.RawMessage `json:"resource,omitempty"`
}

// Session mode / cancellation

type SetModeParams struct {
	SessionID string `json:"sessionId"`
	ModeID    string `json:"modeId"`
}

type SetModeResult struct{}

type CancelParams struct {
	SessionID string `json:"sessionId"`
}

// ShutdownResult is the response body for the "_shutdown" extension method.
// It is an empty object rather than a bare null result, per JSON-RPC 2.0:
// a response must carry either "result" or "error".
type ShutdownResult struct{}

// Client-bound requests (agent -> client)
//
// These are outbound JSON-RPC requests Buckley sends to the client over
// Transport.SendRequest, answered by the client rather than by Buckley.

// RequestPermissionParams is the "session/request_permission" request
// Buckley sends before running a tool call that needs user authorization.
// See: https://agentclientprotocol.com/protocol/v1/tool-calls#requesting-permission
type RequestPermissionParams struct {
	SessionID string             `json:"sessionId"`
	ToolCall  ToolCallUpdate     `json:"toolCall"`
	Options   []PermissionOption `json:"options"`
}

// ToolCallUpdate carries the tool-call fields the client needs to render a
// permission prompt: the same shape session/update tool_call notifications
// use, without the sessionUpdate discriminator (which only belongs on
// session/update).
type ToolCallUpdate struct {
	ToolCallID string             `json:"toolCallId"`
	Title      string             `json:"title,omitempty"`
	Kind       string             `json:"kind,omitempty"`
	Status     string             `json:"status,omitempty"`
	RawInput   any                `json:"rawInput,omitempty"`
	Locations  []ToolCallLocation `json:"locations,omitempty"`
}

// PermissionOption is a single choice offered to the user in a
// session/request_permission request.
type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

// Permission option kinds, per the ACP schema's PermissionOptionKind union.
const (
	PermissionOptionKindAllowOnce    = "allow_once"
	PermissionOptionKindAllowAlways  = "allow_always"
	PermissionOptionKindRejectOnce   = "reject_once"
	PermissionOptionKindRejectAlways = "reject_always"
)

// RequestPermissionResult is the response body for
// "session/request_permission".
type RequestPermissionResult struct {
	Outcome RequestPermissionOutcome `json:"outcome"`
}

// RequestPermissionOutcome is the user's decision: either they selected one
// of the offered options, or the client cancelled the prompt turn (via
// session/cancel) before they responded.
type RequestPermissionOutcome struct {
	Outcome  string `json:"outcome"` // "selected" | "cancelled"
	OptionID string `json:"optionId,omitempty"`
}

// RequestPermissionOutcome discriminator values.
const (
	RequestPermissionOutcomeSelected  = "selected"
	RequestPermissionOutcomeCancelled = "cancelled"
)

// Constructors

const (
	SessionUpdateUserMessageChunk   = "user_message_chunk"
	SessionUpdateAgentMessageChunk  = "agent_message_chunk"
	SessionUpdateAgentThoughtChunk  = "agent_thought_chunk"
	SessionUpdateCurrentModeUpdate  = "current_mode_update"
	SessionUpdateAvailableCommands  = "available_commands_update"
	SessionUpdateConfigOptionUpdate = "config_option_update"
	SessionUpdateUsageUpdate        = "usage_update"
	SessionUpdateToolCall           = "tool_call"
	SessionUpdateToolCallUpdate     = "tool_call_update"
)

// Cost is the optional cumulative session cost carried by a usage_update
// notification (N1).
type Cost struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
}

// AvailableCommand describes a slash command advertised by the agent.
type AvailableCommand struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	Input       *AvailableCommandInput `json:"input,omitempty"`
}

// AvailableCommandInput describes command input requirements.
type AvailableCommandInput struct {
	Hint string `json:"hint"`
}

// NewTextContent creates a text content block.
func NewTextContent(text string) ContentBlock {
	return ContentBlock{Type: "text", Text: text}
}

// NewAgentMessageChunk creates a session update chunk for agent output.
func NewAgentMessageChunk(text string) SessionUpdate {
	return SessionUpdate{SessionUpdate: SessionUpdateAgentMessageChunk, Content: NewTextContent(text)}
}

// NewAgentThoughtChunk creates a session update chunk for agent reasoning.
func NewAgentThoughtChunk(text string) SessionUpdate {
	return SessionUpdate{SessionUpdate: SessionUpdateAgentThoughtChunk, Content: NewTextContent(text)}
}

// NewCurrentModeUpdate notifies the client that the current mode changed.
func NewCurrentModeUpdate(modeID string) SessionUpdate {
	return SessionUpdate{SessionUpdate: SessionUpdateCurrentModeUpdate, CurrentModeID: modeID}
}

// NewConfigOptionUpdate notifies the client that session config options
// changed (S8) -- e.g. after session/set_config_option picks a new model.
func NewConfigOptionUpdate(options []SessionConfigOption) SessionUpdate {
	return SessionUpdate{SessionUpdate: SessionUpdateConfigOptionUpdate, ConfigOptions: options}
}

// NewAvailableCommandsUpdate notifies the client of the current list of
// available slash commands (S6) -- sent once after session/new and again
// whenever the skill set backing those commands changes.
func NewAvailableCommandsUpdate(commands []AvailableCommand) SessionUpdate {
	return SessionUpdate{SessionUpdate: SessionUpdateAvailableCommands, AvailableCommands: commands}
}

// NewUsageUpdate reports context window and cost usage after a turn (N1):
// used is the token count consumed, size is the model's total context
// window. cost may be nil -- Buckley does not always have a per-request
// USD figure available.
func NewUsageUpdate(used, size uint64, cost *Cost) SessionUpdate {
	return SessionUpdate{SessionUpdate: SessionUpdateUsageUpdate, UsageUsed: &used, UsageSize: &size, UsageCost: cost}
}

// ToolCallContent describes output emitted by a tool call.
type ToolCallContent struct {
	Type       string        `json:"type"`
	Content    *ContentBlock `json:"content,omitempty"`
	Path       string        `json:"path,omitempty"`
	OldText    *string       `json:"oldText,omitempty"`
	NewText    *string       `json:"newText,omitempty"`
	TerminalID string        `json:"terminalId,omitempty"`
}

// ToolCallLocation points to a file location touched by a tool call.
type ToolCallLocation struct {
	Path string `json:"path"`
	Line *int   `json:"line,omitempty"`
}

const (
	ToolCallStatusPending    = "pending"
	ToolCallStatusInProgress = "in_progress"
	ToolCallStatusCompleted  = "completed"
	ToolCallStatusFailed     = "failed"
)

const (
	ToolKindRead    = "read"
	ToolKindEdit    = "edit"
	ToolKindDelete  = "delete"
	ToolKindMove    = "move"
	ToolKindSearch  = "search"
	ToolKindExecute = "execute"
	ToolKindThink   = "think"
	ToolKindFetch   = "fetch"
	ToolKindOther   = "other"
)

// --- Buckley Machine Extensions ---
// These extend the ACP protocol with machine-specific operations for
// coordinating parallel agents and modality switching. Per the ACP
// extensibility convention, every custom method is prefixed with an
// underscore so it cannot collide with a future spec method, and none of
// these events ride the standard "sessionUpdate" union -- see
// MachineNotifyParams and the "_machine/notify" notification below.

// SpawnAgentParams is the request body for "_machine/spawn_agent".
type SpawnAgentParams struct {
	SessionID string `json:"sessionId"`
	Task      string `json:"task"`
	Modality  string `json:"modality,omitempty"` // "classic", "rlm", "ralph"
	Model     string `json:"model,omitempty"`
	Spec      string `json:"spec,omitempty"` // ralph spec text
}

// SpawnAgentResult is the response for "_machine/spawn_agent".
type SpawnAgentResult struct {
	AgentID string `json:"agentId"`
}

// SteerAgentParams is the request body for "_machine/steer_agent".
type SteerAgentParams struct {
	SessionID string `json:"sessionId"`
	AgentID   string `json:"agentId"`
	Content   string `json:"content"`
}

// SteerAgentResult is the response for "_machine/steer_agent".
type SteerAgentResult struct{}

// ListAgentsParams is the request body for "_machine/list_agents".
type ListAgentsParams struct {
	SessionID string `json:"sessionId"`
}

// AgentInfo describes a running agent for list_agents responses.
type AgentInfo struct {
	AgentID  string `json:"agentId"`
	State    string `json:"state"`
	Modality string `json:"modality"`
	ParentID string `json:"parentId,omitempty"`
}

// ListAgentsResult is the response for "_machine/list_agents".
type ListAgentsResult struct {
	Agents []AgentInfo `json:"agents"`
}

// EscalateModeParams is the request body for "_machine/escalate_mode".
type EscalateModeParams struct {
	SessionID string `json:"sessionId"`
	AgentID   string `json:"agentId"`
	Modality  string `json:"modality"` // target modality
}

// EscalateModeResult is the response for "_machine/escalate_mode".
type EscalateModeResult struct {
	PreviousModality string `json:"previousModality"`
	NewModality      string `json:"newModality"`
}

// Machine event kinds delivered via "_machine/notify" notifications. These
// used to ride the standard "sessionUpdate" union as custom tags
// (machine_state/machine_lock/machine_agent), which broke serde-strict
// clients that reject an unrecognized sessionUpdate discriminator. They are
// now a distinct, non-spec notification method instead.
const (
	MachineEventState = "machine_state"
	MachineEventLock  = "machine_lock"
	MachineEventAgent = "machine_agent"
)

// MachineNotifyParams is the payload for a "_machine/notify" notification:
// Buckley's out-of-band channel for agent-swarm telemetry (spawn/state/lock
// events) that has no equivalent in the ACP session/update union.
type MachineNotifyParams struct {
	SessionID string         `json:"sessionId"`
	Kind      string         `json:"kind"` // one of the MachineEvent* constants
	Payload   map[string]any `json:"payload,omitempty"`
}
