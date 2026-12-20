package execprogram

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/evidence"
	"m31labs.dev/buckley/pkg/execmode"
	"m31labs.dev/buckley/pkg/runledger"
	"m31labs.dev/buckley/pkg/tool"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

const finalizationTimeout = 5 * time.Second

var _ tool.RichTool = (*ProgramTool)(nil)

// ProgramTool exposes the capability-brokered code-mode runner as one model
// tool. Programs run in bubblewrap without a workspace mount; the audited caps
// client is their only view of the repository.
type ProgramTool struct {
	runner       *execmode.Runner
	evidence     evidence.Store
	ledger       runledger.Store
	runID        string
	sessionID    string
	fwAvailable  bool
	capabilities []string
	sessions     programSessions
}

// NewProgramTool constructs an audited, evidence-backed exec_program tool.
// It fails closed when any durability dependency or OS isolation is missing.
func NewProgramTool(workspaceRoot string, ledger runledger.Store, ev evidence.Store, runID, sessionID string, capabilities []string) (*ProgramTool, error) {
	if ledger == nil {
		return nil, fmt.Errorf("exec_program requires a run ledger")
	}
	if ev == nil {
		return nil, fmt.Errorf("exec_program requires an evidence store")
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil, fmt.Errorf("exec_program requires a run id")
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, fmt.Errorf("exec_program requires a session id")
	}

	sink := execmode.AuditSinkFunc(func(record execmode.AuditRecord) error {
		_, err := ledger.Append(context.Background(), runledger.Event{
			Type:      "capability.call",
			Timestamp: record.Timestamp,
			SessionID: sessionID,
			RunID:     runID,
			Payload: map[string]any{
				"method":  record.Method,
				"params":  record.Params,
				"outcome": record.Outcome,
				"detail":  record.Detail,
			},
		})
		return err
	})
	if len(capabilities) == 0 {
		capabilities = execmode.ReadOnlySet
	}
	outline := &builtin.CodeOutlineTool{}
	outline.SetWorkDir(workspaceRoot)
	runner, err := execmode.NewRunner(workspaceRoot, sink, execmode.DefaultTimeout,
		execmode.WithCapabilitySet(capabilities...),
		execmode.WithOutlineProvider(func(ctx context.Context, path string, limit int, cursor string) (map[string]any, error) {
			result, err := outline.ExecuteWithContext(ctx, map[string]any{"path": path, "limit": limit, "cursor": cursor})
			if err != nil {
				return nil, err
			}
			if !result.Success {
				return nil, fmt.Errorf("code.outline: %s; use SearchTextGlob and ReadFile if Canopy is unavailable", result.Error)
			}
			return result.Data, nil
		}))
	if err != nil {
		return nil, err
	}
	if runner.Isolation() != execmode.IsolationBwrap {
		return nil, fmt.Errorf("exec_program requires OS isolation (install bubblewrap); it never runs unsandboxed")
	}
	if !execmode.CompilerAvailable() {
		return nil, fmt.Errorf("exec_program requires an available Go compiler")
	}
	_, fwErr := exec.LookPath("ferrous-wheel")
	return &ProgramTool{
		runner:       runner,
		evidence:     ev,
		ledger:       ledger,
		runID:        runID,
		sessionID:    sessionID,
		fwAvailable:  fwErr == nil,
		capabilities: append([]string(nil), capabilities...),
	}, nil
}

func (t *ProgramTool) Name() string { return "exec_program" }

// Metadata implements tool.RichTool, reflecting the granted capability set.
// Any capability outside the known read-only broker set is treated as modifying.
func (t *ProgramTool) Metadata() tool.ToolMetadata {
	if t != nil && hasWriteCapability(t.capabilities) {
		return tool.ToolMetadata{
			Category:     tool.CategoryShell,
			Intent:       "Running sandboxed program with write capabilities",
			Summary:      "Sandboxed program completed",
			Impact:       tool.ImpactModifying,
			Cost:         tool.CostCheap,
			ExampleUsage: `exec_program {"source": "package main\nfunc main() {}"}`,
		}
	}
	return tool.ToolMetadata{
		Category:     tool.CategoryCodebase,
		Intent:       "Running sandboxed read-only analysis program",
		Summary:      "Sandboxed analysis program completed",
		Impact:       tool.ImpactReadOnly,
		Cost:         tool.CostCheap,
		ExampleUsage: `exec_program {"source": "package main\nfunc main() {}"}`,
	}
}

func hasWriteCapability(capabilities []string) bool {
	for _, capName := range capabilities {
		switch strings.TrimSpace(capName) {
		case "", execmode.CapFilesRead, execmode.CapFilesList, execmode.CapSearchText, execmode.CapCodeOutline:
			continue
		default:
			return true
		}
	}
	return false
}

