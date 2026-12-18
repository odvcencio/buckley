// Package tui provides the terminal user interface.
package tui

import (
	"time"

	"m31labs.dev/buckley/pkg/ui/widgets"
)

// Message is the interface for all events flowing through the UI.
// All UI state mutations happen through message processing.
type Message interface {
	isMessage()
}

// --- Input Events ---

// KeyMsg wraps a terminal key event as a message.
type KeyMsg struct {
	Key   int  // terminal.Key value
	Rune  rune // Character for KeyRune
	Alt   bool
	Ctrl  bool
	Shift bool
}

func (KeyMsg) isMessage() {}

// ResizeMsg signals terminal resize.
type ResizeMsg struct {
	Width  int
	Height int
}

func (ResizeMsg) isMessage() {}

// PasteMsg delivers pasted text from bracketed paste mode.
type PasteMsg struct {
	Text string
}

func (PasteMsg) isMessage() {}

// --- Streaming Events ---

// StreamChunk delivers a piece of streaming content.
type StreamChunk struct {
	SessionID  string
	Generation uint64
	Targeted   bool
	Text       string
}

func (StreamChunk) isMessage() {}

// StreamDone signals streaming completion.
type StreamDone struct {
	SessionID  string
	Generation uint64
	FullText   string
}

func (StreamDone) isMessage() {}

// StreamFlush is sent by the coalescer to flush buffered content.
type StreamFlush struct {
	SessionID  string
	Generation uint64
	Targeted   bool
	Text       string
}

func (StreamFlush) isMessage() {}

// --- Tool Events ---

// ToolStart signals a tool is beginning execution.
type ToolStart struct {
	ToolID   string
	ToolName string
	Args     map[string]any
}

func (ToolStart) isMessage() {}

// ToolResult delivers tool execution result.
type ToolResult struct {
	ToolID string
	Result any
	Err    error
}

func (ToolResult) isMessage() {}

// --- System Events ---

// TickMsg is sent on the frame clock for animations/coalescing.
type TickMsg struct {
	Time time.Time
}

func (TickMsg) isMessage() {}

// QuitMsg signals the app should exit.
type QuitMsg struct{}

func (QuitMsg) isMessage() {}

// RefreshMsg forces a full redraw.
type RefreshMsg struct{}

func (RefreshMsg) isMessage() {}

// --- UI Events ---

// StatusMsg updates the status bar text.
type StatusMsg struct {
	Text string
}

func (StatusMsg) isMessage() {}

// ProcessStatusMsg starts, updates, or stops an animated status indicator.
type ProcessStatusMsg struct {
	Text         string
	Active       bool
	ResetElapsed bool
}

func (ProcessStatusMsg) isMessage() {}

// TokensMsg updates token/cost display.
type TokensMsg struct {
	Tokens   int
	CostCent float64
}

func (TokensMsg) isMessage() {}

// ModelMsg updates the active model name.
type ModelMsg struct {
	Name string
}

func (ModelMsg) isMessage() {}

// ModelVariantMsg updates the active model variant preset name shown in
// the header (see conversation.ModelVariant).
type ModelVariantMsg struct {
	Name string
}

func (ModelVariantMsg) isMessage() {}

// AddMessageMsg adds a new message to the conversation.
type AddMessageMsg struct {
	SessionID string
	Epoch     uint64
	Content   string
	Source    string // "user", "assistant", "system", "tool", "thinking"
}

func (AddMessageMsg) isMessage() {}

// AppendMsg appends text to the last message.
type AppendMsg struct {
	Text string
}

func (AppendMsg) isMessage() {}

// ReplaceLastMessageMsg replaces the content of the last message.
type ReplaceLastMessageMsg struct {
	Content string
}

func (ReplaceLastMessageMsg) isMessage() {}

// ThinkingMsg shows/hides the thinking indicator.
type ThinkingMsg struct {
	Show bool
}

func (ThinkingMsg) isMessage() {}

// ModelPickerAction identifies the bounded production behavior selected by a
// model picker. The queued message never retains an arbitrary callback.
type ModelPickerAction uint8

const (
	ModelPickerActionNone ModelPickerAction = iota
	ModelPickerActionSelectExecution
	ModelPickerActionToggleCurated
)

// ModelPickerMsg opens a searchable model catalog overlay on the UI loop.
type ModelPickerMsg struct {
	Items  []widgets.PaletteItem
	Action ModelPickerAction
}

func (ModelPickerMsg) isMessage() {}

// SetActivitiesMsg replaces the inspector's activity records. Telemetry
// forwards it through Post so the widget tree is only mutated on the UI
// goroutine, never from the telemetry forwarding goroutine directly.
type SetActivitiesMsg struct {
	SessionID string
	Epoch     uint64
	Reveal    bool
	Records   []widgets.ActivityRecord
}

func (SetActivitiesMsg) isMessage() {}

// SessionNavMsg replaces the navigator's Sessions section content. It is
// posted (rather than mutating the sidebar directly) because turn
// completion can refresh it from a background goroutine.
type SessionNavMsg struct {
	Nodes []widgets.SessionNavNode
}

func (SessionNavMsg) isMessage() {}

// --- Overlay/Mode Events ---

// ModeChangeMsg signals input mode change.
type ModeChangeMsg struct {
	Mode string // "normal", "shell", "env", "search", "file"
}

func (ModeChangeMsg) isMessage() {}

// OverlayMsg shows/hides an overlay.
type OverlayMsg struct {
	Show bool
	Name string // "file_picker", "command_palette", etc.
}

func (OverlayMsg) isMessage() {}

// SubmitMsg is sent when user submits input.
type SubmitMsg struct {
	Text string
}

func (SubmitMsg) isMessage() {}

// --- Mouse Events ---

// MouseMsg represents a mouse input event.
type MouseMsg struct {
	X, Y   int
	Button MouseButton
	Action MouseAction
}

func (MouseMsg) isMessage() {}

// MouseButton identifies which mouse button was involved.
type MouseButton int

const (
	MouseNone MouseButton = iota
	MouseLeft
	MouseMiddle
	MouseRight
	MouseWheelUp
	MouseWheelDown
)

// MouseAction identifies what happened with the mouse.
type MouseAction int

const (
	MousePress MouseAction = iota
	MouseRelease
	MouseMove
)

// --- Approval Events ---

// ApprovalRequestMsg requests user approval for a tool operation.
type ApprovalRequestMsg struct {
	ID           string     // Unique request identifier
	Tool         string     // Tool name (e.g., "run_shell", "write_file")
	Operation    string     // Operation type (e.g., "shell:write", "write")
	Description  string     // Human-readable explanation
	Command      string     // For shell operations
	FilePath     string     // For file operations
	DiffLines    []DiffLine // For file edits
	AddedLines   int        // Lines added
	RemovedLines int        // Lines removed
}

func (ApprovalRequestMsg) isMessage() {}

type approvalCancelledMsg struct {
	RequestID string
}

func (approvalCancelledMsg) isMessage() {}

// DiffLine represents a single line in a diff preview.
type DiffLine struct {
	Type    DiffLineType // Add, Remove, Context
	Content string
}

// DiffLineType indicates the type of diff line.
type DiffLineType int

const (
	DiffContext DiffLineType = iota
	DiffAdd
	DiffRemove
)
