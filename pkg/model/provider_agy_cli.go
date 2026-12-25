package model

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/telemetry"
)

const (
	agyProviderID         = "agy"
	defaultAgyCommand     = "agy"
	defaultAgyModelID     = "agy/default"
	defaultAgyCatalogTTL  = 5 * time.Minute
	defaultAgyCatalogWait = 5 * time.Second
	maxAgyStdoutBytes     = 16 * 1024 * 1024
	maxAgyStderrBytes     = 64 * 1024
	maxAgyDiagnosticBytes = 8 * 1024
)

// AgyCLICommand describes one Google Antigravity CLI invocation.
type AgyCLICommand struct {
	Name  string
	Args  []string
	Stdin string
	Dir   string
	Env   []string
	// OnStdoutLine receives complete NDJSON records while agy is running.
	OnStdoutLine func([]byte)
}

// AgyCLICommandResult captures Google Antigravity CLI output.
type AgyCLICommandResult struct {
	Stdout []byte
	Stderr []byte
}

// AgyCLICommandRunner executes a Google Antigravity CLI command.
type AgyCLICommandRunner func(ctx context.Context, cmd AgyCLICommand) (AgyCLICommandResult, error)

// AgyCLIProvider adapts Google Antigravity CLI (`agy`) to Buckley's chat provider interface.
type AgyCLIProvider struct {
	mu               sync.RWMutex
	command          string
	mode             string
	agySandbox       bool
	configuredModels []string
	sandbox          config.SandboxConfig
	approval         config.ApprovalConfig
	runner           AgyCLICommandRunner
	reviewWorkspace  codexReviewWorkspacePreparer
	reviewVerifier   codexReviewWorkspaceVerifier
	catalogTTL       time.Duration
	now              func() time.Time
	cachedCatalog    []ModelInfo
	cachedCatalogAt  time.Time
	sessionThreads   map[string]string
	threadStore      ProviderThreadStore
	telemetry        *telemetry.Hub
}

// NewAgyCLIProvider builds an Antigravity CLI-backed chat provider.
func NewAgyCLIProvider(cfg config.AgyConfig, sandboxCfg config.SandboxConfig, approvalCfg config.ApprovalConfig) *AgyCLIProvider {
	command := strings.TrimSpace(cfg.Command)
	if command == "" {
		command = defaultAgyCommand
	}
	return &AgyCLIProvider{
		command:          command,
		mode:             normalizeAgyMode(cfg.Mode),
		agySandbox:       cfg.Sandbox,
		configuredModels: append([]string(nil), cfg.Models...),
		sandbox:          sandboxCfg,
		approval:         approvalCfg,
		runner:           runAgyCLICommand,
		reviewWorkspace:  prepareCodexReviewWorkspace,
		reviewVerifier:   verifyCodexReviewWorkspace,
		catalogTTL:       defaultAgyCatalogTTL,
		now:              time.Now,
		sessionThreads:   make(map[string]string),
	}
}

// SetTelemetry enables live Agy telemetry wiring.
func (p *AgyCLIProvider) SetTelemetry(hub *telemetry.Hub) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.telemetry = hub
	p.mu.Unlock()
}

// SetProviderThreadStore enables durable Buckley-session to Agy-conversation mapping.
func (p *AgyCLIProvider) SetProviderThreadStore(store ProviderThreadStore) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.threadStore = store
	p.mu.Unlock()
}

// ID returns provider identifier.
func (p *AgyCLIProvider) ID() string {
	return agyProviderID
}

// FetchCatalog discovers models from `agy models` (cached with short TTL) and
// falls back to a built-in catalog when the CLI is unavailable.
func (p *AgyCLIProvider) FetchCatalog() (*ModelCatalog, error) {
	if p == nil {
		return &ModelCatalog{Data: agyFallbackCatalog(nil)}, nil
	}

	nowFn := p.now
	if nowFn == nil {
		nowFn = time.Now
	}
	ttl := p.catalogTTL
	if ttl <= 0 {
		ttl = defaultAgyCatalogTTL
	}

	p.mu.RLock()
	if len(p.cachedCatalog) > 0 && nowFn().Sub(p.cachedCatalogAt) < ttl {
		cached := append([]ModelInfo(nil), p.cachedCatalog...)
		p.mu.RUnlock()
		return &ModelCatalog{Data: cached}, nil
	}
	runner := p.runner
	command := p.command
	configured := append([]string(nil), p.configuredModels...)
	p.mu.RUnlock()

	var models []ModelInfo
	if runner != nil {
		ctx, cancel := context.WithTimeout(context.Background(), defaultAgyCatalogWait)
		res, err := runner(ctx, AgyCLICommand{
			Name: command,
			Args: []string{"models"},
		})
		cancel()
		if err == nil {
			discovered := parseAgyModelsOutput(res.Stdout)
			if len(discovered) > 0 {
				models = mergeAgyCatalogModels(discovered, configured)
			}
		}
	}
	if len(models) == 0 {
		models = agyFallbackCatalog(configured)
	}

	p.mu.Lock()
	p.cachedCatalog = append([]ModelInfo(nil), models...)
	p.cachedCatalogAt = nowFn()
	p.mu.Unlock()

	return &ModelCatalog{Data: models}, nil
}

