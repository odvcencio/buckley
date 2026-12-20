package oneshot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/tools"
	"m31labs.dev/buckley/pkg/transparency"
)

const (
	CLIBackendCodex       = "codex"
	CLIBackendClaude      = "claude"
	CLIBackendAntigravity = "antigravity"
	CLIBackendAgy         = "agy"
)

// CLICommand describes one non-interactive agent CLI invocation.
type CLICommand struct {
	Name  string
	Args  []string
	Stdin string
	Dir   string
}

// CLICommandResult captures output from an agent CLI invocation.
type CLICommandResult struct {
	Stdout []byte
	Stderr []byte
}

// CLICommandRunner executes an agent CLI command.
type CLICommandRunner func(ctx context.Context, cmd CLICommand) (CLICommandResult, error)

// CLIInvokerConfig configures a CLI-backed one-shot invoker.
type CLIInvokerConfig struct {
	Backend         string
	Command         string
	Model           string
	ReasoningEffort string
	WorkDir         string

	ExtraArgs []string
	Runner    CLICommandRunner
	TempDir   string
}

// CLIInvoker adapts Codex CLI, Claude Code, and Antigravity CLI into Buckley's tool-shaped one-shot pipeline.
type CLIInvoker struct {
	backend   string
	command   string
	model     string
	reasoning string
	workDir   string
	extraArgs []string
	runner    CLICommandRunner
	tempDir   string
}

// NewCLIInvoker creates a CLI-backed invoker for supported external agent CLIs.
func NewCLIInvoker(cfg CLIInvokerConfig) (*CLIInvoker, error) {
	backend := NormalizeCLIBackend(cfg.Backend)
	switch backend {
	case CLIBackendCodex, CLIBackendClaude, CLIBackendAntigravity:
	default:
		return nil, fmt.Errorf("unsupported CLI backend %q", cfg.Backend)
	}

	command := strings.TrimSpace(cfg.Command)
	if command == "" {
		command = defaultCLICommand(backend)
	}

	runner := cfg.Runner
	if runner == nil {
		runner = runCLICommand
	}

	return &CLIInvoker{
		backend:   backend,
		command:   command,
		model:     strings.TrimSpace(cfg.Model),
		reasoning: normalizeCLIReasoningEffort(cfg.ReasoningEffort),
		workDir:   cfg.WorkDir,
		extraArgs: append([]string(nil), cfg.ExtraArgs...),
		runner:    runner,
		tempDir:   cfg.TempDir,
	}, nil
}

// NormalizeCLIBackend canonicalizes user-facing CLI backend names.
func NormalizeCLIBackend(value string) string {
	switch normalized := strings.ToLower(strings.TrimSpace(value)); normalized {
	case CLIBackendAgy, CLIBackendAntigravity:
		return CLIBackendAntigravity
	default:
		return normalized
	}
}

func defaultCLICommand(backend string) string {
	switch NormalizeCLIBackend(backend) {
	case CLIBackendAntigravity:
		return CLIBackendAgy
	default:
		return NormalizeCLIBackend(backend)
	}
}