func (t *ProgramTool) Description() string {
	var dialect string
	if t.fwAvailable {
		dialect = "Set language to \"fw\" for Ferrous Wheel. "
	}
	return "Execute a complete Go program (package main) in an OS sandbox against typed workspace capabilities. " +
		"Compose, filter, and aggregate in code, then print only the result — one program instead of many read/search tool calls. " +
		"Sandbox: no network, read-only system, no workspace mount (the audited caps client is the only window), writes confined to scratch, standard library only. " +
		fmt.Sprintf("Scratch and /tmp share a %d MiB file-data limit; compiler /tmp has %d MiB. ", execmode.DefaultRuntimeScratchBytes>>20, execmode.DefaultCompilerTempBytes>>20) +
		"On a compile error or a caps error, fix the program and call this tool again in THIS turn; do not end the turn to retry. " +
		"For Go, set session to a name such as counts. The next call in that session can read the previous successful stdout using io.ReadAll(os.Stdin). Each call gets a fresh sandbox. " +
		dialect + "Pass reuse=<evidence-id> to re-run a previous program verbatim with no new source.\n\n" +
		execmode.CapsAPICard
}

func (t *ProgramTool) Parameters() builtin.ParameterSchema {
	languages := []string{"go"}
	if t.fwAvailable {
		languages = append(languages, "fw")
	}
	return builtin.ParameterSchema{
		Type: "object",
		Properties: map[string]builtin.PropertySchema{
			"source": {
				Type:        "string",
				Description: "Complete source for a package main program",
			},
			"language": {
				Type:        "string",
				Description: "Source dialect",
				Enum:        languages,
			},
			"session":       {Type: "string", Description: "Go only. A name of 1–64 letters, digits, _ or -. Up to 8 names per tool. Stores successful stdout (up to 128 KiB) for 30 minutes."},
			"reset_session": {Type: "boolean", Description: "Use empty stdin for this named session. Omit source and reuse to discard the previous output immediately."},
			"reuse": {
				Type:        "string",
				Description: "Evidence ID of a previously executed program to re-run verbatim; omit source when set",
			},
		},
	}
}

// Execute implements the registry's basic surface.
func (t *ProgramTool) Execute(params map[string]any) (*builtin.Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}