// GetModelInfo returns metadata for an Agy CLI model identifier.
func (p *AgyCLIProvider) GetModelInfo(modelID string) (*ModelInfo, error) {
	catalog, _ := p.FetchCatalog()
	for _, info := range catalog.Data {
		for _, candidate := range []string{modelID, agyModelID(modelID)} {
			if info.ID == candidate {
				return &info, nil
			}
		}
	}
	return nil, fmt.Errorf("agy model not found: %s", modelID)
}

// ChatCompletion runs a non-streaming Antigravity CLI chat turn.
func (p *AgyCLIProvider) ChatCompletion(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	if p == nil {
		return nil, fmt.Errorf("agy provider is nil")
	}
	turn, err := p.executeTurn(ctx, req, nil)
	if err != nil {
		return nil, err
	}
	return turn.response, nil
}

// ChatCompletionStream runs `agy --output-format stream-json` and emits
// `text_delta` chunks in real time as they arrive.
func (p *AgyCLIProvider) ChatCompletionStream(ctx context.Context, req ChatRequest) (<-chan StreamChunk, <-chan error) {
	chunkChan := make(chan StreamChunk, 16)
	errChan := make(chan error, 1)
	go func() {
		defer close(chunkChan)
		defer close(errChan)

		if p == nil {
			errChan <- fmt.Errorf("agy provider is nil")
			return
		}

		sendChunk := func(chunk StreamChunk) bool {
			select {
			case chunkChan <- chunk:
				return true
			case <-ctx.Done():
				return false
			}
		}

		turn, err := p.executeTurn(ctx, req, sendChunk)
		if err != nil {
			errChan <- err
			return
		}
		if turn.response == nil || len(turn.response.Choices) == 0 {
			errChan <- fmt.Errorf("agy: empty response choices")
			return
		}

		finish := turn.response.Choices[0].FinishReason
		finalDelta := MessageDelta{}
		if !turn.streamedAnyText {
			finalDelta.Role = "assistant"
			finalDelta.Content = messageContentToText(turn.response.Choices[0].Message.Content)
		}
		usageCopy := turn.response.Usage
		sendChunk(StreamChunk{
			ID:    turn.response.ID,
			Model: turn.response.Model,
			Choices: []StreamChoice{
				{
					Index:        0,
					Delta:        finalDelta,
					FinishReason: &finish,
				},
			},
			Usage: &usageCopy,
		})
	}()
	return chunkChan, errChan
}

type agyTurnResult struct {
	response        *ChatResponse
	streamedAnyText bool
}

type agyStreamEvent struct {
	Event          string          `json:"event"`
	ConversationID string          `json:"conversation_id"`
	Init           *agyInitPayload `json:"init,omitempty"`
	StepUpdate     *agyStepUpdate  `json:"step_update,omitempty"`
	Result         *agyResultEvent `json:"result,omitempty"`
	Error          json.RawMessage `json:"error,omitempty"`
	Message        string          `json:"message,omitempty"`
}

type agyInitPayload struct {
	Model          string   `json:"model"`
	Cwd            string   `json:"cwd"`
	Tools          []string `json:"tools"`
	PermissionMode string   `json:"permission_mode"`
}

type agyUsagePayload struct {
	InputTokens     int `json:"input_tokens"`
	OutputTokens    int `json:"output_tokens"`
	ThinkingTokens  int `json:"thinking_tokens"`
	CacheReadTokens int `json:"cache_read_tokens"`
	TotalTokens     int `json:"total_tokens"`
}

type agyStepUpdate struct {
	ConversationID  string           `json:"conversation_id"`
	StepIndex       int              `json:"step_index"`
	State           string           `json:"state"`
	StepType        string           `json:"step_type"`
	TextDelta       string           `json:"text_delta"`
	DurationSeconds float64          `json:"duration_seconds"`
	Usage           *agyUsagePayload `json:"usage,omitempty"`
}

type agyDeniedAction struct {
	Action      string `json:"action"`
	DisplayName string `json:"display_name"`
}

type agyResultEvent struct {
	ConversationID   string            `json:"conversation_id"`
	Status           string            `json:"status"`
	Response         string            `json:"response"`
	DurationSeconds  float64           `json:"duration_seconds"`
	NumTurns         int               `json:"num_turns"`
	StructuredOutput json.RawMessage   `json:"structured_output,omitempty"`
	Usage            *agyUsagePayload  `json:"usage,omitempty"`
	DeniedActions    []agyDeniedAction `json:"denied_actions,omitempty"`
	Error            json.RawMessage   `json:"error,omitempty"`
	Message          string            `json:"message,omitempty"`
}

type agyTurnState struct {
	sawCallbackLine  bool
	sawEvent         bool
	conversationID   string
	resultStatus     string
	resultResponse   string
	resultError      string
	deniedActions    []agyDeniedAction
	structuredOutput json.RawMessage
	deltaText        strings.Builder
	streamedAnyText  bool
	streamAborted    bool
	hasUsage         bool
	usage            Usage
}

func (s *agyTurnState) isFailedStatus() bool {
	status := strings.ToUpper(strings.TrimSpace(s.resultStatus))
	return status != "" && status != "SUCCESS"
}