// Invoke runs an external agent CLI and adapts its JSON output into a tool call.
func (inv *CLIInvoker) Invoke(ctx context.Context, systemPrompt, userPrompt string, tool tools.Definition, audit *transparency.ContextAudit) (*Result, *transparency.Trace, error) {
	if inv == nil {
		return nil, nil, fmt.Errorf("CLI invoker is nil")
	}

	traceID := fmt.Sprintf("cli-%s-%d", inv.backend, time.Now().UnixNano())
	modelID := inv.model
	if modelID == "" {
		modelID = inv.backend + "-default"
	}
	builder := transparency.NewTraceBuilder(traceID, modelID, inv.backend+"-cli")
	builder.WithContext(audit)
	builder.WithRequest(&transparency.RequestTrace{
		Messages: []transparency.MessageTrace{
			{Role: "system", Content: truncateForTrace(systemPrompt, 500), ContentLength: len(systemPrompt)},
			{Role: "user", Content: truncateForTrace(userPrompt, 500), ContentLength: len(userPrompt)},
		},
		Tools: []string{tool.Name},
	})

	schemaJSON, err := marshalCLISchema(tool.Parameters)
	if err != nil {
		builder.WithError(err)
		return nil, builder.Build(), fmt.Errorf("marshal CLI schema: %w", err)
	}

	promptSchema := schemaJSON
	if inv.backend == CLIBackendCodex || inv.backend == CLIBackendAntigravity {
		promptSchema = nil
	}
	prompt := buildCLIPrompt(systemPrompt, userPrompt, tool, promptSchema)
	cmd, cleanup, err := inv.buildCommand(tool, prompt, schemaJSON)
	if err != nil {
		builder.WithError(err)
		return nil, builder.Build(), err
	}
	if cleanup != nil {
		defer cleanup()
	}

	output, err := inv.runner(ctx, cmd)
	if err != nil {
		wrapped := formatCLIError(inv.backend, cmd.Name, err, output)
		builder.WithError(wrapped)
		return nil, builder.Build(), wrapped
	}

	var (
		arguments     json.RawMessage
		reportedUsage *transparency.TokenUsage
	)
	if inv.backend == CLIBackendAntigravity {
		arguments, reportedUsage, err = parseAntigravityCLIOutput(output.Stdout)
	} else {
		arguments, err = parseCLIJSON(output.Stdout)
	}
	if err != nil {
		wrapped := fmt.Errorf("parse %s CLI JSON output: %w", inv.backend, err)
		builder.WithError(wrapped)
		builder.WithContent(strings.TrimSpace(string(output.Stdout)))
		return nil, builder.Build(), wrapped
	}

	toolCall := tools.ToolCall{
		ID:        "cli-" + inv.backend,
		Name:      tool.Name,
		Arguments: arguments,
	}
	builder.WithToolCalls([]tools.ToolCall{toolCall})
	builder.WithContent(strings.TrimSpace(string(output.Stdout)))

	tokens := transparency.TokenUsage{
		Input:     estimateTokens(systemPrompt) + estimateTokens(userPrompt),
		Output:    estimateTokens(string(output.Stdout)),
		Estimated: true,
	}
	if reportedUsage != nil {
		tokens = *reportedUsage
	}
	builder.WithCostUnknown(true)
	trace := builder.Complete(tokens, 0)

	return &Result{ToolCall: &toolCall}, trace, nil
}

func (inv *CLIInvoker) buildCommand(tool tools.Definition, prompt string, schemaJSON []byte) (CLICommand, func(), error) {
	switch inv.backend {
	case CLIBackendCodex:
		return inv.buildCodexCommand(tool, prompt, schemaJSON)
	case CLIBackendClaude:
		return inv.buildClaudeCommand(prompt, schemaJSON)
	case CLIBackendAntigravity:
		return inv.buildAntigravityCommand(tool, prompt, schemaJSON)
	default:
		return CLICommand{}, nil, fmt.Errorf("unsupported CLI backend %q", inv.backend)
	}
}

func (inv *CLIInvoker) buildCodexCommand(tool tools.Definition, prompt string, schemaJSON []byte) (CLICommand, func(), error) {
	for _, arg := range inv.extraArgs {
		if arg == "--output-schema" || strings.HasPrefix(arg, "--output-schema=") {
			return CLICommand{}, nil, fmt.Errorf("codex extra argument %q conflicts with reserved --output-schema", arg)
		}
	}

	tmp, err := os.CreateTemp(inv.tempDir, "buckley-"+tool.Name+"-schema-*.json")
	if err != nil {
		return CLICommand{}, nil, fmt.Errorf("create Codex output schema: %w", err)
	}
	schemaPath := tmp.Name()
	cleanup := func() { _ = os.Remove(schemaPath) }
	if _, err := tmp.Write(schemaJSON); err != nil {
		_ = tmp.Close()
		cleanup()
		return CLICommand{}, nil, fmt.Errorf("write Codex output schema: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return CLICommand{}, nil, fmt.Errorf("close Codex output schema: %w", err)
	}

	args := []string{"exec", "--output-schema", schemaPath}
	if inv.model != "" {
		args = append(args, "--model", inv.model)
	}
	if inv.reasoning != "" {
		args = append(args, "-c", fmt.Sprintf("model_reasoning_effort=%q", inv.reasoning))
	}
	args = append(args, inv.extraArgs...)
	args = append(args, "-")

	return CLICommand{
		Name:  inv.command,
		Args:  args,
		Stdin: prompt,
		Dir:   inv.workDir,
	}, cleanup, nil
}

func normalizeCLIReasoningEffort(effort string) string {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "minimal", "low", "medium", "high", "xhigh", "max":
		return strings.ToLower(strings.TrimSpace(effort))
	default:
		return ""
	}
}

