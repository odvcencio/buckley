package external

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"
	"unicode"

	"m31labs.dev/buckley/pkg/tool/builtin"
)

// DefaultMaxOutputBytes bounds stdout and stderr captured from an external tool
// process when SetMaxOutputBytes is not configured.
const DefaultMaxOutputBytes = 1 << 20

// ExternalTool wraps an external executable as a Tool
type ExternalTool struct {
	manifest       *ToolManifest
	executable     string
	workDir        string
	env            map[string]string
	maxExecTime    time.Duration
	maxOutputBytes int
}

// NewTool creates a new external tool from a manifest and executable path
func NewTool(manifest *ToolManifest, executablePath string) *ExternalTool {
	return &ExternalTool{
		manifest:   manifest,
		executable: executablePath,
	}
}

// SetWorkDir configures the working directory for the external tool process.
func (et *ExternalTool) SetWorkDir(dir string) {
	if et == nil {
		return
	}
	et.workDir = dir
}

func (et *ExternalTool) SetEnv(env map[string]string) {
	if et == nil {
		return
	}
	et.env = sanitizeEnvMap(env)
}

func (et *ExternalTool) SetMaxExecTimeSeconds(seconds int32) {
	if et == nil {
		return
	}
	if seconds <= 0 {
		et.maxExecTime = 0
		return
	}
	et.maxExecTime = time.Duration(seconds) * time.Second
}

// SetMaxOutputBytes caps captured stdout and stderr per external tool execution.
func (et *ExternalTool) SetMaxOutputBytes(maxBytes int) {
	if et == nil {
		return
	}
	if maxBytes <= 0 {
		et.maxOutputBytes = 0
		return
	}
	et.maxOutputBytes = maxBytes
}

func (et *ExternalTool) outputByteLimit() int {
	if et != nil && et.maxOutputBytes > 0 {
		return et.maxOutputBytes
	}
	return DefaultMaxOutputBytes
}

// Name returns the tool name
func (et *ExternalTool) Name() string {
	return et.manifest.Name
}

func (et *ExternalTool) ConservativeMutation() bool {
	return true
}

// Description returns the tool description
func (et *ExternalTool) Description() string {
	return et.manifest.Description
}

// Parameters returns the parameter schema, preserving nested JSON schema fields.
func (et *ExternalTool) Parameters() builtin.ParameterSchema {
	schema := builtin.ParameterSchema{
		Type:       "object",
		Properties: make(map[string]builtin.PropertySchema),
		Required:   []string{},
	}
	if et == nil || et.manifest == nil || et.manifest.Parameters == nil {
		return schema
	}
	if schemaType, ok := et.manifest.Parameters["type"].(string); ok && strings.TrimSpace(schemaType) != "" {
		schema.Type = schemaType
	}
	if params, ok := et.manifest.Parameters["properties"].(map[string]any); ok {
		for name, prop := range params {
			if propMap, ok := prop.(map[string]any); ok {
				schema.Properties[name] = convertPropertySchema(propMap)
			}
		}
	}
	if required := extractSchemaStrings(et.manifest.Parameters["required"]); len(required) > 0 {
		schema.Required = required
	}
	if ap, ok := et.manifest.Parameters["additionalProperties"]; ok {
		schema.AdditionalProperties = ap
	}

	return schema
}

func convertPropertySchema(propMap map[string]any) builtin.PropertySchema {
	propSchema := builtin.PropertySchema{}
	if propType, ok := propMap["type"].(string); ok {
		propSchema.Type = propType
	}
	if desc, ok := propMap["description"].(string); ok {
		propSchema.Description = desc
	}
	if def, ok := propMap["default"]; ok {
		propSchema.Default = def
	}
	if itemsMap, ok := propMap["items"].(map[string]any); ok {
		items := convertPropertySchema(itemsMap)
		propSchema.Items = &items
	}
	if enumValues := extractSchemaStrings(propMap["enum"]); len(enumValues) > 0 {
		propSchema.Enum = enumValues
	}
	if nestedProps, ok := propMap["properties"].(map[string]any); ok {
		propSchema.Properties = make(map[string]builtin.PropertySchema, len(nestedProps))
		for name, nested := range nestedProps {
			if nestedMap, ok := nested.(map[string]any); ok {
				propSchema.Properties[name] = convertPropertySchema(nestedMap)
			}
		}
	}
	if required := extractSchemaStrings(propMap["required"]); len(required) > 0 {
		propSchema.Required = required
	}
	if ap, ok := propMap["additionalProperties"]; ok {
		propSchema.AdditionalProperties = ap
	}
	return propSchema
}