// ExecuteWithContext runs the program with the caller's deadline. Source and
// output evidence are mandatory so every acknowledged execution is replayable.
func (t *ProgramTool) ExecuteWithContext(ctx context.Context, params map[string]any) (*builtin.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("exec_program: %w", err)
	}
	source, _ := params["source"].(string)
	if source == "" {
		// Models often name the program "code"; accept it rather than fail
		// the call.
		source, _ = params["code"].(string)
	}
	language, _ := params["language"].(string)
	language = strings.ToLower(strings.TrimSpace(language))

	// Stabilized mode re-runs stored source without spending model tokens to
	// reconstruct a workflow that already worked.
	if reuse, _ := params["reuse"].(string); strings.TrimSpace(reuse) != "" {
		obj, err := t.evidence.Get(ctx, strings.TrimSpace(reuse))
		if err != nil {
			return &builtin.Result{Success: false, Error: fmt.Sprintf("exec_program: reuse %s: %v", reuse, err)}, nil
		}
		if len(obj.InlineBody) > execmode.MaxSourceBytes {
			return &builtin.Result{Success: false, Error: fmt.Sprintf("exec_program: source exceeds %d bytes", execmode.MaxSourceBytes)}, nil
		}
		source = string(obj.InlineBody)
		if lang, ok := obj.Metadata["language"].(string); ok {
			language = strings.ToLower(strings.TrimSpace(lang))
		}
		if strings.TrimSpace(source) == "" {
			return &builtin.Result{Success: false, Error: fmt.Sprintf("exec_program: evidence %s holds no program source", reuse)}, nil
		}
	}
	if len(source) > execmode.MaxSourceBytes {
		return &builtin.Result{Success: false, Error: fmt.Sprintf("exec_program: source exceeds %d bytes", execmode.MaxSourceBytes)}, nil
	}
	if language == "" {
		language = "go"
	}
	if language != "go" && language != "fw" {
		return &builtin.Result{Success: false, Error: fmt.Sprintf("exec_program: unsupported language %q", language)}, nil
	}

	name, _ := params["session"].(string)
	if _, given := params["session"]; given && !sessionNamePattern.MatchString(name) {
		return &builtin.Result{Error: "exec_program: session must contain 1–64 ASCII letters, digits, _ or -"}, nil
	}
	reset, valid := params["reset_session"].(bool)
	if _, given := params["reset_session"]; given && (!valid || (reset && name == "")) {
		return &builtin.Result{Error: "exec_program: reset_session requires a boolean and a session name"}, nil
	}
	if name != "" && language != "go" {
		return &builtin.Result{Error: "exec_program: named sessions require Go"}, nil
	}
	if strings.TrimSpace(source) == "" {
		if reset && params["source"] == nil && params["code"] == nil && params["reuse"] == nil {
			return t.resetSession(ctx, name)
		}
		return &builtin.Result{Success: false, Error: "exec_program: source (or reuse) is required"}, nil
	}
	var session programSession
	var input, inputID string
	if name != "" {
		var err error
		session, err = t.sessions.acquire(name, time.Now())
		if err != nil {
			return &builtin.Result{Error: "exec_program: " + err.Error()}, nil
		}
		defer func() { t.sessions.release(name, session) }()
		if !reset {
			input, inputID = session.stdout, session.outputID
		}
	}

	mediaType := "text/x-go"
	if language == "fw" {
		mediaType = "text/x-ferrous-wheel"
	}
	program, err := t.evidence.Put(ctx, evidence.Object{
		Kind:       evidence.KindSource,
		MediaType:  mediaType,
		InlineBody: []byte(source),
		Metadata: map[string]any{
			evidence.MetaRunID:     t.runID,
			evidence.MetaSessionID: t.sessionID,
			"surface":              "exec_program",
			"language":             language,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("exec_program: store program evidence: %w", err)
	}

	startEvent := runledger.Event{
		Type:        "exec_program.started",
		SessionID:   t.sessionID,
		RunID:       t.runID,
		EvidenceIDs: []string{program.ID},
		Payload: map[string]any{
			"language":         language,
			"program_evidence": program.ID,
		},
	}
	linkSession := func(event *runledger.Event) {
		if name != "" {
			event.Payload["session"] = name
			event.Payload["reset_session"] = reset
			if inputID != "" {
				event.Payload["input_evidence"] = inputID
				event.EvidenceIDs = append(event.EvidenceIDs, inputID)
			}
		}
	}
	linkSession(&startEvent)
	startedEvent, err := t.ledger.Append(ctx, startEvent)
	if err != nil {
		return nil, fmt.Errorf("exec_program: append started event: %w", err)
	}
	executionID := startedEvent.ID

	started := time.Now()
	var result execmode.Result
	if language == "fw" {
		result, err = t.runner.RunFW(ctx, source)
	} else {
		result, err = t.runner.RunWithInput(ctx, source, input)
	}

	// Execution has ended: record its outcome even when the caller stopped it.
	finalCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalizationTimeout)
	defer cancel()
	const outputHeader = "exit=%d\nstdout_truncated=%t\nstderr_truncated=%t\n--- stdout ---\n"
	outputBody := make([]byte, 0, len(result.Stdout)+len(result.Stderr)+len(outputHeader)+32)
	outputBody = fmt.Appendf(outputBody, outputHeader, result.ExitCode, result.StdoutTruncated, result.StderrTruncated)
	outputBody = append(outputBody, result.Stdout...)
	outputBody = append(outputBody, "\n--- stderr ---\n"...)
	outputBody = append(outputBody, result.Stderr...)
	output, evidenceErr := t.evidence.Put(finalCtx, evidence.Object{
		Kind:       evidence.KindToolResult,
		MediaType:  "text/plain",
		InlineBody: outputBody,
		Metadata: map[string]any{
			evidence.MetaRunID:     t.runID,
			evidence.MetaSessionID: t.sessionID,
			"surface":              "exec_program",
			"program_evidence":     program.ID,
			"stdout_truncated":     result.StdoutTruncated,
			"stderr_truncated":     result.StderrTruncated,
		},
	})
	if evidenceErr != nil {
		return nil, errors.Join(err, fmt.Errorf("exec_program: store output evidence: %w", evidenceErr))
	}
	data := map[string]any{
		"execution_id":     executionID,
		"stdout":           result.Stdout,
		"stderr":           result.Stderr,
		"exit_code":        result.ExitCode,
		"duration_ms":      time.Since(started).Milliseconds(),
		"program_evidence": program.ID,
		"output_evidence":  output.ID,
		"stdout_truncated": result.StdoutTruncated,
		"stderr_truncated": result.StderrTruncated,
	}
	truncated := result.StdoutTruncated || result.StderrTruncated
	truncatedMsg := "output truncated: captured stdout/stderr exceeded the capture limit; print a smaller filtered summary of the output instead of the full text"
	var message string
	switch {
	case err != nil:
		message = err.Error()
	case result.ExitCode != 0:
		message = fmt.Sprintf("program exited %d", result.ExitCode)
	}
	if truncated {
		if message != "" {
			message += "; "
		}
		message += truncatedMsg
	}
	finishEvent := runledger.Event{
		Type:        "exec_program.finished",
		SessionID:   t.sessionID,
		RunID:       t.runID,
		EvidenceIDs: []string{program.ID, output.ID},
		Payload: map[string]any{
			"execution_id":     executionID,
			"program_evidence": program.ID,
			"output_evidence":  output.ID,
			"language":         language,
			"exit_code":        result.ExitCode,
			"success":          message == "",
			"error":            message,
			"duration_ms":      data["duration_ms"],
			"stdout_truncated": result.StdoutTruncated,
			"stderr_truncated": result.StderrTruncated,
		},
	}
	linkSession(&finishEvent)
	if _, finishErr := t.ledger.Append(finalCtx, finishEvent); finishErr != nil {
		return nil, errors.Join(err, fmt.Errorf("exec_program: append finished event: %w", finishErr))
	}
	if name != "" {
		data["session"] = name
		if inputID != "" {
			data["input_evidence"] = inputID
		}
		if message == "" {
			session = programSession{stdout: result.Stdout, outputID: output.ID, expires: time.Now().Add(programSessionTTL)}
		}
	}
	return &builtin.Result{Success: message == "", Error: message, Data: data}, nil
}