func (inv *CLIInvoker) buildClaudeCommand(prompt string, schemaJSON []byte) (CLICommand, func(), error) {
	if inv.reasoning != "" {
		slog.Debug("Claude one-shot backend ignores reasoning effort", "effort", inv.reasoning)
	}
	args := []string{
		"--print",
		"--input-format", "text",
		"--output-format", "json",
		"--json-schema", string(schemaJSON),
	}
	if inv.model != "" {
		args = append(args, "--model", inv.model)
	}
	args = append(args, inv.extraArgs...)

	return CLICommand{
		Name:  inv.command,
		Args:  args,
		Stdin: prompt,
		Dir:   inv.workDir,
	}, nil, nil
}

// buildAntigravityCommand invokes Antigravity CLI (`agy`) in headless
// stream-json mode over stdin/stdout so large commit/PR diffs avoid OS argv
// length limits and never appear in process command lines. Closing stdin after
// writing one `user` event tells `agy` to finish the single turn, emit a
// terminal `result` event containing `structured_output`, and exit 0.
func (inv *CLIInvoker) buildAntigravityCommand(tool tools.Definition, prompt string, schemaJSON []byte) (CLICommand, func(), error) {
	for _, arg := range inv.extraArgs {
		if flagName, reserved := antigravityReservedExtraArg(arg); reserved {
			return CLICommand{}, nil, fmt.Errorf("antigravity extra argument %q conflicts with reserved %s", arg, flagName)
		}
	}

	tmp, err := os.CreateTemp(inv.tempDir, "buckley-"+tool.Name+"-schema-*.json")
	if err != nil {
		return CLICommand{}, nil, fmt.Errorf("create Antigravity output schema: %w", err)
	}
	schemaPath := tmp.Name()
	cleanup := func() { _ = os.Remove(schemaPath) }
	if _, err := tmp.Write(schemaJSON); err != nil {
		_ = tmp.Close()
		cleanup()
		return CLICommand{}, nil, fmt.Errorf("write Antigravity output schema: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return CLICommand{}, nil, fmt.Errorf("close Antigravity output schema: %w", err)
	}

	stdin, err := encodeAntigravityStreamInput(prompt)
	if err != nil {
		cleanup()
		return CLICommand{}, nil, fmt.Errorf("encode Antigravity stream input: %w", err)
	}

	args := []string{
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--json-schema", schemaPath,
		"--disable-slash-commands",
	}
	if inv.model != "" {
		args = append(args, "--model", inv.model)
	}
	if effort := antigravityEffortArg(inv.reasoning); effort != "" {
		args = append(args, "--effort", effort)
	} else if inv.reasoning != "" {
		slog.Debug("Antigravity one-shot backend ignores unsupported reasoning effort", "effort", inv.reasoning)
	}
	args = append(args, inv.extraArgs...)

	return CLICommand{
		Name:  inv.command,
		Args:  args,
		Stdin: stdin,
		Dir:   inv.workDir,
	}, cleanup, nil
}

func antigravityReservedExtraArg(arg string) (string, bool) {
	for _, flagName := range []string{
		"--json-schema",
		"--input-format",
		"--output-format",
		"-p",
		"--print",
		"--prompt",
	} {
		if arg == flagName || strings.HasPrefix(arg, flagName+"=") {
			return flagName, true
		}
	}
	return "", false
}

func antigravityEffortArg(effort string) string {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "low", "medium", "high", "xhigh", "max":
		return strings.ToLower(strings.TrimSpace(effort))
	default:
		return ""
	}
}

