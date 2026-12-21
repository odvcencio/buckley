// Package tui provides the integrated terminal user interface for Buckley.
package tui

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
	"m31labs.dev/buckley/internal/gitdiff"
	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/config"
	projectcontext "m31labs.dev/buckley/pkg/context"
	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/buckley/pkg/diffsignal"
	"m31labs.dev/buckley/pkg/evidence"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/policy"
	"m31labs.dev/buckley/pkg/prompts"
	"m31labs.dev/buckley/pkg/rules"
	"m31labs.dev/buckley/pkg/runledger"
	"m31labs.dev/buckley/pkg/runtime"
	"m31labs.dev/buckley/pkg/session"
	"m31labs.dev/buckley/pkg/skill"
	"m31labs.dev/buckley/pkg/storage"
	"m31labs.dev/buckley/pkg/telemetry"
	"m31labs.dev/buckley/pkg/tool"
	"m31labs.dev/buckley/pkg/tool/builtin"
	"m31labs.dev/buckley/pkg/types"
	"m31labs.dev/buckley/pkg/ui/shadowgit"
	"m31labs.dev/buckley/pkg/ui/widgets"
)

// Controller connects the TUI to Buckley's backend services.
type Controller struct {
	mu sync.Mutex

	// shutdownCtx is cancelled by Stop; background work such as
	// consultations derives its context from it. Nil in tests that
	// construct a Controller directly falls back to context.Background().
	shutdownCtx    context.Context
	shutdownCancel context.CancelFunc
	stopInspection context.CancelFunc

	// App is the TUI application
	app *WidgetApp

	// Backend services
	cfg          *config.Config
	modelMgr     *model.Manager
	store        *storage.Store
	projectCtx   *projectcontext.ProjectContext
	registry     *tool.Registry
	conversation *conversation.Conversation
	telemetry    *telemetry.Hub
	rulesEngine  *rules.Engine
	evaluator    types.RuleEvaluator
	resolver     *model.Resolver

	// Event bridge for sidebar updates
	telemetryBridge *TelemetryUIBridge
	approvalRouter  *tuiApprovalRouter

	// State
	workDir             string
	agentProfile        string
	knowledgeContext    string
	modelOverride       string
	codeModeToolFactory CodeModeToolFactory

	// modelVariant is the name of the active reasoning preset (see
	// conversation.ModelVariant), cycled by keybind. Empty until the user
	// cycles for the first time.
	modelVariant string
	// recentModels holds up to maxRecentModels most-recently-used execution
	// model IDs for this session, most recent first, cycled by keybind.
	recentModels []string

	// Multi-session support - each session runs independently
	historyClock     uint64
	undoStoresClosed bool
	sessions         []*SessionState // Active sessions for this project
	currentSession   int             // Index into sessions

	// runLedger is the optional read-only run ledger backing the
	// navigator's Sessions section (see ControllerConfig.RunLedger).
	runLedger        runledger.Store
	subagentEvidence evidence.Store
	// sessionRunNodes maps a run ID shown in the navigator back to its
	// compact run overview, so a click can show that run's state in
	// the inspector. Rebuilt on every refreshSessionNav call; nil when the
	// navigator is showing the flat session-list fallback.
	sessionRunNodes map[string]*runledger.RunOverview
}

// QueuedMessage represents a user message queued during streaming.
type QueuedMessage struct {
	Content      string
	Timestamp    time.Time
	Acknowledged bool
	DisableTools bool
	Steering     bool
	TaskIntent   agentloop.TaskIntent
}

// SessionState holds the state for a single session.
type SessionState struct {
	ID                     string
	Conversation           *conversation.Conversation
	ToolRegistry           *tool.Registry
	HookCloser             io.Closer
	SkillRegistry          *skill.Registry
	SkillState             *skill.RuntimeState
	Streaming              bool
	Compacting             bool
	Cancel                 context.CancelFunc
	MessageQueue           []QueuedMessage // Messages queued while streaming
	historyReference       *conversation.WorkingSetReference
	historyUse             uint64
	deferredHistory        bool
	historyPreviewEligible bool
	runtimeLoader          func(*storage.Store) (*SessionState, error)
	persistenceErr         error
	historyVersion         uint64

	DisableToolsNextTurn bool
	subagentListCursor   string
	advisorModel         string
	asideRunning         bool
	reviewNotes          diffsignal.Annotations
	pendingConsultations []string

	// continuation lazily holds this session's provider continuation cursor
	// (decision 0001), behind the models.provider_continuation flag.
	continuation *model.ContinuationCoordinator

	// permissionBroker is the session-local interactive approval bridge used
	// by the registry's governed permission middleware.
	permissionBroker *tuiApprovalBroker
	permissionsReady bool
	parkedDecisions  *policy.ParkedDecisionLog

	// undoStack holds applied turns eligible for /undo, oldest first.
	// redoStack holds turns /undo removed, most recently undone last, so
	// /redo pops from its tail. A new turn clears redoStack (see
	// beginTurnUndo), matching standard undo/redo branch-discard semantics.
	undoStack []turnUndoRecord
	redoStack []turnUndoRecord

	// undoStore is this session's shadow-git handle (see pkg/ui/shadowgit),
	// lazily resolved and cached. It stays nil when the workspace is not a
	// git repository; undoStoreChecked records that the lookup already ran
	// so later turns do not retry a doomed rev-parse every time.
	undoStore        *shadowgit.Store
	undoStoreChecked bool
}

// turnUndoRecord captures one undoable assistant turn: the shadow-git tree
// hashes bracketing it and the conversation messages it appended, so
// /undo and /redo can restore both the file changes and the conversation
// tail together.
type turnUndoRecord struct {
	beforeTree string
	afterTree  string
	messages   []conversation.Message
}

// CodeModeToolFactory creates the per-session exec_program tool. The command
// layer owns its durable stores and supplies this factory only for an explicit
// code-mode launch, keeping the TUI independent of the concrete adapter.
type CodeModeToolFactory func(sessionID string) (tool.Tool, error)

// ControllerConfig configures the controller.
type ControllerConfig struct {
	Config              *config.Config
	ModelManager        *model.Manager
	Store               *storage.Store
	ProjectCtx          *projectcontext.ProjectContext
	Telemetry           *telemetry.Hub
	SessionID           string // Resume session, empty for new
	AgentProfile        string
	KnowledgeContext    string // Optional, bounded project-memory guidance
	ModelOverride       string // CLI --model override, takes precedence over routing rules
	CodeModeToolFactory CodeModeToolFactory

	// RunLedger is an optional, read-only run ledger consulted for the
	// navigator's Sessions section (see Pillar D: session tree). When nil,
	// or when no run exists for the current session, the navigator falls
	// back to the flat session list.
	RunLedger runledger.Store
	// SubagentEvidence enables durable AgentCoordinator adapters for the
	// session-local spawn_subagent tool when RunLedger is also present.
	SubagentEvidence evidence.Store
}