func (s *agyTurnState) consumeLine(line []byte, fallbackID, responseModel string, durableChat bool, sessionID string, onThread func(string), emitChunk func(StreamChunk) bool) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return
	}
	var event agyStreamEvent
	if err := json.Unmarshal(trimmed, &event); err != nil {
		return
	}
	if event.Event == "" && event.Init == nil && event.StepUpdate == nil && event.Result == nil {
		return
	}
	s.sawEvent = true

	if id := strings.TrimSpace(event.ConversationID); id != "" {
		s.conversationID = id
		if durableChat && onThread != nil {
			onThread(id)
		}
	}
	if msg := extractAgyErrorText(event.Error, event.Message); msg != "" {
		s.resultError = msg
	}

	switch event.Event {
	case "step_update":
		if event.StepUpdate == nil {
			return
		}
		if id := strings.TrimSpace(event.StepUpdate.ConversationID); id != "" {
			s.conversationID = id
			if durableChat && onThread != nil {
				onThread(id)
			}
		}
		if event.StepUpdate.Usage != nil {
			s.usage = agyUsageToModelUsage(event.StepUpdate.Usage)
			s.hasUsage = true
		}
		if event.StepUpdate.TextDelta != "" {
			delta := event.StepUpdate.TextDelta
			s.deltaText.WriteString(delta)
			if emitChunk != nil && !s.streamAborted {
				chunk := StreamChunk{
					ID:    defaultIfBlank(s.conversationID, fallbackID),
					Model: responseModel,
					Choices: []StreamChoice{
						{
							Index: 0,
							Delta: MessageDelta{
								Role:    "assistant",
								Content: delta,
							},
						},
					},
				}
				if !emitChunk(chunk) {
					s.streamAborted = true
				} else {
					s.streamedAnyText = true
				}
			}
		}
	case "result":
		if event.Result == nil {
			return
		}
		if id := strings.TrimSpace(event.Result.ConversationID); id != "" {
			s.conversationID = id
			if durableChat && onThread != nil {
				onThread(id)
			}
		}
		if status := strings.TrimSpace(event.Result.Status); status != "" {
			s.resultStatus = status
		}
		if event.Result.Response != "" {
			s.resultResponse = event.Result.Response
		}
		if len(event.Result.DeniedActions) > 0 {
			s.deniedActions = append(s.deniedActions[:0:0], event.Result.DeniedActions...)
		}
		if len(event.Result.StructuredOutput) > 0 {
			s.structuredOutput = append(json.RawMessage(nil), event.Result.StructuredOutput...)
		}
		if event.Result.Usage != nil {
			s.usage = agyUsageToModelUsage(event.Result.Usage)
			s.hasUsage = true
		}
		if msg := extractAgyErrorText(event.Result.Error, event.Result.Message); msg != "" {
			s.resultError = msg
		}
	}
}

func (p *AgyCLIProvider) executeTurn(ctx context.Context, req ChatRequest, emitChunk func(StreamChunk) bool) (*agyTurnResult, error) {
	if p.runner == nil {
		return nil, fmt.Errorf("agy CLI runner is unavailable")
	}

	execDir, _ := os.Getwd()
	reviewWorkingDirectory := ""
	if req.ReviewSnapshot != nil {
		if p.reviewWorkspace == nil {
			return nil, fmt.Errorf("agy review snapshot materializer is unavailable")
		}
		isolatedDir, cleanup, prepErr := p.reviewWorkspace(ctx, req.ReviewSnapshot)
		if cleanup != nil {
			defer cleanup()
		}
		if prepErr != nil {
			return nil, fmt.Errorf("reproduce agy review snapshot %s: %w", req.ReviewSnapshot.ID(), prepErr)
		}
		if strings.TrimSpace(isolatedDir) == "" {
			return nil, fmt.Errorf("reproduce agy review snapshot %s: empty workspace", req.ReviewSnapshot.ID())
		}
		workspaceRoot, rootErr := ReviewWorkspaceRepositoryRoot(ctx, isolatedDir)
		if rootErr != nil {
			return nil, fmt.Errorf("resolve agy review workspace root: %w", rootErr)
		}
		reviewWorkingDirectory = isolatedDir
		execDir = workspaceRoot
	}
	durableChat := strings.TrimSpace(req.SessionID) != "" && req.ReviewSnapshot == nil
	threadID := ""
	if durableChat {
		threadID = p.threadForSession(req.SessionID)
	}

	fallbackID := fmt.Sprintf("agy-%d", time.Now().UnixNano())
	responseModel := agyModelID(req.Model)
	onThread := func(convID string) {
		p.setSessionThread(req.SessionID, convID)
	}

	runOnce := func(resumeThread, extraInstruction string) (AgyCLICommandResult, *agyTurnState, error) {
		var prompt string
		if resumeThread == "" {
			prompt = buildAgyChatPrompt(req.Messages)
		} else {
			prompt = buildAgyResumePrompt(req.Messages)
		}
		if req.ReviewSnapshot != nil {
			prompt = rewriteCodexReviewPromptRoot(prompt, req.ReviewSnapshot.RepositoryRoot(), execDir, reviewWorkingDirectory)
		}
		if requestRequiresReadOnly(req) {
			prompt += agyReadOnlyPromptConstraint
		}
		if extraInstruction != "" {
			prompt += extraInstruction
		}
		args, stdin := p.buildExecArgsWithStdin(req, prompt, resumeThread, execDir)
		state := &agyTurnState{}
		res, err := p.runner(ctx, AgyCLICommand{
			Name:  p.command,
			Args:  args,
			Stdin: stdin,
			Dir:   execDir,
			OnStdoutLine: func(line []byte) {
				state.sawCallbackLine = true
				state.consumeLine(line, fallbackID, responseModel, durableChat, req.SessionID, onThread, emitChunk)
			},
		})
		if !state.sawCallbackLine && len(res.Stdout) > 0 {
			scanner := bufio.NewScanner(bytes.NewReader(res.Stdout))
			scanner.Buffer(make([]byte, 64*1024), maxAgyStdoutBytes)
			for scanner.Scan() {
				state.consumeLine(scanner.Bytes(), fallbackID, responseModel, durableChat, req.SessionID, onThread, emitChunk)
			}
		}
		return res, state, err
	}

	result, state, err := runOnce(threadID, "")
	if (err != nil || state.isFailedStatus()) && threadID != "" && !state.streamedAnyText && agyResumeUnavailable(result, state) {
		p.clearSessionThread(req.SessionID, threadID)
		threadID = ""
		result, state, err = runOnce("", "")
	}
	if err == nil && !state.isFailedStatus() && requestRequiresReadOnly(req) && selectAgyContent(req, state, result.Stdout) == "" && !state.streamedAnyText && agyDeniedError(state, result) != nil {
		result, state, err = runOnce("", agyReadOnlyNoShellRetryInstruction)
	}
	if state.streamAborted && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, formatAgyCLIError(err, result, state)
	}
	if state.isFailedStatus() {
		return nil, formatAgyStatusError(state, result)
	}
	if req.ReviewSnapshot != nil {
		if p.reviewVerifier == nil {
			return nil, fmt.Errorf("agy review snapshot verifier is unavailable")
		}
		verifyCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := p.reviewVerifier(verifyCtx, execDir, req.ReviewSnapshot); err != nil {
			return nil, fmt.Errorf("agy review changed the captured source snapshot: %w", err)
		}
	}

	finalThreadID := defaultIfBlank(state.conversationID, threadID)
	if durableChat && finalThreadID != "" {
		p.setSessionThread(req.SessionID, finalThreadID)
	}

	content := selectAgyContent(req, state, result.Stdout)
	if content == "" && !state.streamedAnyText {
		if err := agyDeniedError(state, result); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("agy CLI returned an empty response")
	}

	usage := state.usage
	usagePresent := state.hasUsage
	if !usagePresent {
		usage = estimateAgyUsage(req.Messages, content)
	}

	return &agyTurnResult{
		response: &ChatResponse{
			ID:           defaultIfBlank(finalThreadID, fallbackID),
			Model:        responseModel,
			Usage:        usage,
			UsagePresent: usagePresent,
			Choices: []Choice{
				{
					Index: 0,
					Message: Message{
						Role:    "assistant",
						Content: content,
					},
					FinishReason: "stop",
				},
			},
		},
		streamedAnyText: state.streamedAnyText,
	}, nil
}