func encodeAntigravityStreamInput(prompt string) (string, error) {
	type streamMessage struct {
		Content string `json:"content"`
	}
	type streamEvent struct {
		Event   string        `json:"event"`
		Message streamMessage `json:"message"`
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(streamEvent{
		Event:   "user",
		Message: streamMessage{Content: prompt},
	}); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func buildCLIPrompt(systemPrompt, userPrompt string, tool tools.Definition, schemaJSON []byte) string {
	var b strings.Builder
	if strings.TrimSpace(systemPrompt) != "" {
		b.WriteString(systemPrompt)
		b.WriteString("\n\n")
	}
	if strings.TrimSpace(userPrompt) != "" {
		b.WriteString(userPrompt)
		b.WriteString("\n\n")
	}
	if len(schemaJSON) > 0 {
		b.WriteString("Return only a JSON object matching the schema below. ")
	} else {
		b.WriteString("Return only a JSON object matching the structured output schema. ")
	}
	b.WriteString("The object is the argument payload for `")
	b.WriteString(tool.Name)
	b.WriteString("`; do not wrap it in a tool-call envelope, markdown fence, or explanatory text.")
	if len(schemaJSON) > 0 {
		b.WriteString("\n\nJSON schema:\n")
		b.Write(schemaJSON)
	}
	b.WriteString("\n")
	return b.String()
}

func marshalCLISchema(schema tools.Schema) ([]byte, error) {
	data, err := json.Marshal(schema)
	if err != nil {
		return nil, err
	}
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return nil, err
	}
	enforceClosedObjects(value)
	return json.MarshalIndent(value, "", "  ")
}

func enforceClosedObjects(value any) {
	obj, ok := value.(map[string]any)
	if !ok {
		return
	}

	if obj["type"] == "object" {
		obj["additionalProperties"] = false
		if props, ok := obj["properties"].(map[string]any); ok {
			required := requiredNameSet(obj["required"])
			names := make([]string, 0, len(props))
			for name, prop := range props {
				if !required[name] {
					allowNull(prop)
				}
				enforceClosedObjects(prop)
				names = append(names, name)
			}
			sort.Strings(names)
			obj["required"] = names
		}
	}

	if items, ok := obj["items"]; ok {
		enforceClosedObjects(items)
	}
}

func requiredNameSet(value any) map[string]bool {
	required := make(map[string]bool)
	names, ok := value.([]any)
	if !ok {
		return required
	}
	for _, name := range names {
		if text, ok := name.(string); ok {
			required[text] = true
		}
	}
	return required
}

func allowNull(value any) {
	obj, ok := value.(map[string]any)
	if !ok {
		return
	}

	switch typ := obj["type"].(type) {
	case string:
		if typ != "null" {
			obj["type"] = []any{typ, "null"}
		}
	case []any:
		if !containsSchemaValue(typ, "null") {
			obj["type"] = append(typ, "null")
		}
	}

	if enum, ok := obj["enum"].([]any); ok && !containsSchemaValue(enum, nil) {
		obj["enum"] = append(enum, nil)
	}
}

func containsSchemaValue(values []any, want any) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

const maxCLICommandOutputBytes = 8 << 20

type limitedCLIOutputBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedCLIOutputBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		b.truncated = b.truncated || len(p) > 0
		return len(p), nil
	}
	remaining := b.limit - b.buf.Len()
	if remaining <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if len(p) > remaining {
		b.truncated = true
		_, _ = b.buf.Write(p[:remaining])
		return len(p), nil
	}
	_, _ = b.buf.Write(p)
	return len(p), nil
}

func runCLICommand(ctx context.Context, req CLICommand) (CLICommandResult, error) {
	return runCLICommandWithLimit(ctx, req, maxCLICommandOutputBytes)
}