func newSessionState(cfg *config.Config, store *storage.Store, workDir string, hub *telemetry.Hub, sessionID string, loadMessages bool, codeModeToolFactory CodeModeToolFactory, subagentLedger runledger.Store, subagentEvidence evidence.Store) (*SessionState, error) {
	sess := &SessionState{
		ID:           sessionID,
		Conversation: conversation.New(sessionID),
	}

	if loadMessages && store != nil {
		if err := sess.Conversation.LoadWorkingSet(store, sessionWorkingMemoryBytes(cfg)); err != nil {
			return nil, fmt.Errorf("load session %s messages: %w", sessionID, err)
		}
	}

	skills := skill.NewRegistry()
	if err := skills.LoadAll(); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: failed to load skills: %v\n", err)
	}

	skillState := skill.NewRuntimeState(nil)
	if err := restoreSessionSkills(skills, skillState, store, sessionID); err != nil {
		return nil, err
	}
	registry, hookCloser := buildRegistry(cfg, store, workDir, hub, sessionID)
	registry.Register(&builtin.SkillActivationTool{
		Registry:     skills,
		Conversation: skillState,
	})
	createTool := &builtin.CreateSkillTool{Registry: skills}
	if strings.TrimSpace(workDir) != "" {
		createTool.SetWorkDir(workDir)
	}
	registry.Register(createTool)
	if codeModeToolFactory != nil {
		codeTool, err := codeModeToolFactory(sessionID)
		if err != nil {
			if hookCloser != nil {
				_ = hookCloser.Close()
			}
			return nil, fmt.Errorf("create code-mode tool for session %s: %w", sessionID, err)
		}
		if codeTool == nil || codeTool.Name() != "exec_program" {
			if hookCloser != nil {
				_ = hookCloser.Close()
			}
			return nil, fmt.Errorf("create code-mode tool for session %s: factory returned %T", sessionID, codeTool)
		}
		registry.Register(codeTool)
		registry.SetToolKind(codeTool.Name(), "execute")
	}
	configureRegistrySubagentDurability(registry, subagentLedger, subagentEvidence)
	registry.SetShellOutputEvidence(subagentEvidence, sessionID)

	sess.ToolRegistry = registry
	sess.HookCloser = hookCloser
	sess.SkillRegistry = skills
	sess.SkillState = skillState

	return sess, nil
}

func configureRegistrySubagentDurability(registry *tool.Registry, ledger runledger.Store, store evidence.Store) {
	if registry == nil || ledger == nil || store == nil {
		return
	}
	candidate, ok := registry.Get("spawn_subagent")
	if !ok {
		return
	}
	if subagents, ok := candidate.(*builtin.SubagentTool); ok {
		subagents.SetDurability(ledger, store)
	}
}

// NewController creates a new TUI controller.
func NewController(cfg ControllerConfig) (*Controller, error) {
	if cfg.ModelManager != nil && cfg.Telemetry != nil {
		cfg.ModelManager.EnableTelemetry(cfg.Telemetry)
	}
	workDir, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("get working directory: %w", err)
	}

	// Determine project root
	projectRoot := workDir

	var rulesEngine *rules.Engine
	if engine, err := rules.NewDefaultEngine(); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: failed to initialize rules engine: %v\n", err)
	} else {
		rulesEngine = engine
	}
	var evaluator types.RuleEvaluator
	if rulesEngine != nil {
		evaluator = rules.NewEngineAdapter(rulesEngine)
	}
	resolver := model.NewResolver(rulesEngine, model.ResolverConfig{
		Planning:  cfg.Config.Models.Planning,
		Execution: cfg.Config.Models.Execution,
		Review:    cfg.Config.Models.Review,
	}, cfg.ModelManager)

	// Create TUI app
	app, err := NewWidgetApp(WidgetAppConfig{
		Theme:       defaultBuckleyTheme(),
		ModelName:   cfg.Config.Models.Execution,
		WorkDir:     workDir,
		ProjectRoot: projectRoot,
	})
	if err != nil {
		return nil, fmt.Errorf("create TUI app: %w", err)
	}
	projectSessions, currentIdx, err := loadControllerSessions(cfg, workDir, app)
	if err != nil {
		app.Quit()
		return nil, err
	}
	chatBudget := sessionWorkingMemoryBytes(cfg.Config) / 2
	liveBudget := chatBudget / 32
	app.chatView.SetMemoryBudget(chatBudget - liveBudget)
	app.live = newLivePresentation(liveBudget, 256)

	shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
	ctrl := &Controller{
		shutdownCtx:         shutdownCtx,
		shutdownCancel:      shutdownCancel,
		historyClock:        1,
		app:                 app,
		cfg:                 cfg.Config,
		modelMgr:            cfg.ModelManager,
		store:               cfg.Store,
		projectCtx:          cfg.ProjectCtx,
		registry:            projectSessions[currentIdx].ToolRegistry,
		conversation:        projectSessions[currentIdx].Conversation,
		telemetry:           cfg.Telemetry,
		rulesEngine:         rulesEngine,
		evaluator:           evaluator,
		resolver:            resolver,
		workDir:             workDir,
		agentProfile:        strings.TrimSpace(cfg.AgentProfile),
		knowledgeContext:    strings.TrimSpace(cfg.KnowledgeContext),
		modelOverride:       strings.TrimSpace(cfg.ModelOverride),
		codeModeToolFactory: cfg.CodeModeToolFactory,
		sessions:            projectSessions,
		currentSession:      currentIdx,
		runLedger:           cfg.RunLedger,
		subagentEvidence:    cfg.SubagentEvidence,
		approvalRouter:      newTUIApprovalRouter(),
	}
	projectSessions[currentIdx].historyUse = 1
	for _, session := range projectSessions {
		configureSessionSubagentPolicy(session, evaluator)
	}

	// Create telemetry bridge for sidebar updates
	if cfg.Telemetry != nil {
		ctrl.telemetryBridge = NewTelemetryUIBridge(cfg.Telemetry, app)
	}

	// Set up callbacks
	app.SetCallbacks(
		ctrl.handleSubmit,
		ctrl.handleFileSelect,
		ctrl.handleShellCmd,
	)
	app.SetSessionCallbacks(
		ctrl.nextSessionAndRefreshNav,
		ctrl.prevSessionAndRefreshNav,
	)
	app.SetModelVariantCallbacks(
		ctrl.cycleModelVariant,
		ctrl.cycleRecentModel,
	)
	app.SetInterruptCallback(ctrl.cancelCurrentStream)
	app.SetSessionNavCallback(ctrl.handleSessionNodeSelected)
	app.SetApprovalCallback(ctrl.handleApproval)
	app.SetModelPickerActionCallback(ctrl.handleModelPickerAction)
	for _, session := range projectSessions {
		ctrl.configureSessionPermissions(session)
	}

	ctrl.refreshSessionNav()

	return ctrl, nil
}

func configureSessionSubagentPolicy(session *SessionState, evaluator types.RuleEvaluator) {
	if session == nil || session.ToolRegistry == nil {
		return
	}
	candidate, ok := session.ToolRegistry.Get("spawn_subagent")
	if !ok {
		return
	}
	if subagents, ok := candidate.(*builtin.SubagentTool); ok {
		subagents.SetEvaluator(evaluator)
	}
}

// configureSessionPermissions installs the same layered posture/project/user
// permission middleware used across Buckley runtimes, with the TUI's bounded
// approval broker as the interactive Ask surface.
func (c *Controller) configureSessionPermissions(sess *SessionState) {
	if c == nil || sess == nil || sess.ToolRegistry == nil || sess.permissionsReady {
		return
	}
	if c.approvalRouter == nil {
		c.approvalRouter = newTUIApprovalRouter()
	}
	broker := newTUIApprovalBroker(sess.ID, c.approvalRouter)
	broker.bindApp(c.app)
	sess.permissionBroker = broker
	sess.parkedDecisions = policy.NewParkedDecisionLog()
	runtime.InstallPermissionMiddleware(sess.ToolRegistry, c.cfg, runtime.PermissionOptions{
		WorkDir:         c.workDir,
		Evaluator:       c.evaluator,
		ParkedSink:      sess.parkedDecisions,
		ApprovalHandler: broker.Request,
		RequireApproval: true,
	})
	sess.permissionsReady = true
}

func (c *Controller) handleApproval(requestID string, approved, alwaysAllow bool) {
	if c == nil || c.approvalRouter == nil {
		return
	}
	c.approvalRouter.resolve(requestID, approved, alwaysAllow)
}