func (p *AgyCLIProvider) buildExecArgsWithStdin(req ChatRequest, prompt, resumeThread, execDir string) ([]string, string) {
	workDir := strings.TrimSpace(execDir)
	if workDir == "" {
		workDir, _ = os.Getwd()
	}
	stdin := ""
	var args []string
	if len(prompt) >= 32*1024 {
		if encoded, encErr := json.Marshal(map[string]any{"event": "user", "message": map[string]any{"content": prompt}}); encErr == nil {
			stdin = string(encoded) + "\n"
		}
		args = []string{"--input-format", "stream-json", "--output-format", "stream-json"}
	} else {
		args = []string{"--print", prompt, "--output-format", "stream-json"}
	}
	modelArg := agyCLIModelArg(req.Model)
	if modelArg != "" {
		args = append(args, "--model", modelArg)
	}
	args = append(args, agyEffortArgs(modelArg, req.Reasoning)...)

	readOnly := requestRequiresReadOnly(req)
	mode := p.resolveMode(readOnly)
	if mode != "" {
		// agy ignores --mode while slash command expansion is disabled, so
		// the mode is only real when --disable-slash-commands is left off. That
		// is safe because buildAgyChatPrompt always starts with a fixed
		// "Continue this Buckley chat..." line, so the prompt never begins
		// with "/".
		args = append(args, "--mode", mode)
	} else {
		args = append(args, "--disable-slash-commands")
	}
	// Plan mode is read-only no matter what chose it (request metadata,
	// BUCKLEY_AGY_MODE/agy.mode, or a read-only sandbox mode), and headless plan
	// runs auto-deny reads without a grant.
	if readOnly || strings.EqualFold(mode, "plan") {
		var readRoots []string
		if req.ReviewSnapshot == nil {
			readRoots = splitAgyReadRoots(req.Metadata[RequestMetadataReadRoots])
		}
		args = append(args, "--settings", agyReadOnlySettings(workDir, readRoots))
	}
	if p.agySandbox {
		args = append(args, "--sandbox")
	}
	if !readOnly && strings.EqualFold(strings.TrimSpace(p.approval.Mode), "yolo") {
		args = append(args, "--dangerously-skip-permissions")
	}
	if resumeThread = strings.TrimSpace(resumeThread); resumeThread != "" {
		args = append(args, "--conversation", resumeThread)
	}
	if schema := agyJSONSchemaArg(req.ResponseFormat); schema != "" {
		args = append(args, "--json-schema", schema)
	}
	return args, stdin
}

