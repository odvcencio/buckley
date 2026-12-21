package main

import (
	"fmt"
	"strings"
)

func swarmEnvelopeInt(v any) (int, bool) {
	switch tv := v.(type) {
	case int:
		return tv, true
	case int64:
		return int(tv), true
	case float64:
		if tv != float64(int(tv)) {
			return 0, false
		}
		return int(tv), true
	default:
		return 0, false
	}
}

func swarmEnvelopeNumber(v any) (float64, bool) {
	switch tv := v.(type) {
	case int:
		return float64(tv), true
	case int64:
		return float64(tv), true
	case float64:
		return tv, true
	default:
		return 0, false
	}
}

func swarmEnvelopeStringSlice(v any, field string) ([]string, error) {
	switch arr := v.(type) {
	case []string:
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			if strings.TrimSpace(item) == "" {
				return nil, fmt.Errorf("parse swarm request %s: entries must be nonempty strings", field)
			}
			out = append(out, strings.TrimSpace(item))
		}
		return out, nil
	case []any:
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			s, ok := item.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return nil, fmt.Errorf("parse swarm request %s: entries must be nonempty strings", field)
			}
			out = append(out, strings.TrimSpace(s))
		}
		return out, nil
	default:
		return nil, fmt.Errorf("parse swarm request %s: %s must be an array of strings", field, field)
	}
}

// validateSwarmEnvelope validates the top-level swarm envelope keys and types;
// the swarm core validates per-worker fields.
func validateSwarmEnvelope(envelope map[string]any) (map[string]any, error) {
	params, err := validateSwarmEnvelopeBase(envelope)
	if err != nil {
		return nil, err
	}
	if v, present := envelope["auto_continue_partials"]; present {
		b, ok := v.(bool)
		if !ok {
			return nil, fmt.Errorf("parse swarm request auto_continue_partials: auto_continue_partials must be a boolean")
		}
		params["auto_continue_partials"] = b
	}
	if v, present := envelope["max_continuations"]; present {
		n, ok := swarmEnvelopeInt(v)
		if !ok || n < 0 || n > 3 {
			return nil, fmt.Errorf("parse swarm request max_continuations: max_continuations must be an integer between 0 and 3")
		}
		params["max_continuations"] = n
	}
	return params, nil
}