func runCLICommandWithLimit(ctx context.Context, req CLICommand, limit int) (CLICommandResult, error) {
	cmd := exec.CommandContext(ctx, req.Name, req.Args...)
	if req.Dir != "" {
		cmd.Dir = req.Dir
	}
	cmd.Stdin = strings.NewReader(req.Stdin)

	stdout := &limitedCLIOutputBuffer{limit: limit}
	stderr := &limitedCLIOutputBuffer{limit: limit}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	err := cmd.Run()
	res := CLICommandResult{
		Stdout: stdout.buf.Bytes(),
		Stderr: stderr.buf.Bytes(),
	}
	if err == nil && stdout.truncated {
		return res, fmt.Errorf("CLI command %q stdout exceeded %d-byte limit", req.Name, limit)
	}
	return res, err
}

func formatCLIError(backend, command string, err error, output CLICommandResult) error {
	if backend == CLIBackendAntigravity && (errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist)) {
		return fmt.Errorf(
			"%s CLI command %q not found on PATH: %w (install Antigravity CLI with `curl -fsSL https://antigravity.google/cli/install.sh | bash` or set BUCKLEY_AGY_COMMAND / BUCKLEY_ANTIGRAVITY_COMMAND)",
			backend, command, err,
		)
	}

	stderr := strings.TrimSpace(string(output.Stderr))
	stdout := strings.TrimSpace(string(output.Stdout))
	if backend == CLIBackendAntigravity {
		if detail := extractAntigravityErrorMessage(output.Stdout); detail != "" {
			if stderr != "" {
				return fmt.Errorf("%s CLI failed (%s): %w\nstderr:\n%s", backend, detail, err, stderr)
			}
			return fmt.Errorf("%s CLI failed (%s): %w", backend, detail, err)
		}
	}
	switch {
	case stderr != "" && stdout != "":
		return fmt.Errorf("%s CLI failed: %w\nstdout:\n%s\nstderr:\n%s", backend, err, stdout, stderr)
	case stderr != "":
		return fmt.Errorf("%s CLI failed: %w\nstderr:\n%s", backend, err, stderr)
	case stdout != "":
		return fmt.Errorf("%s CLI failed: %w\nstdout:\n%s", backend, err, stdout)
	default:
		return fmt.Errorf("%s CLI failed: %w", backend, err)
	}
}

type antigravityUsagePayload struct {
	InputTokens     int `json:"input_tokens"`
	OutputTokens    int `json:"output_tokens"`
	ThinkingTokens  int `json:"thinking_tokens"`
	CacheReadTokens int `json:"cache_read_tokens"`
	TotalTokens     int `json:"total_tokens"`
}

type antigravityResultEnvelope struct {
	ConversationID   string                   `json:"conversation_id"`
	Status           string                   `json:"status"`
	Response         string                   `json:"response"`
	Error            string                   `json:"error"`
	FinishedReason   string                   `json:"finished_reason"`
	StructuredOutput json.RawMessage          `json:"structured_output"`
	Usage            *antigravityUsagePayload `json:"usage"`
}

func parseAntigravityCLIOutput(stdout []byte) (json.RawMessage, *transparency.TokenUsage, error) {
	trimmed := bytes.TrimSpace(stdout)
	if len(trimmed) == 0 {
		return nil, nil, fmt.Errorf("empty output")
	}

	if resultRaw, sawStream, err := extractAntigravityStreamResult(trimmed); sawStream {
		if err != nil {
			return nil, nil, err
		}
		return unwrapAntigravityResultEnvelope(resultRaw)
	}

	if trimmed[0] == '[' {
		raw, err := parseCLIJSON(trimmed)
		return raw, nil, err
	}

	raw, err := extractJSONObject(trimmed)
	if err != nil {
		return nil, nil, err
	}
	if isAntigravityResultEnvelope(raw) {
		return unwrapAntigravityResultEnvelope(raw)
	}
	if nested, ok := unwrapCLIResult(raw); ok {
		return nested, nil, nil
	}
	return raw, nil, nil
}