func (p *AgyCLIProvider) resolveMode(readOnly bool) string {
	if readOnly {
		return "plan"
	}
	if p.mode != "" {
		return p.mode
	}
	switch strings.ToLower(strings.TrimSpace(p.sandbox.Mode)) {
	case "readonly", "read-only", "strict":
		return "plan"
	default:
		return ""
	}
}

func (p *AgyCLIProvider) threadForSession(sessionID string) string {
	if p == nil {
		return ""
	}
	sessionID = strings.TrimSpace(sessionID)
	p.mu.RLock()
	threadID := p.sessionThreads[sessionID]
	store := p.threadStore
	p.mu.RUnlock()
	if threadID != "" || sessionID == "" || store == nil {
		return threadID
	}
	stored, err := store.LoadProviderThread(sessionID, agyProviderID)
	if err != nil || strings.TrimSpace(stored) == "" {
		return ""
	}
	p.mu.Lock()
	p.sessionThreads[sessionID] = strings.TrimSpace(stored)
	threadID = p.sessionThreads[sessionID]
	p.mu.Unlock()
	return threadID
}

func (p *AgyCLIProvider) setSessionThread(sessionID, threadID string) {
	if p == nil {
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	threadID = strings.TrimSpace(threadID)
	if sessionID == "" || threadID == "" {
		return
	}
	p.mu.Lock()
	p.sessionThreads[sessionID] = threadID
	store := p.threadStore
	p.mu.Unlock()
	if store != nil {
		_ = store.SaveProviderThread(sessionID, agyProviderID, threadID)
	}
}

func (p *AgyCLIProvider) clearSessionThread(sessionID, threadID string) {
	if p == nil {
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	p.mu.Lock()
	if p.sessionThreads[sessionID] == strings.TrimSpace(threadID) {
		delete(p.sessionThreads, sessionID)
	}
	store := p.threadStore
	p.mu.Unlock()
	if store != nil {
		_ = store.DeleteProviderThread(sessionID, agyProviderID)
	}
}

func agyUsageToModelUsage(u *agyUsagePayload) Usage {
	if u == nil {
		return Usage{}
	}
	total := u.TotalTokens
	if total == 0 {
		total = u.InputTokens + u.OutputTokens
	}
	usage := Usage{
		PromptTokens:     u.InputTokens,
		CompletionTokens: u.OutputTokens,
		TotalTokens:      total,
	}
	if u.CacheReadTokens > 0 {
		usage.PromptTokensDetails = &PromptTokensDetails{
			CachedTokens: u.CacheReadTokens,
		}
	}
	if u.ThinkingTokens > 0 {
		usage.CompletionTokenDetails = &CompletionTokenDetails{
			ReasoningTokens: u.ThinkingTokens,
		}
	}
	return usage
}

func selectAgyContent(req ChatRequest, state *agyTurnState, stdout []byte) string {
	if len(req.ResponseFormat) > 0 && hasValidAgyStructuredOutput(state.structuredOutput) {
		return strings.TrimSpace(string(state.structuredOutput))
	}
	if text := strings.TrimSpace(state.resultResponse); text != "" {
		return text
	}
	if text := strings.TrimSpace(state.deltaText.String()); text != "" {
		return text
	}
	if hasValidAgyStructuredOutput(state.structuredOutput) {
		return strings.TrimSpace(string(state.structuredOutput))
	}
	if !state.sawEvent {
		return strings.TrimSpace(string(stdout))
	}
	return ""
}

func hasValidAgyStructuredOutput(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) && json.Valid(trimmed)
}

func parseAgyModelsOutput(stdout []byte) []ModelInfo {
	var models []ModelInfo
	seen := make(map[string]struct{})
	scanner := bufio.NewScanner(bytes.NewReader(stdout))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 2)
		if len(parts) != 2 {
			continue
		}
		rawID := strings.TrimSpace(parts[0])
		if rawID == "" || strings.ContainsAny(rawID, " \t") {
			continue
		}
		displayName := strings.TrimSpace(parts[1])
		if displayName == "" {
			displayName = rawID
		}
		fullID := agyModelID(rawID)
		if _, exists := seen[fullID]; exists {
			continue
		}
		seen[fullID] = struct{}{}
		models = append(models, newAgyModelInfo(fullID, displayName))
	}
	return models
}

func mergeAgyCatalogModels(discovered []ModelInfo, configured []string) []ModelInfo {
	seen := make(map[string]struct{}, len(discovered)+len(configured)+1)
	out := make([]ModelInfo, 0, len(discovered)+len(configured)+1)

	add := func(info ModelInfo) {
		if info.ID == "" {
			return
		}
		if _, exists := seen[info.ID]; exists {
			return
		}
		seen[info.ID] = struct{}{}
		out = append(out, info)
	}

	add(newAgyModelInfo(defaultAgyModelID, "Default"))
	for _, info := range discovered {
		add(info)
	}
	for _, modelID := range configured {
		modelID = agyModelID(modelID)
		if modelID == "" {
			continue
		}
		add(newAgyModelInfo(modelID, strings.TrimPrefix(modelID, "agy/")))
	}
	return out
}