func loadControllerSessions(cfg ControllerConfig, workDir string, preview *WidgetApp) ([]*SessionState, int, error) {
	projectSessions, err := loadActiveProjectSessions(cfg, workDir)
	if err != nil {
		return nil, 0, err
	}
	sessions, current, err := resolveControllerSession(cfg, workDir, projectSessions)
	if err != nil {
		return nil, 0, err
	}
	selected := sessions[current]
	if preview != nil && cfg.Store != nil && selected.deferredHistory && selected.historyPreviewEligible && sessionWorkingMemoryBytes(cfg.Config) > 512*1024 {
		throwaway := conversation.New(selected.ID)
		if err := throwaway.LoadWorkingSet(cfg.Store, 512*1024); err == nil && throwaway.HasPartialHistory() && len(throwaway.Messages) > 0 {
			msgs := throwaway.Messages
			if len(msgs) > 12 {
				msgs = msgs[len(msgs)-12:]
			}
			renderConversationHistoryImmediately(preview, msgs)
			preview.render()
			preview.clearScrollback(false)
		}
	}
	if err := selected.loadRuntime(cfg.Store); err != nil {
		return nil, 0, fmt.Errorf("load selected session: %w", err)
	}
	return sessions, current, nil
}

func loadActiveProjectSessions(cfg ControllerConfig, workDir string) ([]*SessionState, error) {
	var projectSessions []*SessionState
	allSessions, err := cfg.Store.ListSessionsByRepo(workDir)
	if err != nil {
		return nil, fmt.Errorf("list project sessions: %w", err)
	}
	for _, saved := range allSessions {
		if saved.ProjectPath != workDir || saved.Status != storage.SessionStatusActive {
			continue
		}
		sessionID := saved.ID
		sess := &SessionState{ID: sessionID, Conversation: conversation.New(sessionID), deferredHistory: saved.MessageCount > 0, historyPreviewEligible: saved.MessageCount >= 64}
		sess.runtimeLoader = func(store *storage.Store) (*SessionState, error) {
			return newSessionState(cfg.Config, store, workDir, cfg.Telemetry, sessionID, true, cfg.CodeModeToolFactory, cfg.RunLedger, cfg.SubagentEvidence)
		}
		projectSessions = append(projectSessions, sess)
	}
	return projectSessions, nil
}

func resolveControllerSession(cfg ControllerConfig, workDir string, projectSessions []*SessionState) ([]*SessionState, int, error) {
	sessionID := cfg.SessionID
	if sessionID == "" {
		if len(projectSessions) > 0 {
			for i, sess := range projectSessions {
				if sess.deferredHistory || sess.Conversation != nil && len(sess.Conversation.Messages) > 0 {
					return projectSessions, i, nil
				}
			}
			return projectSessions, 0, nil
		}
		sess, err := createControllerSession(cfg, workDir, generatedControllerSessionID(workDir))
		if err != nil {
			return nil, 0, err
		}
		return []*SessionState{sess}, 0, nil
	}

	for i, s := range projectSessions {
		if s.ID == sessionID {
			return projectSessions, i, nil
		}
	}

	if len(projectSessions) > 0 {
		return projectSessions, 0, nil
	}

	sess, err := createControllerSession(cfg, workDir, sessionID)
	if err != nil {
		return nil, 0, err
	}
	return []*SessionState{sess}, 0, nil
}

func generatedControllerSessionID(workDir string) string {
	baseID := session.DetermineSessionID(workDir)
	timestamp := time.Now().Format("0102-150405") // MMDD-HHMMSS
	return fmt.Sprintf("%s-%s", baseID, timestamp)
}

func createControllerSession(cfg ControllerConfig, workDir, sessionID string) (*SessionState, error) {
	now := time.Now()
	sess := &storage.Session{
		ID:          sessionID,
		ProjectPath: workDir,
		CreatedAt:   now,
		LastActive:  now,
		Status:      storage.SessionStatusActive,
	}
	if err := cfg.Store.CreateSession(sess); err != nil {
		return nil, fmt.Errorf("create session: %w", err)
	}
	return newSessionState(cfg.Config, cfg.Store, workDir, cfg.Telemetry, sessionID, false, cfg.CodeModeToolFactory, cfg.RunLedger, cfg.SubagentEvidence)
}

// Run starts the TUI controller.
func (c *Controller) Run() error {
	// Start telemetry bridge for sidebar updates
	if c.telemetryBridge != nil {
		c.telemetryBridge.Start(context.Background())
	}
	defer func() {
		c.closeUndoStores()
		for _, sess := range c.sessions {
			if sess == nil {
				continue
			}
			if sess.permissionBroker != nil {
				sess.permissionBroker.close()
			}
			if sess.HookCloser != nil {
				_ = sess.HookCloser.Close()
			}
		}
	}()

	// Show welcome
	c.app.WelcomeScreen()

	// Add system context if available
	if c.projectCtx != nil && c.projectCtx.Loaded {
		c.app.addMessageImmediately("Project context loaded from AGENTS.md", "system")
	}

	// Load existing conversation history for current session
	sess := c.sessions[c.currentSession]
	if len(sess.Conversation.Messages) > 0 {
		c.app.addMessageImmediately(fmt.Sprintf("Resuming session: %s (%d messages)", sess.ID, len(sess.Conversation.Messages)), "system")
		renderConversationHistoryImmediately(c.app, sess.Conversation.Messages)
	}
	c.app.bindPresentationSession(sess.ID)

	// Run the app
	return c.app.Run()
}

// handleSubmit processes user input submission.
func (c *Controller) handleSubmit(text string) {
	if text == "" {
		return
	}

	// Handle commands
	if strings.HasPrefix(text, "/") {
		c.handleCommand(text)
		return
	}

	c.submitPrompt(text, true)
}

func (c *Controller) submitPrompt(text string, steering bool) {
	c.submitPromptWithIntent(text, steering, agentloop.UnknownIntent)
}

func (c *Controller) submitPromptWithIntent(text string, steering bool, taskIntent agentloop.TaskIntent) {
	if err := c.checkStorageBudget(context.Background()); err != nil {
		c.app.AddMessage(err.Error(), "system")
		c.app.SetStatus("Paused - storage budget")
		return
	}
	c.mu.Lock()

	// Get current session
	sess := c.sessions[c.currentSession]
	disableTools := shouldDisableToolsForPrompt(text)

	if sess.Compacting {
		c.mu.Unlock()
		c.app.AddMessage("Context compaction is running. Wait for it to finish before sending another message.", "system")
		return
	}
	if err := c.checkQueueMemory(sess, text); err != nil {
		c.mu.Unlock()
		c.app.AddMessage(err.Error(), "system")
		return
	}

	// Steering cancels the active model request and becomes the next visible
	// turn. Explicit queueing preserves the current run and FIFO order.
	if sess.Streaming {
		sess.MessageQueue = append(sess.MessageQueue, QueuedMessage{
			Content:      text,
			Timestamp:    time.Now(),
			DisableTools: disableTools,
			Steering:     steering,
			TaskIntent:   taskIntent,
		})
		cancel := sess.Cancel
		queued := len(sess.MessageQueue)
		c.mu.Unlock()
		label := " (queued)"
		status := fmt.Sprintf("Streaming... [%d queued]", queued)
		if steering {
			label = " (steering)"
			status = fmt.Sprintf("Steering active run... [%d pending]", queued)
		}
		c.app.AddMessage(text+label, "user")
		c.app.SetStatus(status)
		if steering && cancel != nil {
			cancel()
		}
		return
	}

	// Add user message to display
	c.app.AddMessage(text, "user")
	if disableTools {
		sess.DisableToolsNextTurn = true
	}

	// Create context with cancellation for this session
	ctx, cancel := context.WithCancel(context.Background())
	sess.Cancel = cancel
	sess.Streaming = true
	c.emitStreaming(sess.ID, true)
	c.mu.Unlock()

	// Start streaming response for this session
	go c.streamResponseWithIntent(ctx, text, sess, taskIntent)
}

func (c *Controller) handleTaskCommand(text string, commandName string) {
	intentRaw, prompt, ok := parseTUITaskCommand(text, commandName)
	if !ok || strings.TrimSpace(prompt) == "" {
		c.app.AddMessage("Usage: /task <unknown|read_only|mutation> <request>", "system")
		return
	}
	intent, err := parseTUITaskIntent(intentRaw)
	if err != nil {
		c.app.AddMessage(err.Error(), "system")
		return
	}
	c.submitPromptWithIntent(prompt, true, intent)
}

