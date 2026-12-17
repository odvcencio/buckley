package toolargs

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

var ErrDuplicateObjectKey = errors.New("duplicate object key")

const (
	maxToolArgsBytes  = 4 << 20
	maxToolArgsDepth  = 64
	maxToolArgsTokens = 100000
)

// NormalizeObject removes only complete presentation wrappers around tool
// arguments. The returned bytes are a valid JSON object; missing and null
// arguments become an empty object. It never extracts JSON from prose or
// repairs malformed JSON.
func NormalizeObject(raw string) ([]byte, error) {
	if len(raw) > maxToolArgsBytes {
		return nil, fmt.Errorf("tool arguments exceed maximum size of %d bytes", maxToolArgsBytes)
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return []byte("{}"), nil
	}
	var err error
	if strings.HasPrefix(trimmed, "```") {
		trimmed, err = unwrapFence(trimmed)
		if err != nil {
			return nil, err
		}
	}
	if strings.HasPrefix(trimmed, `"`) {
		var unquoted string
		if err := json.Unmarshal([]byte(trimmed), &unquoted); err != nil {
			return nil, fmt.Errorf("decode JSON-encoded tool arguments: %w", err)
		}
		trimmed = strings.TrimSpace(unquoted)
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	state := &validationState{}
	tok, err := nextToken(dec, state)
	if err != nil {
		return nil, err
	}
	if tok == nil {
		if err := requireEOF(dec, state); err != nil {
			return nil, err
		}
		return []byte("{}"), nil
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return nil, fmt.Errorf("tool arguments must be a JSON object")
	}
	if err := checkObjectBody(dec, state, 1); err != nil {
		return nil, err
	}
	if err := requireEOF(dec, state); err != nil {
		return nil, err
	}
	return []byte(trimmed), nil
}

type validationState struct {
	tokens int
}

func nextToken(dec *json.Decoder, state *validationState) (json.Token, error) {
	state.tokens++
	if state.tokens > maxToolArgsTokens {
		return nil, fmt.Errorf("tool arguments exceed maximum token count of %d", maxToolArgsTokens)
	}
	return dec.Token()
}

func requireEOF(dec *json.Decoder, state *validationState) error {
	if _, err := nextToken(dec, state); err != io.EOF {
		if err == nil {
			return fmt.Errorf("trailing data after tool arguments")
		}
		return err
	}
	return nil
}

func checkObjectBody(dec *json.Decoder, state *validationState, depth int) error {
	seen := make(map[string]struct{})
	for dec.More() {
		keyTok, err := nextToken(dec, state)
		if err != nil {
			return err
		}
		key, ok := keyTok.(string)
		if !ok {
			return fmt.Errorf("unexpected object key token %v", keyTok)
		}
		if _, dup := seen[key]; dup {
			return fmt.Errorf("%w %q", ErrDuplicateObjectKey, key)
		}
		seen[key] = struct{}{}
		if err := checkValue(dec, state, depth); err != nil {
			return err
		}
	}
	_, err := nextToken(dec, state)
	return err
}

func checkValue(dec *json.Decoder, state *validationState, parentDepth int) error {
	tok, err := nextToken(dec, state)
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	depth := parentDepth + 1
	if depth > maxToolArgsDepth {
		return fmt.Errorf("tool arguments exceed maximum nesting depth of %d", maxToolArgsDepth)
	}
	switch delim {
	case '{':
		return checkObjectBody(dec, state, depth)
	case '[':
		for dec.More() {
			if err := checkValue(dec, state, depth); err != nil {
				return err
			}
		}
		_, err := nextToken(dec, state)
		return err
	default:
		return fmt.Errorf("unexpected delimiter %v", delim)
	}
}

func unwrapFence(raw string) (string, error) {
	lines := strings.Split(raw, "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[len(lines)-1]) != "```" {
		return "", fmt.Errorf("invalid fenced tool arguments")
	}
	header := strings.TrimSpace(lines[0])
	if header != "```" && !strings.EqualFold(header, "```json") {
		return "", fmt.Errorf("unsupported tool argument fence %q", header)
	}
	body := strings.TrimSpace(strings.Join(lines[1:len(lines)-1], "\n"))
	if body == "" {
		return "", fmt.Errorf("empty fenced tool arguments")
	}
	return body, nil
}