func agyFallbackCatalog(configured []string) []ModelInfo {
	defaults := []ModelInfo{
		newAgyModelInfo("agy/default", "Default"),
		newAgyModelInfo("agy/gemini-helium-high", "Gemini Helium (High)"),
		newAgyModelInfo("agy/gemini-helium-medium", "Gemini Helium (Medium)"),
		newAgyModelInfo("agy/gemini-helium-xhigh", "Gemini Helium (Extra High)"),
		newAgyModelInfo("agy/gemini-4-neon-high", "Gemini 4 Neon (High)"),
		newAgyModelInfo("agy/gemini-4-neon-xhigh", "Gemini 4 Neon (Extra High)"),
		newAgyModelInfo("agy/gemini-4-carbon-high", "Gemini 4 Carbon (High)"),
		newAgyModelInfo("agy/gemini-4-hydrogen-high", "Gemini 4 Hydrogen (High)"),
		newAgyModelInfo("agy/claude-opus-5-5-high", "Claude Opus 5.5 (High)"),
		newAgyModelInfo("agy/claude-sonnet-5-5-high", "Claude Sonnet 5.5 (High)"),
	}
	return mergeAgyCatalogModels(defaults, configured)
}

func newAgyModelInfo(id, name string) ModelInfo {
	return ModelInfo{
		ID:            id,
		Name:          name,
		ContextLength: 200000,
		Architecture:  Architecture{Modality: "text"},
		Pricing:       ModelPricing{Prompt: 0, Completion: 0},
		PricingKnown:  true,
		SupportedParameters: []string{
			"reasoning",
		},
	}
}

func catalogModelWithoutReasoningSuffix(modelID string) string {
	modelID, _ = config.SplitReasoningSuffix(strings.TrimSpace(modelID))
	if idx := strings.LastIndexAny(modelID, ":@#"); idx > 0 {
		suffix := strings.ToLower(strings.TrimSpace(modelID[idx+1:]))
		if suffix != "" && !strings.ContainsAny(suffix, "/. \t") {
			return strings.TrimSpace(modelID[:idx])
		}
	}
	return modelID
}

func agyModelsFromConfig(models config.ModelConfig, extra ...string) []string {
	candidates := []string{
		models.Planning,
		models.Execution,
		models.Review,
		models.Utility.Commit,
		models.Utility.PR,
		models.Utility.Compaction,
		models.Utility.TodoPlan,
	}
	candidates = append(candidates, extra...)
	out := make([]string, 0, len(candidates))
	for _, modelID := range candidates {
		modelID = catalogModelWithoutReasoningSuffix(modelID)
		switch {
		case strings.HasPrefix(modelID, "agy/"):
			out = append(out, modelID)
		case models.DefaultProvider == agyProviderID && modelID != "" && !strings.Contains(modelID, "/"):
			out = append(out, agyModelID(modelID))
		}
	}
	return out
}

func agyModelID(modelID string) string {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return defaultAgyModelID
	}
	if strings.HasPrefix(modelID, "agy/") {
		return modelID
	}
	return "agy/" + modelID
}

func agyCLIModelArg(modelID string) string {
	modelID = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(modelID), "agy/"))
	switch strings.ToLower(modelID) {
	case "", "default", "auto":
		return ""
	default:
		return modelID
	}
}

func normalizeAgyMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "accept-edits", "auto", "plan":
		return strings.ToLower(strings.TrimSpace(mode))
	default:
		return ""
	}
}

const (
	agyReadOnlyPromptConstraint        = "\n\nHeadless read-only constraint: ONLY read_file and the shell commands ls, rg, grep, git grep, and git ls-files are permitted. Any other shell command (such as git diff, git show, git status, git log, go test, or node) is auto-denied and aborts this turn. Answer using only the supplied diff/prompt and those permitted read tools."
	agyReadOnlyNoShellRetryInstruction = "\n\nIMPORTANT: Your previous attempt was aborted because headless mode auto-denied a shell command. Answer the request directly from the supplied diff/prompt right now without calling any shell command at all."
)

func agyModelHasEmbeddedEffort(modelArg string) bool {
	lower := strings.ToLower(strings.TrimSpace(modelArg))
	for _, suffix := range []string{"-low", "-medium", "-high", "-xhigh", "-max"} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}

func agyEffortArgs(modelArg string, reasoning *ReasoningConfig) []string {
	if agyModelHasEmbeddedEffort(modelArg) {
		return nil
	}
	if reasoning == nil {
		return nil
	}
	if reasoning.Enabled != nil && !*reasoning.Enabled {
		return nil
	}
	switch effort := strings.ToLower(strings.TrimSpace(reasoning.Effort)); effort {
	case "", "auto", "off", "none":
		return nil
	case "minimal":
		return []string{"--effort", "low"}
	case "low", "medium", "high", "xhigh", "max":
		return []string{"--effort", effort}
	default:
		return nil
	}
}

func agyJSONSchemaArg(responseFormat map[string]any) string {
	if len(responseFormat) == 0 {
		return ""
	}
	formatType, _ := responseFormat["type"].(string)
	switch strings.ToLower(strings.TrimSpace(formatType)) {
	case "json_schema":
		if rawSchema, ok := responseFormat["json_schema"]; ok && rawSchema != nil {
			switch v := rawSchema.(type) {
			case string:
				if trimmed := strings.TrimSpace(v); trimmed != "" {
					return trimmed
				}
			case map[string]any:
				target := any(v)
				if inner, hasInner := v["schema"]; hasInner && inner != nil {
					target = inner
				}
				if encoded, err := json.Marshal(target); err == nil {
					return string(encoded)
				}
			}
		}
		if inner, ok := responseFormat["schema"]; ok && inner != nil {
			if encoded, err := json.Marshal(inner); err == nil {
				return string(encoded)
			}
		}
	case "json_object":
		return `{"type":"object"}`
	}
	return ""
}