func parseTUITaskCommand(text string, commandName string) (intentRaw string, prompt string, ok bool) {
	rest := strings.TrimPrefix(text, commandName)
	rest = strings.TrimLeftFunc(rest, unicode.IsSpace)
	if rest == "" {
		return "", "", false
	}
	intentEnd := len(rest)
	for i, r := range rest {
		if unicode.IsSpace(r) {
			intentEnd = i
			break
		}
	}
	if intentEnd == len(rest) {
		return "", "", false
	}
	_, delimiterWidth := utf8.DecodeRuneInString(rest[intentEnd:])
	if delimiterWidth == 0 {
		return "", "", false
	}
	return rest[:intentEnd], rest[intentEnd+delimiterWidth:], true
}

func parseTUITaskIntent(raw string) (agentloop.TaskIntent, error) {
	intent, err := agentloop.ParseTaskIntent(raw)
	if err != nil {
		return "", err
	}
	return intent, nil
}

// handleCommand processes slash commands.
func (c *Controller) handleCommand(text string) {
	trimmed := strings.TrimLeftFunc(text, unicode.IsSpace)
	commandEnd := strings.IndexFunc(trimmed, unicode.IsSpace)
	if commandEnd < 0 {
		commandEnd = len(trimmed)
	}
	command := strings.ToLower(trimmed[:commandEnd])
	if command == "/advisor" {
		c.setAdvisor(strings.TrimSpace(trimmed[commandEnd:]))
		return
	}
	if command == "/btw" {
		c.handleAside(strings.TrimSpace(trimmed[commandEnd:]))
		return
	}
	if command == "/annotate" {
		c.handleAnnotation(strings.TrimSpace(trimmed[commandEnd:]))
		return
	}
	if command == "/swarm" {
		c.handleSwarmCommand(subagentCommandArgs(trimmed[commandEnd:]))
		return
	}
	if command == "/arbiter" {
		c.handleArbiterCommand(subagentCommandArgs(trimmed[commandEnd:]))
		return
	}
	if command == "/fleet" {
		c.handleFleetCommand()
		return
	}
	if command == "/agent" || command == "/agents" {
		c.handleSubagentCommand(subagentCommandArgs(trimmed[commandEnd:]))
		return
	}
	if command == "/consult" {
		c.handleSubagentCommand(subagentCommandArgs("consult" + trimmed[commandEnd:]))
		return
	}
	parts := strings.Fields(text)
	if len(parts) == 0 {
		return
	}

	cmd := strings.ToLower(parts[0])

	switch cmd {
	case "/new":
		c.newSession()
		c.refreshSessionNav()

	case "/clear", "/reset":
		c.clearCurrentSession()

	case "/sessions", "/tabs":
		c.listSessions()

	case "/resume":
		if len(parts) < 2 {
			c.app.AddMessage("Usage: /resume <session number or id>. Run /sessions to list saved sessions.", "system")
			return
		}
		c.resumeSession(strings.Join(parts[1:], " "))
		c.refreshSessionNav()

	case "/next", "/n":
		c.nextSessionAndRefreshNav()

	case "/prev", "/p":
		c.prevSessionAndRefreshNav()

	case "/model", "/models":
		if len(parts) > 1 {
			sub := strings.ToLower(parts[1])
			if sub == "curate" || sub == "curated" {
				c.handleModelCurate(parts[2:])
				return
			}
			modelID := strings.TrimSpace(strings.Join(parts[1:], " "))
			c.setExecutionModel(modelID)
		} else {
			c.showLiveModelPicker()
		}

	case "/effort", "/reasoning":
		c.setReasoningEffort(parts[1:])

	case "/tokens", "/context", "/usage", "/status":
		c.showContextReport()

	case "/history":
		c.showHistory(parts[1:])

	case "/export":
		c.exportCurrentSession(parts[1:])

	case "/compact", "/summarize":
		c.compactCurrentSession()

	case "/cancel", "/stop":
		c.cancelCurrentStream()

	case "/undo":
		c.undoLastTurn()

	case "/redo":
		c.redoLastTurn()

	case "/queue":
		prompt := strings.TrimSpace(strings.TrimPrefix(text, parts[0]))
		if prompt == "" {
			c.app.AddMessage("Usage: /queue <message>", "system")
			return
		}
		c.submitPrompt(prompt, false)

	case "/steer":
		prompt := strings.TrimSpace(strings.TrimPrefix(text, parts[0]))
		if prompt == "" {
			c.app.AddMessage("Usage: /steer <message>", "system")
			return
		}
		c.submitPrompt(prompt, true)

	case "/task":
		c.handleTaskCommand(text, parts[0])

	case "/plans":
		c.showPlans()

	case "/config":
		c.showConfigSummary()

	case "/help":
		c.app.AddMessage(`**Commands**

- /new — Start a new session
- /clear, /reset — Clear the current session
- /tokens, /context — Show context, token, and tool-output budget
- /compact — Summarize older context in the current session
- /history — Show recent conversation turns
- /export [file] — Export the current conversation to Markdown
- /cancel, /stop — Cancel the current response and clear queued input
- /undo — Revert the last assistant turn's messages and file changes
- /redo — Restore a turn /undo reverted
- /steer \<message\> — Interrupt and redirect the active response
- /queue \<message\> — Run a follow-up after the active response
- /task \<intent\> \<request\> — Run with unknown, read_only, or mutation intent
- /agents — List active subagents
- /swarm — Plan, check, run, and manage Eusocia swarms
- /agent spawn [@name] [--model id] [--effort level] [--budget usd] \<task\> — Start a subagent
- /consult \<model\> [--effort level] [--budget usd] \<question\> — Bring a second opinion into the chat
- /agent send \<target\> \<message\> — Send a message to one, a group, or all subagents
- /agent steer \<target\> \<message\> — Send high-priority user steering
- /agent cancel \<target\> [reason] — Cancel one, a group, or all subagents
- /sessions, /tabs — List active sessions
- /resume \<session\> — Open a saved session by number or ID
- /next, /n — Switch to next session
- /prev, /p — Switch to previous session
- /model [id] — Pick or set the execution model
- /effort [level] — Show or set reasoning effort
- /model curate — Curate models for ACP/editor pickers
- /skill [name|list] — List or activate a skill
- /plans — List saved plans
- /config — Show active Buckley config summary
- /review — Review current git diff
- /annotate path:line:note — Flag an added line for /review
- /btw question — Ask a side question without changing the session
- /commit — Generate commit message for staged changes
- /help — Show this help
- /quit, /exit — Exit Buckley

**Shortcuts**

Shift+Enter (new line), Ctrl+C (interrupt active work), Alt+Right (next), Alt+Left (prev), Alt+C (copy last code), Alt+M (cycle model variant), Alt+R (cycle recent model), Ctrl+F (search)`, "system")

	case "/quit", "/exit":
		c.app.Quit()

	case "/review":
		c.handleReview()

	case "/commit":
		c.handleCommit()

	case "/skill", "/skills":
		c.handleSkillCommand(parts[1:])

	default:
		c.app.AddMessage("Unknown command: "+cmd+". Type /help for available commands.", "system")
	}
}

func (c *Controller) showModelPickerLocked() {
	items, _ := c.collectModelPickerItemsLocked(nil)
	if len(items) == 0 {
		return
	}

	c.app.ShowModelPicker(items, ModelPickerActionSelectExecution)
}

func (c *Controller) showLiveModelPicker() {
	if c.modelMgr == nil {
		c.app.AddMessage("Model catalog unavailable in this session.", "system")
		return
	}
	c.app.StartProcessStatus("Refreshing OpenRouter model catalog")
	go func() {
		err := c.modelMgr.RefreshProviderCatalog("openrouter")
		c.app.StopProcessStatus()
		if err != nil {
			c.app.AddMessage("OpenRouter catalog refresh failed; showing the last available catalog: "+err.Error(), "system")
		}
		c.mu.Lock()
		c.showModelPickerLocked()
		c.mu.Unlock()
	}()
}

