package tool

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"m31labs.dev/buckley/pkg/encoding/toon"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

var useJSONResults atomic.Bool

const DefaultModelOutputBytes = 24 * 1024

// SetResultEncoding toggles whether tool outputs use TOON or JSON encoding.
// Each encoding call keeps the format selected when it started.
func SetResultEncoding(useToon bool) {
	useJSONResults.Store(!useToon)
}

// NewResultCodec captures the configured model-facing serialization format.
func NewResultCodec() *toon.Codec {
	return toon.New(!useJSONResults.Load())
}

// Tool represents a tool that can be called by the LLM
//
//go:generate mockgen -package=tool -destination=mock_tool_test.go github.com/odvcencio/buckley/pkg/tool Tool
type Tool interface {
	Name() string
	Description() string
	Parameters() builtin.ParameterSchema
	Execute(params map[string]any) (*builtin.Result, error)
}

// ToOpenAIFunction converts a tool to OpenAI function calling format
func ToOpenAIFunction(t Tool) map[string]any {
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        t.Name(),
			"description": t.Description(),
			"parameters":  t.Parameters(),
		},
	}
}

// ToJSON encodes a full result in the configured JSON or TOON format.
func ToJSON(r *builtin.Result) (string, error) {
	return NewResultCodec().MarshalString(r)
}

// ToModelOutput encodes only fields that help the model decide its next step.
// UI, approval callbacks, and duplicate full/display payloads stay out of the
// context window.
func ToModelOutput(r *builtin.Result) (string, error) {
	return ToModelOutputWithLimit(r, DefaultModelOutputBytes)
}

// ToModelOutputWithLimit keeps large tool payloads from silently consuming the
// remaining context window. The returned payload is always valid in the
// configured encoding instead of being cut mid-document.
func ToModelOutputWithLimit(r *builtin.Result, limit int) (string, error) {
	if r == nil {
		return "", nil
	}
	codec := NewResultCodec()
	data := r.Data
	if r.ShouldAbridge && len(r.DisplayData) > 0 {
		data = r.DisplayData
	}
	if numbered, _ := data["line_numbers"].(bool); numbered {
		content, contentOK := data["content"].(string)
		page, _ := data["page"].(map[string]any)
		start, startOK := page["start_line"].(int)
		end, endOK := page["end_line"].(int)
		if contentOK && startOK && endOK && start > 0 && end >= start && end-start < 100 {
			lines := strings.Split(content, "\n")
			valid := len(lines) == end-start+1
			if valid {
				for i, line := range lines {
					var ok bool
					lines[i], ok = strings.CutPrefix(line, fmt.Sprintf("%d: ", start+i))
					if !ok {
						valid = false
						break
					}
				}
			}
			if valid {
				data = maps.Clone(data)
				data["content"] = strings.Join(lines, "\n")
				delete(data, "line_numbers")
			}
		}
	}
	data = builtin.CompactSwarmData(data, false)
	_, isSwarm := data["workers"]
	payload := map[string]any{"success": r.Success}
	if r.Error != "" {
		payload["error"] = r.Error
	}
	if len(data) > 0 {
		payload["data"] = data
	}
	// Fast path for a simple result dominated by one oversized text field:
	// bound a UTF-8-safe preview before marshaling instead of encoding the
	// whole payload first. Other fields must be small scalars (evidence ids
	// and useful counts/statuses are kept verbatim); anything structured
	// falls through to the swarm/generic compact loop below unchanged.
	if limit > 0 && !isSwarm {
		if field, raw, ok := oversizedSimpleTextField(data, limit); ok {
			budget := limit / 2
			head := modelOutputPrefix(raw, budget/2)
			tail := modelOutputSuffix(raw, budget-len(head))
			preview := maps.Clone(data)
			preview[field] = head + "\n...[truncated]\n" + tail
			previewPayload := map[string]any{
				"success":        r.Success,
				"truncated":      true,
				"original_bytes": len(raw),
				"original_field": field,
				"data":           preview,
			}
			if r.Error != "" {
				previewPayload["error"] = modelOutputPrefix(r.Error, 512)
			}
			copyStreamEvidence(previewPayload, data)
			if previewEncoded, perr := codec.MarshalString(previewPayload); perr == nil && len(previewEncoded) <= limit {
				return previewEncoded, nil
			}
			// Still too large (e.g. many small scalars): fall through and
			// reuse the existing compact loop over a fresh marshal below.
		}
	}
	encoded, err := codec.MarshalString(payload)
	if err != nil {
		return "", err
	}
	if limit <= 0 || len(encoded) <= limit {
		return encoded, nil
	}
	if isSwarm {
		briefData := builtin.CompactSwarmData(data, true)
		if list, ok := briefData["workers"].([]map[string]any); ok && briefData["compact"] == true {
			briefPayload := map[string]any{"success": r.Success}
			if r.Error != "" {
				briefPayload["error"] = modelOutputPrefix(r.Error, 512)
			}
			briefPayload["data"] = briefData
			if briefEncoded, berr := codec.MarshalString(briefPayload); berr == nil && len(briefEncoded) <= limit {
				return briefEncoded, nil
			} else if berr == nil {
				strippedData := maps.Clone(briefData)
				strippedWorkers := make([]map[string]any, len(list))
				for i, w := range list {
					worker := maps.Clone(w)
					delete(worker, "evidence_refs")
					strippedWorkers[i] = worker
				}
				strippedData["workers"] = strippedWorkers
				strippedData["omitted"] = []string{"answer", "summary", "evidence_refs"}
				briefPayload["data"] = strippedData
				if strippedEncoded, serr := codec.MarshalString(briefPayload); serr == nil && len(strippedEncoded) <= limit {
					return strippedEncoded, nil
				}
			}
		}
	}
	original := encoded
	originalBytes := len(encoded)
	partBytes := (limit - 1024) / 2
	if partBytes < 0 {
		partBytes = 0
	}
	for {
		compact := map[string]any{
			"success":        r.Success,
			"truncated":      true,
			"original_bytes": originalBytes,
			"output_head":    modelOutputPrefix(original, partBytes),
			"output_tail":    modelOutputSuffix(original, partBytes),
		}
		if r.Error != "" {
			compact["error"] = modelOutputPrefix(r.Error, 512)
		}
		copyStreamEvidence(compact, data)
		encoded, err = codec.MarshalString(compact)
		if err != nil {
			return "", err
		}
		if len(encoded) <= limit {
			return encoded, nil
		}
		if partBytes == 0 {
			return "", fmt.Errorf("model output limit %d too small for compact payload", limit)
		}
		overflow := len(encoded) - limit
		partBytes -= (overflow + 1) / 2
		if partBytes < 0 {
			partBytes = 0
		}
	}
}