func agyResumeUnavailable(result AgyCLICommandResult, state *agyTurnState) bool {
	var parts []string
	if state != nil {
		parts = append(parts, state.resultError, state.resultResponse)
	}
	parts = append(parts, string(result.Stdout), string(result.Stderr))
	text := strings.ToLower(strings.Join(parts, "\n"))
	for _, marker := range []string{
		"conversation not found",
		"session not found",
		"thread not found",
		"invalid conversation",
		"unknown conversation",
		"no such conversation",
		"could not find conversation",
		"failed to resume",
	} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func extractAgyErrorText(rawError json.RawMessage, fallbackMessage string) string {
	if len(rawError) > 0 {
		var detail struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(rawError, &detail) == nil && strings.TrimSpace(detail.Message) != "" {
			return strings.TrimSpace(detail.Message)
		}
		var plain string
		if json.Unmarshal(rawError, &plain) == nil && strings.TrimSpace(plain) != "" {
			return strings.TrimSpace(plain)
		}
	}
	return strings.TrimSpace(fallbackMessage)
}

func formatAgyCLIError(err error, result AgyCLICommandResult, state *agyTurnState) error {
	stderr := boundedAgyDiagnostic(strings.TrimSpace(string(result.Stderr)))
	detail := ""
	if state != nil {
		detail = strings.TrimSpace(state.resultError)
		if detail == "" && state.isFailedStatus() {
			detail = strings.TrimSpace(state.resultResponse)
		}
	}
	if detail == "" {
		detail = strings.TrimSpace(string(result.Stdout))
	}
	detail = boundedAgyDiagnostic(detail)

	switch {
	case detail != "" && stderr != "":
		return fmt.Errorf("agy CLI failed: %w: %s\nagy CLI stderr: %s", err, detail, stderr)
	case detail != "":
		return fmt.Errorf("agy CLI failed: %w: %s", err, detail)
	case stderr != "":
		return fmt.Errorf("agy CLI failed: %w: %s", err, stderr)
	default:
		return fmt.Errorf("agy CLI failed: %w", err)
	}
}

func formatAgyStatusError(state *agyTurnState, result AgyCLICommandResult) error {
	status := strings.ToUpper(strings.TrimSpace(state.resultStatus))
	detail := strings.TrimSpace(state.resultError)
	if detail == "" {
		detail = strings.TrimSpace(state.resultResponse)
	}
	if detail == "" {
		detail = strings.TrimSpace(string(result.Stderr))
	}
	detail = boundedAgyDiagnostic(detail)
	if detail != "" {
		return fmt.Errorf("agy CLI returned status %s: %s", status, detail)
	}
	return fmt.Errorf("agy CLI returned status %s", status)
}

func estimateAgyUsage(messages []Message, output string) Usage {
	promptTokens := 0
	for _, msg := range messages {
		promptTokens += len(messageContentToText(msg.Content)) / 4
		for _, call := range msg.ToolCalls {
			promptTokens += len(call.Function.Name)/4 + len(call.Function.Arguments)/4 + 10
		}
	}
	completionTokens := len(output) / 4
	return Usage{
		PromptTokens:     promptTokens,
		CompletionTokens: completionTokens,
		TotalTokens:      promptTokens + completionTokens,
		Estimated:        true,
	}
}

func buildAgyChatPrompt(messages []Message) string {
	return buildCodexChatPrompt(messages)
}

func buildAgyResumePrompt(messages []Message) string {
	return buildCodexResumePrompt(messages)
}

func boundedAgyDiagnostic(text string) string {
	if len(text) <= maxAgyDiagnosticBytes {
		return text
	}
	const marker = "\n... diagnostic truncated ...\n"
	half := (maxAgyDiagnosticBytes - len(marker)) / 2
	return text[:half] + marker + text[len(text)-half:]
}

func runAgyCLICommand(ctx context.Context, cmd AgyCLICommand) (AgyCLICommandResult, error) {
	execCmd := exec.CommandContext(ctx, cmd.Name, cmd.Args...)
	if strings.TrimSpace(cmd.Dir) != "" {
		execCmd.Dir = cmd.Dir
	}
	if cmd.Stdin != "" {
		execCmd.Stdin = strings.NewReader(cmd.Stdin)
	}
	if cmd.Env != nil {
		execCmd.Env = append([]string(nil), cmd.Env...)
	}

	stdout := &codexLineWriter{all: codexCaptureBuffer{limit: maxAgyStdoutBytes}, onLine: cmd.OnStdoutLine}
	stderr := codexCaptureBuffer{limit: maxAgyStderrBytes}
	execCmd.Stdout = stdout
	execCmd.Stderr = &stderr

	err := execCmd.Run()
	stdout.Flush()
	if stdout.all.truncated || stdout.lineTruncated {
		captureErr := fmt.Errorf("agy stdout exceeded the %d-byte capture limit; response is incomplete", maxAgyStdoutBytes)
		err = errors.Join(err, captureErr)
	}
	stderrBytes := stderr.buf.Bytes()
	if stderr.truncated {
		stderrBytes = append(stderrBytes, []byte("\n[stderr truncated]")...)
	}
	return AgyCLICommandResult{
		Stdout: stdout.all.buf.Bytes(),
		Stderr: stderrBytes,
	}, err
}

const (
	agyMaxReadOnlyRgArgs    = 12
	agyMaxReadOnlyGitTokens = 14
)

// agyReadOnlyAllowRules lists the permissions.allow rules that let a headless
// read-only agy run read and search files. Headless agy has no separate
// list-directory or search tool, so read-only runs combine workspace/root
// read_file grants with narrow ls, rg, grep, git grep, and git ls-files
// command rules guarded by agyReadOnlyDenyRules (keeping writes, edits,
// git hooks/aliases/config overrides, rg --pre, and redirects denied).
// Reads are limited to workDir and the extra read roots.
func agyReadOnlyAllowRules(workDir string, readRoots []string) []string {
	var rules []string
	seen := map[string]struct{}{}
	add := func(root string) {
		root = strings.TrimSpace(root)
		if root == "" || !filepath.IsAbs(root) {
			return
		}
		root = filepath.Clean(root)
		if _, ok := seen[root]; ok {
			return
		}
		seen[root] = struct{}{}
		rules = append(rules, "read_file("+root+")", "read_file("+root+"/**)")
	}
	add(workDir)
	for _, root := range readRoots {
		add(root)
	}
	if len(rules) == 0 {
		return rules
	}
	rules = append(rules,
		"command(ls)",
		"command(rg)",
		"command(grep)",
		"command(git grep)",
		"command(git --no-pager grep)",
		"command(git ls-files)",
		"command(git --no-pager ls-files)",
	)
	return rules
}

// agyReadOnlyDenyRules lists the permissions.deny rules that guard the
// read-only command allows. It does not include write_file(*) because
// --mode plan writes its plan artifact outside the workspace.
func agyReadOnlyDenyRules() []string {
	const (
		rgBadFlag  = "(--pre|--pre=.*|--pre-glob|--pre-glob=.*|--search-zip|-[A-Za-z0-9]*z[A-Za-z0-9]*)"
		gitBadFlag = "(--open-files-in-pager|--open-files-in-pager=.*|--textconv|--ext-diff|--output|--output=.*|-[A-Za-z0-9]*O.*)"
	)
	rules := []string{
		"command(env)",
		"command(command)",
		"command(timeout)",
		"command(nohup)",
		"command(nice)",
		"command(xargs)",
		"command(regex:.*[><`$].*)",
		"command(regex:.*--(pre|pre-glob|search-zip|open-files-in-pager|textconv|ext-diff|exec-path|config-env|git-dir|work-tree|output)([=\\s].*|$))",
		"command(regex:git (-|-[^-].*|--|--([^n].*|n|n[^o].*|no|no[^-].*|no-|no-[^p].*|no-p|no-p[^a].*|no-pa|no-pa[^g].*|no-pag|no-pag[^e].*|no-page|no-page[^r].*|no-pager.+)))",
	}
	for k := 0; k < agyMaxReadOnlyRgArgs; k++ {
		rules = append(rules, "command(regex:rg"+strings.Repeat(" .*", k)+" "+rgBadFlag+")")
	}
	rules = append(rules, "command(regex:rg"+strings.Repeat(" .*", agyMaxReadOnlyRgArgs+1)+")")
	for k := 1; k <= agyMaxReadOnlyGitTokens-1; k++ {
		rules = append(rules, "command(regex:git"+strings.Repeat(" .*", k)+" "+gitBadFlag+")")
	}
	rules = append(rules, "command(regex:git"+strings.Repeat(" .*", agyMaxReadOnlyGitTokens+1)+")")
	return rules
}

// agyReadOnlySettings returns the inline --settings JSON for a read-only run.
// agy applies it to this session only and never saves it.
func agyReadOnlySettings(workDir string, readRoots []string) string {
	allow := agyReadOnlyAllowRules(workDir, readRoots)
	if allow == nil {
		allow = []string{}
	}
	deny := agyReadOnlyDenyRules()
	if deny == nil {
		deny = []string{}
	}
	data, _ := json.Marshal(map[string]any{"permissions": map[string]any{"allow": allow, "deny": deny}})
	return string(data)
}

func splitAgyReadRoots(value string) []string {
	var roots []string
	for _, root := range strings.Split(value, string(os.PathListSeparator)) {
		if root = strings.TrimSpace(root); root != "" {
			roots = append(roots, root)
		}
	}
	return roots
}

// agyDeniedError explains an empty result that came from auto-denied tools.
// It returns nil when agy reported no denial.
func agyDeniedError(state *agyTurnState, result AgyCLICommandResult) error {
	stderr := strings.TrimSpace(string(result.Stderr))
	hint := ""
	for _, line := range strings.Split(stderr, "\n") {
		if strings.Contains(line, "auto-denied") {
			hint = strings.TrimSpace(line)
			break
		}
	}
	var actions []string
	if state != nil {
		for _, denied := range state.deniedActions {
			name := strings.TrimSpace(denied.Action)
			if name == "" {
				name = strings.TrimSpace(denied.DisplayName)
			}
			if name != "" {
				actions = append(actions, name)
			}
		}
	}
	if len(actions) == 0 && hint == "" {
		return nil
	}
	msg := "agy CLI returned an empty response because headless mode auto-denied tool permissions"
	if len(actions) > 0 {
		msg += ": " + strings.Join(actions, ", ")
	}
	if hint != "" {
		msg += "\nagy CLI stderr: " + boundedAgyDiagnostic(hint)
	}
	return errors.New(msg)
}