func extractAntigravityStreamResult(trimmed []byte) (json.RawMessage, bool, error) {
	var (
		sawStreamEvent bool
		sawResultEvent bool
		lastResult     json.RawMessage
	)
	for _, line := range bytes.Split(trimmed, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev struct {
			Event  string          `json:"event"`
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal(line, &ev); err != nil {
			continue
		}
		switch ev.Event {
		case "init", "step_update":
			sawStreamEvent = true
		case "result":
			sawStreamEvent = true
			sawResultEvent = true
			if trimmedResult := bytes.TrimSpace(ev.Result); len(trimmedResult) > 0 {
				lastResult = append(json.RawMessage(nil), trimmedResult...)
			}
		}
	}
	if !sawStreamEvent {
		return nil, false, nil
	}
	if !sawResultEvent || len(lastResult) == 0 {
		return nil, true, fmt.Errorf("stream-json output contains no terminal result event")
	}
	return lastResult, true, nil
}

func isAntigravityResultEnvelope(raw json.RawMessage) bool {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return false
	}
	if _, ok := obj["structured_output"]; ok {
		return true
	}
	hasEnvelopeKey := false
	for _, key := range []string{
		"conversation_id",
		"response",
		"error",
		"usage",
		"finished_reason",
		"num_turns",
		"duration_seconds",
		"json_schema",
	} {
		if _, ok := obj[key]; ok {
			hasEnvelopeKey = true
			break
		}
	}
	if !hasEnvelopeKey {
		return false
	}
	if statusRaw, ok := obj["status"]; ok {
		var status string
		if err := json.Unmarshal(statusRaw, &status); err == nil && isAntigravityStatus(status) {
			return true
		}
	}
	if _, hasConv := obj["conversation_id"]; hasConv {
		if _, hasResp := obj["response"]; hasResp {
			return true
		}
		if _, hasErr := obj["error"]; hasErr {
			return true
		}
		if _, hasUsage := obj["usage"]; hasUsage {
			return true
		}
	}
	return false
}

func isAntigravityStatus(status string) bool {
	switch status {
	case "SUCCESS", "ERROR", "CANCELED", "INTERRUPTED", "INVALID", "WAITING", "RUNNING":
		return true
	default:
		return false
	}
}

func unwrapAntigravityResultEnvelope(raw json.RawMessage) (json.RawMessage, *transparency.TokenUsage, error) {
	var env antigravityResultEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, nil, fmt.Errorf("decode Antigravity result envelope: %w", err)
	}
	if errMsg := antigravityEnvelopeError(env); errMsg != "" {
		return nil, nil, errors.New(errMsg)
	}

	usage := parseAntigravityUsage(env.Usage)

	if so := bytes.TrimSpace(env.StructuredOutput); len(so) > 0 && !bytes.Equal(so, []byte("null")) {
		if !json.Valid(so) || so[0] != '{' {
			return nil, nil, fmt.Errorf("Antigravity structured_output is not a JSON object")
		}
		return json.RawMessage(append([]byte(nil), so...)), usage, nil
	}

	if strings.TrimSpace(env.Response) == "" {
		return nil, nil, fmt.Errorf("empty response in Antigravity result envelope")
	}
	extracted, err := extractJSONObject([]byte(env.Response))
	if err != nil {
		return nil, nil, fmt.Errorf("extract JSON object from Antigravity response: %w", err)
	}
	return extracted, usage, nil
}

func antigravityEnvelopeError(env antigravityResultEnvelope) string {
	status := strings.TrimSpace(env.Status)
	finishedReason := strings.TrimSpace(env.FinishedReason)
	errText := strings.TrimSpace(env.Error)

	failedStatus := status != "" && !strings.EqualFold(status, "SUCCESS")
	if !failedStatus && finishedReason == "" && errText == "" {
		return ""
	}

	var parts []string
	if failedStatus {
		parts = append(parts, "status="+status)
	}
	if finishedReason != "" {
		parts = append(parts, "finished_reason="+finishedReason)
	}
	if errText != "" {
		if len(parts) > 0 {
			return strings.Join(parts, ", ") + ": " + errText
		}
		return errText
	}
	return strings.Join(parts, ", ")
}

