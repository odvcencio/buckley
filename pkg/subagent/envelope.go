package subagent

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ChildEnvelopeEnv carries the delegation envelope from a parent process
// into its Buckley child. It follows the same environment-value pattern as
// ChildContractEnv: a bounded, base64url-encoded JSON payload with no shell
// quoting ambiguity.
const ChildEnvelopeEnv = "BUCKLEY_DELEGATION_ENVELOPE_V1"

const maxDelegationEnvelopeBytes = 64 * 1024

// DelegationEnvelope is the attenuating capability budget a parent hands to
// a child. Zero numeric fields mean "unset/unlimited" for requests, cost,
// deadline, and max depth; a child may only tighten the bounds its parent
// set, never widen them. See Attenuate.
type DelegationEnvelope struct {
	ParentSwarmID     string   `json:"parent_swarm_id,omitempty"`
	ParentSocket      string   `json:"parent_socket,omitempty"`
	TraceID           string   `json:"trace_id,omitempty"`
	WorkerID          string   `json:"worker_id,omitempty"`
	ScratchDir        string   `json:"scratch_dir,omitempty"`
	ScratchDisabled   bool     `json:"scratch_disabled,omitempty"`
	RemainingRequests int      `json:"remaining_requests,omitempty"`
	RemainingCostUSD  float64  `json:"remaining_cost_usd,omitempty"`
	DeadlineUnix      int64    `json:"deadline_unix,omitempty"`
	AllowedRoots      []string `json:"allowed_roots,omitempty"`
	Depth             int      `json:"depth,omitempty"`
	MaxDepth          int      `json:"max_depth,omitempty"`
}

// EncodeEnvelope serializes an envelope for ChildEnvelopeEnv.
func EncodeEnvelope(envelope DelegationEnvelope) (string, error) {
	if err := validateDelegationEnvelope(envelope); err != nil {
		return "", err
	}
	envelope.AllowedRoots = normalizeEnvelopeRoots(envelope.AllowedRoots)
	payload, err := json.Marshal(envelope)
	if err != nil {
		return "", fmt.Errorf("marshal subagent delegation envelope: %w", err)
	}
	if len(payload) > maxDelegationEnvelopeBytes {
		return "", fmt.Errorf("subagent delegation envelope exceeds %d bytes", maxDelegationEnvelopeBytes)
	}
	return base64.RawURLEncoding.EncodeToString(payload), nil
}