func (c *Controller) collectModelPickerItemsLocked(curated map[string]struct{}) ([]widgets.PaletteItem, map[string]model.ModelInfo) {
	if c.modelMgr == nil {
		c.app.AddMessage("Model catalog unavailable in this session.", "system")
		return nil, nil
	}

	catalog := c.modelMgr.GetCatalog()
	if catalog == nil || len(catalog.Data) == 0 {
		c.app.AddMessage("No models available from configured providers.", "system")
		return nil, nil
	}

	execID := strings.TrimSpace(c.cfg.Models.Execution)
	planID := strings.TrimSpace(c.cfg.Models.Planning)
	reviewID := strings.TrimSpace(c.cfg.Models.Review)
	return buildModelPickerItems(catalog.Data, c.modelMgr, execID, planID, reviewID, curated)
}

func (c *Controller) handleModelCurate(args []string) {
	if len(args) == 0 {
		c.mu.Lock()
		c.showModelCuratePickerLocked()
		c.mu.Unlock()
		return
	}

	sub := strings.ToLower(args[0])
	switch sub {
	case "list":
		c.showCuratedModelsLocked()
	case "clear":
		c.mu.Lock()
		c.cfg.Models.Curated = nil
		c.mu.Unlock()
		c.app.AddMessage("Cleared curated models. Use /model curate save to persist.", "system")
	case "save":
		target := "project"
		if len(args) > 1 {
			target = strings.ToLower(args[1])
		}
		c.saveCuratedModels(target)
	case "add":
		modelID := strings.TrimSpace(strings.Join(args[1:], " "))
		if modelID == "" {
			c.app.AddMessage("Model ID required. Usage: /model curate add <id>", "system")
			return
		}
		c.addCuratedModel(modelID)
	case "remove", "rm":
		modelID := strings.TrimSpace(strings.Join(args[1:], " "))
		if modelID == "" {
			c.app.AddMessage("Model ID required. Usage: /model curate remove <id>", "system")
			return
		}
		c.removeCuratedModel(modelID)
	default:
		c.app.AddMessage("Usage: /model curate [list|add|remove|clear|save]", "system")
	}
}

func (c *Controller) showModelCuratePickerLocked() {
	curatedSet := curatedModelSet(c.cfg.Models.Curated)
	items, _ := c.collectModelPickerItemsLocked(curatedSet)
	if len(items) == 0 {
		return
	}

	c.app.ShowModelPicker(items, ModelPickerActionToggleCurated)
}

func (c *Controller) handleModelPickerAction(action ModelPickerAction, itemID string, data any) {
	modelID := itemID
	if id, ok := data.(string); ok && strings.TrimSpace(id) != "" {
		modelID = id
	}
	switch action {
	case ModelPickerActionSelectExecution:
		c.setExecutionModel(modelID)
	case ModelPickerActionToggleCurated:
		if c.toggleCuratedModel(modelID) {
			c.app.AddMessage("Curated models updated. Use /model curate save to persist.", "system")
		}
	}
}

func (c *Controller) toggleCuratedModel(modelID string) bool {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return false
	}
	if c.modelMgr != nil && !catalogHasModel(c.modelMgr, modelID) {
		c.app.AddMessage("Model not found in catalog: "+modelID, "system")
		return false
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	curated := append([]string{}, c.cfg.Models.Curated...)
	for i, id := range curated {
		if id == modelID {
			curated = append(curated[:i], curated[i+1:]...)
			c.cfg.Models.Curated = curated
			return true
		}
	}
	curated = append(curated, modelID)
	c.cfg.Models.Curated = curated
	return true
}

func (c *Controller) addCuratedModel(modelID string) {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return
	}
	if c.modelMgr != nil && !catalogHasModel(c.modelMgr, modelID) {
		c.app.AddMessage("Model not found in catalog: "+modelID, "system")
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	for _, id := range c.cfg.Models.Curated {
		if id == modelID {
			c.app.AddMessage("Model already in curated list: "+modelID, "system")
			return
		}
	}
	c.cfg.Models.Curated = append(c.cfg.Models.Curated, modelID)
	c.app.AddMessage("Added model to curated list. Use /model curate save to persist.", "system")
}

func (c *Controller) removeCuratedModel(modelID string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	curated := append([]string{}, c.cfg.Models.Curated...)
	for i, id := range curated {
		if id == modelID {
			curated = append(curated[:i], curated[i+1:]...)
			c.cfg.Models.Curated = curated
			c.app.AddMessage("Removed model from curated list. Use /model curate save to persist.", "system")
			return
		}
	}
	c.app.AddMessage("Model not in curated list: "+modelID, "system")
}

func (c *Controller) showCuratedModelsLocked() {
	c.mu.Lock()
	curated := append([]string{}, c.cfg.Models.Curated...)
	c.mu.Unlock()

	if len(curated) == 0 {
		c.app.AddMessage("Curated list is empty. ACP will use execution/planning/review defaults.", "system")
		return
	}
	c.app.AddMessage("Curated models:\n- "+strings.Join(curated, "\n- "), "system")
}

func (c *Controller) saveCuratedModels(target string) {
	c.mu.Lock()
	curated := append([]string{}, c.cfg.Models.Curated...)
	c.mu.Unlock()

	path, err := curatedConfigPath(c.workDir, target)
	if err != nil {
		c.app.AddMessage("Could not resolve config path: "+err.Error(), "system")
		return
	}
	if err := writeCuratedModels(path, curated); err != nil {
		c.app.AddMessage("Failed to write curated models: "+err.Error(), "system")
		return
	}
	c.app.AddMessage("Saved curated models to "+path, "system")
}

func curatedConfigPath(workDir, target string) (string, error) {
	target = strings.TrimSpace(strings.ToLower(target))
	switch target {
	case "", "project":
		return filepath.Join(workDir, ".buckley", "config.yaml"), nil
	case "user", "global":
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, ".buckley", "config.yaml"), nil
	default:
		return "", fmt.Errorf("unknown target %q (use project or user)", target)
	}
}

func writeCuratedModels(path string, curated []string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	var raw map[string]any
	data, err := os.ReadFile(path)
	if err == nil {
		if err := yaml.Unmarshal(data, &raw); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if raw == nil {
		raw = make(map[string]any)
	}

	modelsRaw, ok := raw["models"].(map[string]any)
	if !ok {
		modelsRaw = make(map[string]any)
	}
	modelsRaw["curated"] = curated
	raw["models"] = modelsRaw

	out, err := yaml.Marshal(raw)
	if err != nil {
		return err
	}
	return os.WriteFile(path, out, 0o644)
}

func curatedModelSet(models []string) map[string]struct{} {
	set := make(map[string]struct{}, len(models))
	for _, id := range models {
		if id = strings.TrimSpace(id); id != "" {
			set[id] = struct{}{}
		}
	}
	return set
}

func appendModelTag(tags []string, curated map[string]struct{}, modelID string) []string {
	if curated == nil {
		return tags
	}
	if _, ok := curated[modelID]; ok {
		if len(tags) == 0 {
			return []string{"curated"}
		}
		return append(tags, "curated")
	}
	return tags
}

func (c *Controller) setExecutionModel(modelID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.setExecutionModelLocked(modelID)
}

func (c *Controller) setExecutionModelLocked(modelID string) {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		c.app.AddMessage("Model ID required. Try /model to open the picker.", "system")
		return
	}

	if c.modelMgr != nil && !catalogHasModel(c.modelMgr, modelID) {
		c.app.AddMessage("Model not found in catalog: "+modelID, "system")
		return
	}

	c.cfg.Models.Execution = modelID
	c.modelOverride = modelID
	c.rememberRecentModel(modelID)
	c.app.SetModelName(modelID)
	notice := "Execution model set to " + modelID
	if len(c.sessions) > 0 && c.sessions[c.currentSession].Streaming {
		notice += " (applies to the next model turn; the active request continues)"
	}
	c.app.AddMessage(notice, "system")
}

func catalogHasModel(mgr *model.Manager, modelID string) bool {
	if mgr == nil {
		return true
	}
	route, err := mgr.ResolveModelRoute(modelID)
	if err != nil {
		return false
	}
	_, err = mgr.GetModelInfoForRoute(route)
	return err == nil
}