func extractSchemaStrings(raw any) []string {
	switch values := raw.(type) {
	case []string:
		if len(values) == 0 {
			return nil
		}
		out := make([]string, len(values))
		copy(out, values)
		return out
	case []any:
		out := make([]string, 0, len(values))
		for _, item := range values {
			if text, ok := item.(string); ok {
				out = append(out, text)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	default:
		return nil
	}
}

type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if b.limit <= 0 {
		return b.buf.Write(p)
	}
	remaining := b.limit - b.buf.Len()
	if remaining <= 0 {
		if n > 0 {
			b.truncated = true
		}
		return n, nil
	}
	if n > remaining {
		_, _ = b.buf.Write(p[:remaining])
		b.truncated = true
		return n, nil
	}
	_, _ = b.buf.Write(p)
	return n, nil
}

// Execute runs the external tool with the given parameters.
func (et *ExternalTool) Execute(params map[string]any) (*builtin.Result, error) {
	return et.ExecuteWithContext(context.Background(), params)
}

// ExecuteWithContext runs the external tool bound to ctx and enforces bounded
// stdout/stderr capture.
func (et *ExternalTool) ExecuteWithContext(ctx context.Context, params map[string]any) (*builtin.Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return &builtin.Result{
			Success: false,
			Error:   fmt.Sprintf("tool execution cancelled: %v", err),
		}, nil
	}

	// 1. Serialize params to JSON
	input, err := json.Marshal(params)
	if err != nil {
		return &builtin.Result{
			Success: false,
			Error:   fmt.Sprintf("failed to serialize parameters: %v", err),
		}, nil
	}

	timeout := time.Duration(et.manifest.TimeoutMs) * time.Millisecond
	if et.maxExecTime > 0 && (timeout <= 0 || et.maxExecTime < timeout) {
		timeout = et.maxExecTime
	}

	// 2. Create child context bound to caller context and tool timeout
	runCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, timeout)
	} else {
		runCtx, cancel = context.WithCancel(ctx)
	}
	defer cancel()

	// 3. Spawn process with bounded output capture
	cmd := exec.CommandContext(runCtx, et.executable)
	configureExternalCommandCancellation(cmd)
	if et.workDir != "" {
		cmd.Dir = et.workDir
	}
	cmd.Env = mergeEnv(cmd.Env, et.env)
	cmd.Stdin = bytes.NewReader(input)

	maxBytes := et.outputByteLimit()
	stdout := &limitedBuffer{limit: maxBytes}
	stderr := &limitedBuffer{limit: maxBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	// 4. Execute and capture output
	err = cmd.Run()
	if err != nil {
		if ctx.Err() != nil {
			return &builtin.Result{
				Success: false,
				Error:   fmt.Sprintf("tool execution cancelled: %v", ctx.Err()),
			}, nil
		}
		if runCtx.Err() == context.DeadlineExceeded {
			return &builtin.Result{
				Success: false,
				Error:   fmt.Sprintf("tool execution timed out after %s", timeout),
			}, nil
		}

		// Include stderr in error
		errorMsg := fmt.Sprintf("tool execution failed: %v", err)
		if stderr.buf.Len() > 0 {
			errText := stderr.buf.String()
			if stderr.truncated {
				errText += "\n... (stderr truncated)"
			}
			errorMsg += fmt.Sprintf("\nstderr: %s", errText)
		}

		return &builtin.Result{
			Success: false,
			Error:   errorMsg,
		}, nil
	}

	if stdout.truncated {
		return &builtin.Result{
			Success: false,
			Error:   fmt.Sprintf("tool output exceeded maximum size of %d bytes", maxBytes),
		}, nil
	}

	// 5. Parse result JSON from stdout
	var result builtin.Result
	if err := json.Unmarshal(stdout.buf.Bytes(), &result); err != nil {
		// If we can't parse the JSON, return the raw output
		return &builtin.Result{
			Success: false,
			Error:   fmt.Sprintf("failed to parse tool output as JSON: %v\nOutput: %s", err, stdout.buf.String()),
		}, nil
	}

	return &result, nil
}

func sanitizeEnvMap(env map[string]string) map[string]string {
	if len(env) == 0 {
		return nil
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		key := strings.TrimSpace(k)
		if !isValidEnvKey(key) {
			continue
		}
		out[key] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func isValidEnvKey(key string) bool {
	key = strings.TrimSpace(key)
	if key == "" {
		return false
	}
	for i, r := range key {
		if i == 0 {
			if !(r == '_' || unicode.IsLetter(r)) {
				return false
			}
			continue
		}
		if !(r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)) {
			return false
		}
	}
	return true
}

func mergeEnv(base []string, overrides map[string]string) []string {
	overrides = sanitizeEnvMap(overrides)
	if len(overrides) == 0 {
		return base
	}
	if base == nil {
		base = os.Environ()
	}

	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		base = append(base, fmt.Sprintf("%s=%s", k, overrides[k]))
	}
	return base
}