// DecodeEnvelope parses an encoded envelope. It accepts the base64url form
// produced by EncodeEnvelope (padded standard/url encodings are tolerated
// as well) and, for interoperability with hand-built values, plain JSON.
// Malformed or out-of-range envelopes fail closed with an error.
func DecodeEnvelope(value string) (DelegationEnvelope, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return DelegationEnvelope{}, fmt.Errorf("decode subagent delegation envelope: empty value")
	}
	payload, err := decodeEnvelopePayload(value)
	if err != nil {
		return DelegationEnvelope{}, err
	}
	if len(payload) > maxDelegationEnvelopeBytes {
		return DelegationEnvelope{}, fmt.Errorf("subagent delegation envelope exceeds %d bytes", maxDelegationEnvelopeBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	var envelope DelegationEnvelope
	if err := dec.Decode(&envelope); err != nil {
		return DelegationEnvelope{}, fmt.Errorf("decode subagent delegation envelope: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			return DelegationEnvelope{}, fmt.Errorf("decode subagent delegation envelope: trailing data")
		}
		return DelegationEnvelope{}, fmt.Errorf("decode subagent delegation envelope: %w", err)
	}
	if err := validateDelegationEnvelope(envelope); err != nil {
		return DelegationEnvelope{}, err
	}
	envelope.AllowedRoots = normalizeEnvelopeRoots(envelope.AllowedRoots)
	return envelope, nil
}

// EnvelopeFromEnv reads ChildEnvelopeEnv. present reports whether a
// non-empty envelope was supplied; a set-but-malformed envelope fails
// closed so a child cannot silently run with looser bounds.
func EnvelopeFromEnv() (DelegationEnvelope, bool, error) {
	value, ok := os.LookupEnv(ChildEnvelopeEnv)
	if !ok || strings.TrimSpace(value) == "" {
		return DelegationEnvelope{}, false, nil
	}
	envelope, err := DecodeEnvelope(value)
	if err != nil {
		return DelegationEnvelope{}, true, err
	}
	return envelope, true, nil
}

// Attenuate derives the envelope for a direct child of e. It only ever
// tightens e's bounds:
//
//   - Depth increases by one; when MaxDepth > 0 the child depth must not
//     exceed it (MaxDepth == 0 means unlimited).
//   - RemainingRequests and RemainingCostUSD are clamped to e's remaining
//     values when the parent set a bound; a zero child value inherits the
//     parent's bound.
//   - The deadline is clamped to e's DeadlineUnix when the parent set one;
//     a zero child deadline inherits it.
//   - When e.AllowedRoots is non-empty, every child root must lie within a
//     parent root, and an empty childRoots inherits the parent's roots.
//     When the parent set no roots, childRoots are taken as given.
//
// Identity fields (swarm, socket, trace, worker, scratch) are inherited
// unchanged. Invalid negative or non-finite child limits are rejected.
func (e DelegationEnvelope) Attenuate(childReq int, childCost float64, childDeadline time.Time, childRoots []string) (DelegationEnvelope, error) {
	if err := validateDelegationEnvelope(e); err != nil {
		return DelegationEnvelope{}, err
	}
	if childReq < 0 {
		return DelegationEnvelope{}, fmt.Errorf("subagent delegation envelope child remaining_requests must not be negative: %d", childReq)
	}
	if childCost < 0 || math.IsNaN(childCost) || math.IsInf(childCost, 0) {
		return DelegationEnvelope{}, fmt.Errorf("subagent delegation envelope child remaining_cost_usd must be finite and non-negative: %v", childCost)
	}
	if e.MaxDepth > 0 && e.Depth+1 > e.MaxDepth {
		return DelegationEnvelope{}, fmt.Errorf("subagent delegation envelope depth %d exceeds max depth %d", e.Depth+1, e.MaxDepth)
	}

	childDeadlineUnix := int64(0)
	if !childDeadline.IsZero() {
		childDeadlineUnix = childDeadline.Unix()
		if childDeadlineUnix < 0 {
			return DelegationEnvelope{}, fmt.Errorf("subagent delegation envelope child deadline is before the unix epoch: %v", childDeadline)
		}
	}

	parentRoots := normalizeEnvelopeRoots(e.AllowedRoots)

	child := e
	child.Depth = e.Depth + 1

	switch {
	case e.RemainingRequests > 0 && (childReq == 0 || childReq > e.RemainingRequests):
		child.RemainingRequests = e.RemainingRequests
	default:
		child.RemainingRequests = childReq
	}

	switch {
	case e.RemainingCostUSD > 0 && (childCost == 0 || childCost > e.RemainingCostUSD):
		child.RemainingCostUSD = e.RemainingCostUSD
	default:
		child.RemainingCostUSD = childCost
	}

	switch {
	case e.DeadlineUnix > 0 && (childDeadlineUnix == 0 || childDeadlineUnix > e.DeadlineUnix):
		child.DeadlineUnix = e.DeadlineUnix
	default:
		child.DeadlineUnix = childDeadlineUnix
	}

	if len(childRoots) == 0 {
		child.AllowedRoots = parentRoots
	} else {
		normalizedChildRoots, err := checkedEnvelopeRoots(childRoots)
		if err != nil {
			return DelegationEnvelope{}, err
		}
		if len(parentRoots) > 0 {
			for _, childRoot := range normalizedChildRoots {
				if !envelopeRootContainsAny(parentRoots, childRoot) {
					return DelegationEnvelope{}, fmt.Errorf("subagent delegation envelope child root %q is outside allowed roots %q", childRoot, parentRoots)
				}
			}
		}
		child.AllowedRoots = normalizedChildRoots
	}

	return child, nil
}

func decodeEnvelopePayload(value string) ([]byte, error) {
	if strings.HasPrefix(value, "{") {
		return []byte(value), nil
	}
	encodings := []*base64.Encoding{
		base64.RawURLEncoding,
		base64.URLEncoding,
		base64.RawStdEncoding,
		base64.StdEncoding,
	}
	for _, encoding := range encodings {
		if payload, err := encoding.DecodeString(value); err == nil {
			return payload, nil
		}
	}
	return nil, fmt.Errorf("decode subagent delegation envelope: invalid base64 encoding")
}

func validateDelegationEnvelope(envelope DelegationEnvelope) error {
	if envelope.RemainingRequests < 0 {
		return fmt.Errorf("subagent delegation envelope remaining_requests must not be negative: %d", envelope.RemainingRequests)
	}
	if envelope.RemainingCostUSD < 0 || math.IsNaN(envelope.RemainingCostUSD) || math.IsInf(envelope.RemainingCostUSD, 0) {
		return fmt.Errorf("subagent delegation envelope remaining_cost_usd must be finite and non-negative: %v", envelope.RemainingCostUSD)
	}
	if envelope.DeadlineUnix < 0 {
		return fmt.Errorf("subagent delegation envelope deadline_unix must not be negative: %d", envelope.DeadlineUnix)
	}
	if envelope.Depth < 0 {
		return fmt.Errorf("subagent delegation envelope depth must not be negative: %d", envelope.Depth)
	}
	if envelope.MaxDepth < 0 {
		return fmt.Errorf("subagent delegation envelope max_depth must not be negative: %d", envelope.MaxDepth)
	}
	if envelope.MaxDepth > 0 && envelope.Depth > envelope.MaxDepth {
		return fmt.Errorf("subagent delegation envelope depth %d exceeds max depth %d", envelope.Depth, envelope.MaxDepth)
	}
	_, err := checkedEnvelopeRoots(envelope.AllowedRoots)
	return err
}

// checkedEnvelopeRoots validates and copies roots, preserving their
// spelling (only surrounding whitespace is trimmed) so containment checks
// never rewrite a caller's roots.
func checkedEnvelopeRoots(roots []string) ([]string, error) {
	if roots == nil {
		return nil, nil
	}
	out := make([]string, 0, len(roots))
	seen := make(map[string]struct{}, len(roots))
	for _, root := range roots {
		root = strings.TrimSpace(root)
		if root == "" {
			return nil, fmt.Errorf("subagent delegation envelope allowed_roots must not contain empty entries")
		}
		if strings.ContainsRune(root, 0) {
			return nil, fmt.Errorf("subagent delegation envelope allowed_roots must not contain NUL bytes")
		}
		if _, ok := seen[root]; ok {
			continue
		}
		seen[root] = struct{}{}
		out = append(out, root)
	}
	return out, nil
}

// normalizeEnvelopeRoots copies roots after validation has passed, so its
// error (impossible for validated input) degrades to the trimmed original.
func normalizeEnvelopeRoots(roots []string) []string {
	normalized, err := checkedEnvelopeRoots(roots)
	if err != nil {
		return roots
	}
	return normalized
}

func envelopeRootContainsAny(parents []string, child string) bool {
	for _, parent := range parents {
		if envelopeRootContains(parent, child) {
			return true
		}
	}
	return false
}

func envelopeRootContains(parent, child string) bool {
	parentClean := filepath.Clean(parent)
	childClean := filepath.Clean(child)
	if childClean == parentClean {
		return true
	}
	rel, err := filepath.Rel(parentClean, childClean)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