// oversizedSimpleTextField reports a text field longer than 2*limit when
// every other field is a small scalar, so a bounded preview cannot silently
// drop nested/structured payload. It never mutates data.
func oversizedSimpleTextField(data map[string]any, limit int) (string, string, bool) {
	field, raw, found := "", "", false
	for _, name := range []string{"output", "stdout", "content"} {
		value, ok := data[name].(string)
		if !ok || len(value) <= limit || len(value)-limit <= limit {
			continue
		}
		if found {
			return "", "", false
		}
		field, raw, found = name, value, true
	}
	if !found {
		return "", "", false
	}
	for name, value := range data {
		if name == field {
			continue
		}
		switch v := value.(type) {
		case nil, bool,
			int, int8, int16, int32, int64,
			uint, uint8, uint16, uint32, uint64,
			float32, float64:
		case string:
			if len(v) > 1024 {
				return "", "", false
			}
		default:
			return "", "", false
		}
	}
	return field, raw, true
}

func modelOutputPrefix(value string, bytes int) string {
	if bytes >= len(value) {
		return value
	}
	for bytes > 0 && !utf8.RuneStart(value[bytes]) {
		bytes--
	}
	return value[:bytes]
}

func modelOutputSuffix(value string, bytes int) string {
	if bytes >= len(value) {
		return value
	}
	start := len(value) - bytes
	for start < len(value) && !utf8.RuneStart(value[start]) {
		start++
	}
	return value[start:]
}

// FromJSON parses a result from JSON
func FromJSON(jsonStr string) (*builtin.Result, error) {
	var result builtin.Result
	if err := json.Unmarshal([]byte(jsonStr), &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func copyStreamEvidence(compact, data map[string]any) {
	for _, stream := range []string{"stdout", "stderr"} {
		if id, ok := data[stream+"_evidence_id"].(string); ok && len(id) <= 128 {
			compact[stream+"_evidence_id"] = id
		}
		if omitted, ok := data[stream+"_omitted_bytes"].(int64); ok {
			compact[stream+"_omitted_bytes"] = omitted
		}
	}
}