func modelGroupKey(modelID string, mgr *model.Manager) string {
	if parts := strings.SplitN(modelID, "/", 2); len(parts) == 2 {
		return parts[0]
	}
	if mgr != nil {
		if provider := mgr.ProviderIDForModel(modelID); provider != "" {
			return provider
		}
	}
	return "other"
}

func modelLabel(modelID, group string) string {
	label := modelID
	prefix := group + "/"
	if group != "" && group != "other" && strings.HasPrefix(modelID, prefix) {
		label = strings.TrimPrefix(modelID, prefix)
	}
	if strings.TrimSpace(label) == "" {
		return modelID
	}
	return label
}

func modelRoleTags(modelID, execID, planID, reviewID string) []string {
	var tags []string
	if execID != "" && modelID == execID {
		tags = append(tags, "exec")
	}
	if planID != "" && modelID == planID {
		tags = append(tags, "plan")
	}
	if reviewID != "" && modelID == reviewID {
		tags = append(tags, "review")
	}
	return tags
}

func preferredModelIDs(execID, planID, reviewID string, catalog map[string]model.ModelInfo) []string {
	ids := make([]string, 0, 5)
	seen := make(map[string]struct{})
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		if catalog != nil {
			if _, ok := catalog[id]; !ok {
				return
			}
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}

	add(execID)
	add(planID)
	add(reviewID)
	add("z-ai/glm-5.4")
	add("moonshotai/kimi-k3.1-pro")
	add("qwen/qwen4-max")
	add("deepseek/deepseek-v4-pro-0813")
	return ids
}

// newSession creates a new session, clearing the current conversation.
func (c *Controller) newSession() {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Mark old session as completed
	oldSess := c.sessions[c.currentSession]
	if oldSess.Compacting {
		c.app.AddMessage("Context compaction is running. Wait for it to finish before starting a new session.", "system")
		return
	}
	if oldSess.Streaming {
		c.app.AddMessage("A response is still running. Use /cancel before starting a new session.", "system")
		return
	}
	if oldSess.ID != "" {
		_ = c.store.SetSessionStatus(oldSess.ID, storage.SessionStatusCompleted)
	}

	// Generate new session ID
	baseID := session.DetermineSessionID(c.workDir)
	timestamp := time.Now().Format("0102-150405")
	newSessionID := fmt.Sprintf("%s-%s", baseID, timestamp)

	// Create new session in store
	now := time.Now()
	storageSess := &storage.Session{
		ID:          newSessionID,
		ProjectPath: c.workDir,
		CreatedAt:   now,
		LastActive:  now,
		Status:      storage.SessionStatusActive,
	}
	if err := c.store.CreateSession(storageSess); err != nil {
		c.app.AddMessage("Error creating session: "+err.Error(), "system")
		return
	}

	// Create new session state and add to list
	newSess, err := newSessionState(c.cfg, c.store, c.workDir, c.telemetry, newSessionID, false, c.codeModeToolFactory, c.runLedger, c.subagentEvidence)
	if err != nil {
		c.app.AddMessage("Error creating session: "+err.Error(), "system")
		return
	}
	configureSessionSubagentPolicy(newSess, c.evaluator)
	c.configureSessionPermissions(newSess)
	c.sessions = append([]*SessionState{newSess}, c.sessions...)
	c.currentSession = 0
	c.conversation = newSess.Conversation
	c.registry = newSess.ToolRegistry
	c.historyClock++
	newSess.historyUse = c.historyClock
	cacheErr := c.boundIdleHistoryLocked()

	// Clear scrollback and show fresh welcome
	c.app.ClearScrollback()
	c.app.WelcomeScreen()
	c.app.bindPresentationSession(newSessionID)
	c.app.AddMessage("New session started: "+newSessionID, "system")
	if cacheErr != nil {
		c.app.AddMessage("Keeping inactive history in memory: "+cacheErr.Error(), "system")
	}
	c.app.SetStatus("Ready")
}

// buildMessagesForSession constructs the message list for the API using a specific session.
func (c *Controller) buildMessagesForSession(sess *SessionState) []model.Message {
	return c.buildMessagesForSessionHistory(sess, false)
}

// buildContinuationMessagesForSession constructs the message list using the
// raw durable transcript rather than ToEfficientModelMessages's independent
// compaction pass. A continuation-aware turn compacts once, via
// ProjectModelMessagesForRequestPinned, so the represented/pinned suffix
// (decision 0001) is never touched by an earlier, pin-unaware pass.
func (c *Controller) buildContinuationMessagesForSession(sess *SessionState) []model.Message {
	return c.buildMessagesForSessionHistory(sess, true)
}

func (c *Controller) buildMessagesForSessionHistory(sess *SessionState, rawHistory bool) []model.Message {
	messages := []model.Message{}

	// System prompt
	systemPrompt := c.buildSystemPrompt(sess)
	messages = append(messages, model.Message{
		Role:    "system",
		Content: systemPrompt,
	})

	// Add conversation history from session
	if sess != nil && sess.Conversation != nil {
		if rawHistory {
			messages = append(messages, sess.Conversation.ToModelMessages()...)
		} else {
			messages = append(messages, sess.Conversation.ToEfficientModelMessages()...)
		}
	}

	return truncateModelToolMessages(messages, defaultTUIToolModelMaxBytes)
}

func truncateModelToolMessages(messages []model.Message, maxBytes int) []model.Message {
	if maxBytes <= 0 {
		return messages
	}
	for i := range messages {
		if messages[i].Role != "tool" {
			continue
		}
		content, ok := messages[i].Content.(string)
		if !ok {
			continue
		}
		messages[i].Content = truncateModelToolOutput(content, maxBytes)
	}
	return messages
}

func takePrefixBytes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	cut := 0
	for i := range s {
		if i > n {
			break
		}
		cut = i
	}
	if cut == 0 {
		return ""
	}
	return s[:cut]
}

func takeSuffixBytes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	start := len(s)
	for i := range s {
		if len(s)-i <= n {
			start = i
			break
		}
	}
	return s[start:]
}

// buildSystemPrompt constructs the system prompt.
func (c *Controller) buildSystemPrompt(sess *SessionState) string {
	basePrompt := prompts.DefaultToolUseSystemPrompt + "\n\nIf the user asks to create a new skill, call create_skill to save it."
	if sessionCodeModeEnabled(sess) {
		basePrompt += "\n\n" + prompts.CodeModeSystemPrompt
	}
	projectRaw := ""
	if c.projectCtx != nil {
		projectRaw = c.projectCtx.RawContent
	}
	skillDescriptions := ""
	if sess != nil && sess.SkillRegistry != nil {
		skillDescriptions = sess.SkillRegistry.GetDescriptions()
		if active := sess.SkillRegistry.ActiveInstructions(sess.SkillState); active != "" {
			basePrompt += "\n\n" + active
		}
	}
	return prompts.BuildRuntimeSystemPrompt(prompts.RuntimePromptInput{
		Evaluator:         c.evaluator,
		BasePrompt:        basePrompt,
		AgentProfile:      c.agentProfile,
		ProjectContext:    projectRaw,
		KnowledgeContext:  c.knowledgeContext,
		WorkDir:           c.workDir,
		RootDir:           c.workDir,
		SkillsDescription: skillDescriptions,
		TaskType:          "coding",
		GTSAvailable:      commandAvailable("gts"),
	})
}

func sessionCodeModeEnabled(sess *SessionState) bool {
	if sess == nil || sess.ToolRegistry == nil {
		return false
	}
	_, ok := sess.ToolRegistry.Get("exec_program")
	return ok
}

// handleFileSelect processes file selection from the picker.
func (c *Controller) handleFileSelect(path string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Read file and add to context
	fullPath := filepath.Join(c.workDir, path)
	content, err := os.ReadFile(fullPath)
	if err != nil {
		c.app.AddMessage(fmt.Sprintf("Error reading file: %v", err), "system")
		return
	}

	// Add file content as context
	msg := fmt.Sprintf("File: %s\n```\n%s\n```", path, string(content))
	c.app.AddMessage(msg, "system")
}