func extractAntigravityErrorMessage(stdout []byte) string {
	trimmed := bytes.TrimSpace(stdout)
	if len(trimmed) == 0 {
		return ""
	}
	if resultRaw, sawStream, err := extractAntigravityStreamResult(trimmed); sawStream {
		if err != nil {
			return ""
		}
		var env antigravityResultEnvelope
		if json.Unmarshal(resultRaw, &env) == nil {
			return antigravityEnvelopeError(env)
		}
		return ""
	}
	raw, err := extractJSONObject(trimmed)
	if err != nil || !isAntigravityResultEnvelope(raw) {
		return ""
	}
	var env antigravityResultEnvelope
	if json.Unmarshal(raw, &env) != nil {
		return ""
	}
	return antigravityEnvelopeError(env)
}

func parseAntigravityUsage(payload *antigravityUsagePayload) *transparency.TokenUsage {
	if payload == nil {
		return nil
	}
	if payload.InputTokens <= 0 && payload.OutputTokens <= 0 && payload.TotalTokens <= 0 && payload.ThinkingTokens <= 0 && payload.CacheReadTokens <= 0 {
		return nil
	}
	usage := &transparency.TokenUsage{
		Input:                max(0, payload.InputTokens),
		Output:               max(0, payload.OutputTokens),
		ReportedTotal:        max(0, payload.TotalTokens),
		UsageEvidencePresent: true,
	}
	if usage.Input == 0 && usage.Output == 0 && usage.ReportedTotal > 0 {
		usage.Unclassified = usage.ReportedTotal
	}
	if payload.ThinkingTokens > 0 {
		thinking := payload.ThinkingTokens
		usage.ReportedReasoning = &thinking
	}
	if payload.CacheReadTokens > 0 {
		cached := payload.CacheReadTokens
		usage.ReportedCachedInput = &cached
	}
	return usage
}

func parseCLIJSON(stdout []byte) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(stdout)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		if !json.Valid(trimmed) {
			return nil, fmt.Errorf("invalid JSON event array")
		}
		return extractCLIEventArray(trimmed)
	}

	raw, err := extractJSONObject(stdout)
	if err != nil {
		return nil, err
	}

	if nested, ok := unwrapCLIResult(raw); ok {
		return nested, nil
	}
	return raw, nil
}

func extractCLIEventArray(raw json.RawMessage) (json.RawMessage, error) {
	var events []json.RawMessage
	if err := json.Unmarshal(raw, &events); err != nil {
		return nil, fmt.Errorf("decode JSON event array: %w", err)
	}

	for i := len(events) - 1; i >= 0; i-- {
		var envelope struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(events[i], &envelope); err != nil || envelope.Type != "result" {
			continue
		}
		if nested, ok := unwrapCLIResult(events[i]); ok {
			return nested, nil
		}
	}

	return nil, fmt.Errorf("JSON event array contains no structured result object")
}

func unwrapCLIResult(raw json.RawMessage) (json.RawMessage, bool) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, false
	}

	for _, key := range []string{"structured_output", "result", "content", "message", "output"} {
		value, ok := obj[key]
		if !ok {
			continue
		}

		var nested json.RawMessage
		if err := json.Unmarshal(value, &nested); err == nil && json.Valid(nested) && len(nested) > 0 && nested[0] == '{' {
			return nested, true
		}

		var text string
		if err := json.Unmarshal(value, &text); err == nil {
			if nested, err := extractJSONObject([]byte(text)); err == nil {
				return nested, true
			}
		}
	}

	return nil, false
}

func extractJSONObject(data []byte) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("empty output")
	}
	if json.Valid(trimmed) && trimmed[0] == '{' {
		return json.RawMessage(append([]byte(nil), trimmed...)), nil
	}

	start := bytes.IndexByte(trimmed, '{')
	end := bytes.LastIndexByte(trimmed, '}')
	if start == -1 || end == -1 || end <= start {
		return nil, fmt.Errorf("no JSON object found")
	}

	candidate := bytes.TrimSpace(trimmed[start : end+1])
	if !json.Valid(candidate) {
		return nil, fmt.Errorf("invalid JSON object")
	}
	return json.RawMessage(append([]byte(nil), candidate...)), nil
}
