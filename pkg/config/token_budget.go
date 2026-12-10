package config

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// TokenBudget is a cost cap expressed as a token allowance. Buckley prices it
// for the model a run uses, so the same allowance buys the same work on every
// model. The zero value means no cap.
type TokenBudget struct {
	Input  float64 `yaml:"input"`
	Output float64 `yaml:"output"`
}

// ParseTokenBudget parses "<input>:<output>". Each part is a number with an
// optional k (x1,000) or m (x1,000,000) suffix, in either case.
func ParseTokenBudget(raw string) (TokenBudget, error) {
	input, output, ok := strings.Cut(strings.TrimSpace(raw), ":")
	if !ok {
		return TokenBudget{}, fmt.Errorf("token budget %q needs the form <input>:<output>, for example 2M:200k", raw)
	}
	in, err := parseTokenCount(input)
	if err != nil {
		return TokenBudget{}, fmt.Errorf("token budget %q input part: %w", raw, err)
	}
	out, err := parseTokenCount(output)
	if err != nil {
		return TokenBudget{}, fmt.Errorf("token budget %q output part: %w", raw, err)
	}
	return TokenBudget{Input: in, Output: out}, nil
}

func parseTokenCount(raw string) (float64, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	scale := 1.0
	switch {
	case strings.HasSuffix(s, "k"):
		scale, s = 1_000, strings.TrimSuffix(s, "k")
	case strings.HasSuffix(s, "m"):
		scale, s = 1_000_000, strings.TrimSuffix(s, "m")
	}
	if s == "" {
		return 0, fmt.Errorf("%q is not a number", raw)
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, fmt.Errorf("%q is not a number with an optional k or m suffix", raw)
	}
	n *= scale
	if math.IsNaN(n) || math.IsInf(n, 0) || n <= 0 {
		return 0, fmt.Errorf("%q must be finite and greater than 0", raw)
	}
	return n, nil
}

// IsZero reports whether no token cap is set.
func (b TokenBudget) IsZero() bool { return b.Input == 0 && b.Output == 0 }

// Validate accepts the zero value (no cap) or an allowance whose parts are
// both finite and greater than 0.
func (b TokenBudget) Validate() error {
	if b.IsZero() {
		return nil
	}
	for _, part := range []struct {
		name  string
		value float64
	}{{"input", b.Input}, {"output", b.Output}} {
		if math.IsNaN(part.value) || math.IsInf(part.value, 0) || part.value <= 0 {
			return fmt.Errorf("%s tokens must be finite and greater than 0, got %v", part.name, part.value)
		}
	}
	return nil
}

// UnmarshalYAML accepts the mapping {input: N, output: N} or the string
// "<input>:<output>".
func (b *TokenBudget) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		if node.Tag == "!!null" {
			*b = TokenBudget{}
			return nil
		}
		parsed, err := ParseTokenBudget(node.Value)
		if err != nil {
			return err
		}
		*b = parsed
		return nil
	}
	type plain TokenBudget
	var p plain
	if err := node.Decode(&p); err != nil {
		return err
	}
	budget := TokenBudget(p)
	if budget.IsZero() {
		return fmt.Errorf("token budget mapping needs input and output greater than 0")
	}
	if err := budget.Validate(); err != nil {
		return err
	}
	*b = budget
	return nil
}