// handleShellCmd executes a shell command.
func (c *Controller) handleShellCmd(cmd string) string {
	// For now, just indicate what would be executed
	// Full shell execution would need sandboxing considerations
	return fmt.Sprintf("Would execute: %s", cmd)
}

func commandAvailable(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// defaultTUIMaxOutputBytes limits tool output in TUI mode.
const defaultTUIMaxOutputBytes = 100_000

// defaultTUIToolModelMaxBytes limits each tool result sent back to the model.
const defaultTUIToolModelMaxBytes = 24 * 1024

// buildRegistry creates the tool registry with all available tools.
func buildRegistry(cfg *config.Config, store *storage.Store, workDir string, hub *telemetry.Hub, sessionID string) (*tool.Registry, io.Closer) {
	registry := tool.NewRegistry()

	// Enable todo tracking and code index before runtime configuration.
	if store != nil {
		registry.SetTodoStore(tool.TodoStoreAdapter{Store: store})
		registry.EnableCodeIndex(store)
	}

	// Permission middleware is installed in Controller.configureSessionPermissions
	// once the interactive approval broker and rules evaluator are bound.
	registryOpts := runtime.RegistryOptions{
		Config:           cfg,
		WorkDir:          workDir,
		SessionID:        sessionID,
		Telemetry:        hub,
		DefaultMaxOutput: defaultTUIMaxOutputBytes,
		SkipPermissions:  true,
	}
	if store != nil {
		registryOpts.DB = store.DB()
	}
	handles, err := runtime.ConfigureToolRegistry(context.Background(), registry, registryOpts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: failed to configure runtime tools: %v\n", err)
		if handles != nil {
			_ = handles.Close()
		}
		_ = registry.Close()
		return tool.NewEmptyRegistry(), nil
	}
	for _, warning := range handles.Warnings {
		fmt.Fprintf(os.Stderr, "Warning: %s\n", warning)
	}
	return registry, handles
}

// listSessions shows persisted sessions for this project, including completed
// sessions that can be resumed.
func (c *Controller) listSessions() {
	if c.store == nil {
		c.app.AddMessage("Session storage unavailable", "system")
		return
	}
	sessions, err := c.store.ListSessionsByRepo(c.workDir)
	if err != nil {
		c.app.AddMessage("Could not list sessions: "+err.Error(), "system")
		return
	}

	var sb strings.Builder
	sb.WriteString("Saved sessions:\n")
	visible := 0
	for _, sess := range sessions {
		if sess.ProjectPath != c.workDir {
			continue
		}
		visible++
		marker := "  "
		if current := c.currentSessionState(); current != nil && current.ID == sess.ID {
			marker = "→ "
		}
		fmt.Fprintf(&sb, "%s[%d] %s · %s · %d messages\n", marker, visible, sess.ID, sess.Status, sess.MessageCount)
	}
	if visible == 0 {
		sb.WriteString("No saved sessions for this project.\n")
	} else {
		sb.WriteString("\nUse /resume <number or id> to open a session.")
	}
	c.app.AddMessage(sb.String(), "system")
}

func (c *Controller) resumeSession(reference string) {
	if c.store == nil {
		c.app.AddMessage("Session storage unavailable", "system")
		return
	}
	reference = strings.TrimSpace(reference)
	n, err := strconv.Atoi(reference)
	var target *storage.Session
	if err != nil {
		target, err = c.store.GetSession(reference)
		if err != nil {
			c.app.AddMessage("Could not load session: "+err.Error(), "system")
			return
		}
		if target != nil && target.ProjectPath != c.workDir {
			target = nil
		}
	} else {
		all, err := c.store.ListSessionsByRepo(c.workDir)
		if err != nil {
			c.app.AddMessage("Could not list sessions: "+err.Error(), "system")
			return
		}
		project := make([]storage.Session, 0)
		for _, sess := range all {
			if sess.ProjectPath == c.workDir {
				project = append(project, sess)
			}
		}
		if n > 0 && n <= len(project) {
			target = &project[n-1]
		} else {
			for i := range project {
				if project[i].ID == reference {
					target = &project[i]
					break
				}
			}
		}
	}
	if target == nil {
		c.app.AddMessage("Session not found. Run /sessions and use its number or full id.", "system")
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, sess := range c.sessions {
		if sess.ID == target.ID {
			c.switchToSessionLocked(i)
			return
		}
	}
	if err := c.store.SetSessionStatus(target.ID, storage.SessionStatusActive); err != nil {
		c.app.AddMessage("Could not resume session: "+err.Error(), "system")
		return
	}
	sess, err := newSessionState(c.cfg, c.store, c.workDir, c.telemetry, target.ID, true, c.codeModeToolFactory, c.runLedger, c.subagentEvidence)
	if err != nil {
		c.app.AddMessage("Could not load session: "+err.Error(), "system")
		return
	}
	configureSessionSubagentPolicy(sess, c.evaluator)
	c.configureSessionPermissions(sess)
	c.sessions = append([]*SessionState{sess}, c.sessions...)
	c.currentSession = 0
	c.switchToSessionLocked(0)
}

// nextSession switches to the next session.
func (c *Controller) nextSession() {
	c.mu.Lock()
	defer c.mu.Unlock()

	if len(c.sessions) <= 1 {
		c.app.AddMessage("No other sessions to switch to", "system")
		return
	}

	c.switchToSessionLocked((c.currentSession + 1) % len(c.sessions))
}

// nextSessionAndRefreshNav switches to the next session and refreshes the
// navigator's Sessions section, for callers that cannot append the
// refresh themselves (the Alt+Right keybind).
func (c *Controller) nextSessionAndRefreshNav() {
	c.nextSession()
	c.refreshSessionNav()
}

// prevSessionAndRefreshNav is prevSession's Alt+Left counterpart.
func (c *Controller) prevSessionAndRefreshNav() {
	c.prevSession()
	c.refreshSessionNav()
}

// prevSession switches to the previous session.
func (c *Controller) prevSession() {
	c.mu.Lock()
	defer c.mu.Unlock()

	if len(c.sessions) <= 1 {
		c.app.AddMessage("No other sessions to switch to", "system")
		return
	}

	c.switchToSessionLocked((c.currentSession - 1 + len(c.sessions)) % len(c.sessions))
}

// switchToSessionLocked loads a session by index.
// Must be called with c.mu held.
func (c *Controller) switchToSessionLocked(idx int) {
	if idx < 0 || idx >= len(c.sessions) {
		return
	}

	sess := c.sessions[idx]
	if err := c.loadSessionRuntimeLocked(sess); err != nil {
		c.app.AddMessage("Could not load session: "+err.Error(), "system")
		return
	}
	if sess.deferredHistory {
		if err := sess.Conversation.LoadWorkingSet(c.store, sessionWorkingMemoryBytes(c.cfg)); err != nil {
			c.app.AddMessage("Could not load session: "+err.Error(), "system")
			return
		}
		sess.deferredHistory = false
	}
	c.currentSession = idx
	c.conversation = sess.Conversation
	c.registry = sess.ToolRegistry
	cacheErr := c.boundIdleHistoryLocked()

	// Clear and rebuild display
	c.app.ClearScrollback()
	c.app.WelcomeScreen()

	statusMsg := fmt.Sprintf("Switched to session: %s", sess.ID)
	if sess.Streaming {
		statusMsg += " (response in progress)"
	}
	c.app.addMessageImmediately(statusMsg, "system")

	// Replay conversation to display
	renderConversationHistoryImmediately(c.app, sess.Conversation.Messages)
	c.app.bindPresentationSession(sess.ID)
	if cacheErr != nil {
		c.app.addMessageImmediately("Keeping inactive history in memory: "+cacheErr.Error(), "system")
	}

	if sess.Streaming {
		c.app.SetStatus("Streaming...")
	} else {
		c.app.SetStatus("Ready")
	}
}

// shutdownContext returns the controller lifetime context, or
// context.Background() for directly constructed controllers without one.
func (c *Controller) shutdownContext() context.Context {
	if c == nil || c.shutdownCtx == nil {
		return context.Background()
	}
	return c.shutdownCtx
}

// Stop gracefully stops the controller.
func (c *Controller) Stop() {
	if c.shutdownCancel != nil {
		c.shutdownCancel()
	}
	// Stop telemetry bridge
	if c.telemetryBridge != nil {
		c.telemetryBridge.Stop()
	}

	c.mu.Lock()
	// Cancel all streaming sessions
	for _, sess := range c.sessions {
		if sess.Cancel != nil {
			sess.Cancel()
		}
		if sess.permissionBroker != nil {
			sess.permissionBroker.close()
		}
		if sess.ToolRegistry != nil {
			_ = sess.ToolRegistry.Close()
		}
	}
	c.mu.Unlock()
	c.closeUndoStores()
	c.app.Quit()
}

// saveLatestConversationMessage persists the newest model-visible turn for a session.
func (c *Controller) saveLatestConversationMessage(sess *SessionState) error {
	if c == nil || c.store == nil || sess == nil || sess.Conversation == nil {
		return nil
	}
	if len(sess.Conversation.Messages) == 0 {
		return nil
	}
	msg := sess.Conversation.Messages[len(sess.Conversation.Messages)-1]
	if err := sess.Conversation.SaveMessage(c.store, msg); err != nil {
		sess.persistenceErr = err
		c.app.AddMessage("Error saving chat turn: "+err.Error(), "system")
		return err
	}
	sess.persistenceErr = nil
	return nil
}

// handleReview reviews the current git diff in conversation.
func (c *Controller) handleReview() {
	// Get git diff (staged + unstaged)
	diff, err := c.getGitDiff()
	if err != nil {
		c.app.AddMessage(fmt.Sprintf("Error getting diff: %v", err), "system")
		return
	}

	if len(diff.Files) == 0 {
		c.app.AddMessage("No changes to review. Stage some changes or make modifications first.", "system")
		return
	}

	// Shape through diffsignal: low-signal noise summarised, budget enforced.
	shaped := shapeDiff(diff, diffsignal.ReviewDiffBudget)

	// Build review prompt
	prompt := fmt.Sprintf(`Please review the following code changes and provide feedback:

%s

Focus on:
1. **Correctness** - Logic errors, edge cases, potential bugs
2. **Security** - Vulnerabilities, injection risks, auth issues
3. **Performance** - Inefficiencies, N+1 queries, memory leaks
4. **Style** - Naming, conventions, readability
5. **Architecture** - Design concerns, coupling, abstractions

Be specific with file:line references. Flag critical issues first.`, "```diff\n"+shaped+"\n```")

	if sess := c.currentSessionState(); sess != nil && len(sess.reviewNotes) > 0 {
		if err := sess.reviewNotes.Validate(shaped); err != nil {
			c.app.AddMessage(err.Error()+". Clear stale notes with /annotate clear.", "system")
			return
		}
		prompt += sess.reviewNotes.Prompt(nil)
	}
	c.startSessionPrompt("/review", prompt)
}

// handleCommit generates a commit message for staged changes.
func (c *Controller) handleCommit() {
	// Get staged diff only
	diff, err := c.getGitDiffStaged()
	if err != nil {
		c.app.AddMessage(fmt.Sprintf("Error getting staged changes: %v", err), "system")
		return
	}

	if len(diff.Files) == 0 {
		c.app.AddMessage("No staged changes. Use `git add` to stage files first.", "system")
		return
	}

	// Shape through diffsignal: low-signal noise summarised, budget enforced.
	shaped := shapeDiff(diff, diffsignal.CommitDiffBudget)

	// Get recent commit messages for style reference
	recentCommits := c.getRecentCommits(5)

	// Build commit message generation prompt
	prompt := fmt.Sprintf(`Generate a commit message for these staged changes:

%s

Recent commit style for reference:
%s

Requirements:
- Use conventional commit format: type(scope): description
- Types: feat, fix, refactor, docs, test, chore, perf, style
- First line under 72 chars
- Be specific about what changed and why
- Add body if changes are complex

Output ONLY the commit message, nothing else.`, "```diff\n"+shaped+"\n```", recentCommits)

	c.startSessionPrompt("/commit", prompt)
}

func (c *Controller) handleSkillCommand(args []string) {
	sess := c.currentSessionState()
	if sess == nil || sess.SkillRegistry == nil || sess.SkillState == nil {
		c.app.AddMessage("Skill system unavailable in this session.", "system")
		return
	}

	if len(args) == 0 || strings.EqualFold(args[0], "list") {
		c.app.AddMessage(formatSkillList(sess.SkillRegistry), "system")
		return
	}

	name := strings.TrimSpace(strings.Join(args, " "))
	if name == "" {
		c.app.AddMessage("Usage: /skill <name>.", "system")
		return
	}

	content, err := activateSessionSkill(sess, name)
	if err != nil {
		c.app.AddMessage(err.Error(), "system")
		return
	}
	c.app.AddMessage(content, "system")
}

func (c *Controller) currentSessionState() *SessionState {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.currentSession < 0 || c.currentSession >= len(c.sessions) {
		return nil
	}
	return c.sessions[c.currentSession]
}

func formatSkillList(registry *skill.Registry) string {
	names := make([]string, 0)
	for _, s := range registry.List() {
		names = append(names, s.GetName())
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "No skills available."
	}

	var b strings.Builder
	b.WriteString("Available skills:\n")
	for _, name := range names {
		b.WriteString("- " + name + "\n")
	}
	return strings.TrimSpace(b.String())
}

func activateSessionSkill(sess *SessionState, name string) (string, error) {
	if sess == nil || sess.ToolRegistry == nil {
		return "", fmt.Errorf("Error activating skill %q: tool registry unavailable", name)
	}
	result, err := sess.ToolRegistry.ExecuteWithContext(context.Background(), "activate_skill", map[string]any{
		"action": "activate",
		"skill":  name,
		"scope":  "user request",
	})
	if err != nil {
		return "", fmt.Errorf("Error activating skill %q: %v", name, err)
	}
	content, ok := formatSkillActivationResult(name, result)
	if !ok {
		return "", fmt.Errorf("Error activating skill %q.", name)
	}
	return content, nil
}

func formatSkillActivationResult(name string, result *builtin.Result) (string, bool) {
	if result == nil || !result.Success {
		if result != nil && result.Error != "" {
			return fmt.Sprintf("Error activating skill %q: %s", name, result.Error), true
		}
		return "", false
	}

	message, _ := result.Data["message"].(string)
	content, _ := result.Data["content"].(string)
	if content != "" && message != "" {
		return message + "\n\n" + content, true
	}
	if content != "" {
		return content, true
	}
	if message != "" {
		return message, true
	}
	return fmt.Sprintf("Skill %q activated.", name), true
}

// getGitDiff returns the combined staged and unstaged diff.
func (c *Controller) getGitDiff() (*diffsignal.Diff, error) {
	staged, err := c.getGitDiffStaged()
	if err != nil {
		return nil, err
	}
	unstaged, err := gitdiff.Capture(context.Background(), c.workDir, "diff", "--no-ext-diff", "--no-textconv", "--no-color")
	if err != nil {
		return nil, err
	}
	staged.Files = append(staged.Files, unstaged.Files...)
	return staged, nil
}

// getGitDiffStaged returns only staged changes.
func (c *Controller) getGitDiffStaged() (*diffsignal.Diff, error) {
	return gitdiff.Capture(context.Background(), c.workDir, "diff", "--cached", "--no-ext-diff", "--no-textconv", "--no-color")
}

// getRecentCommits returns recent commit messages for style reference.
func (c *Controller) getRecentCommits(n int) string {
	cmd := exec.Command("git", "log", fmt.Sprintf("-%d", n), "--oneline")
	cmd.Dir = c.workDir
	output, err := cmd.Output()
	if err != nil {
		return "(no commits yet)"
	}
	return string(output)
}
