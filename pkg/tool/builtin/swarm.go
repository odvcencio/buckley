package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/odvcencio/cells"
	eusocia "github.com/odvcencio/eusocia"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/config"
	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
	"m31labs.dev/buckley/pkg/overlay"
	"m31labs.dev/buckley/pkg/sandbox"
	"m31labs.dev/buckley/pkg/scratch"
)

const (
	defaultSwarmTimeoutSeconds = 120
	maxSwarmTimeoutSeconds     = 3600
	maxSwarmWorkers            = 256
	defaultSwarmConcurrency    = 4
	maxSwarmConcurrency        = 64
)

type swarmWorker struct {
	index                int
	task                 string
	model                string
	effort               string
	effortExplicit       bool
	allowedTools         []string
	maxModelRequests     int
	maxToolCalls         int
	maxCostUSD           float64
	timeoutSeconds       int
	verificationCommand  string
	resources            []string
	isolation            string
	id                   string
	dependsOn            []string
	hydrate              *bool
	profile              string
	role                 string
	gate                 *bool
	handoff              *bool
	maxRetries           *int
	fallbackModel        string
	pauseBefore          bool
	autoCommit           *bool
	initiative           string
	autoContext          *bool
	raceModels           []string
	fromModelPool        bool
	strategy             string
	tournamentN          int
	tournamentModels     []string
	verifyMode           string
	turnWindow           int
	contextFoldToolCalls *int
	onScopeFault         string
}

type swarmRecord struct {
	Index         int                     `json:"index"`
	Model         string                  `json:"model"`
	Peer          string                  `json:"peer,omitempty"`
	RunID         string                  `json:"run_id,omitempty"`
	ID            string                  `json:"id,omitempty"`
	Initiative    string                  `json:"initiative,omitempty"`
	Promoted      bool                    `json:"promoted,omitempty"`
	DependsOn     []string                `json:"depends_on,omitempty"`
	Profile       string                  `json:"profile,omitempty"`
	Role          string                  `json:"role,omitempty"`
	ExecutionMode string                  `json:"execution_mode,omitempty"`
	State         string                  `json:"state,omitempty"`
	Answer        string                  `json:"answer,omitempty"`
	Summary       string                  `json:"summary,omitempty"`
	Error         string                  `json:"error,omitempty"`
	Skipped       bool                    `json:"skipped,omitempty"`
	Recalled      bool                    `json:"recalled,omitempty"`
	Attempts      int                     `json:"attempts,omitempty"`
	GatePassed    *bool                   `json:"gate_passed,omitempty"`
	SteerCount    int                     `json:"steer_count,omitempty"`
	CommitSHA     string                  `json:"commit_sha,omitempty"`
	CommitError   string                  `json:"commit_error,omitempty"`
	RetryHistory  []swarmAttemptRecord    `json:"retry_history,omitempty"`
	EvidenceRefs  []string                `json:"evidence_refs,omitempty"`
	Usage         *agentcoord.WorkerUsage `json:"usage,omitempty"`
	Overlay       *overlay.OverlayReceipt `json:"overlay,omitempty"`
	PartialFiles  []string                `json:"partial_files,omitempty"`
}

type swarmReceiptContextKey struct{}

// WithSwarmReceipt returns a context carrying a callback invoked synchronously
// with one marshaled swarmRecord for each worker as it reaches a terminal
// outcome. A nil callback leaves the context unchanged.
func WithSwarmReceipt(ctx context.Context, callback func(json.RawMessage)) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if callback == nil {
		return ctx
	}
	return context.WithValue(ctx, swarmReceiptContextKey{}, callback)
}

func shouldStartSwarmGateway(egressMode string, allowlist []string, rules []sandbox.GatewayRule) bool {
	return egressMode != "none" && egressMode != "deny" && (len(allowlist) > 0 || len(rules) > 0)
}

func parseSwarmGatewayConfig(params map[string]any, rawWorkers []any) (egressMode string, allowlist []string, rules []sandbox.GatewayRule, err error) {
	if v, ok := params["egress"]; ok && v != nil {
		s, isStr := v.(string)
		if !isStr {
			return "", nil, nil, fmt.Errorf("egress must be a string")
		}
		egressMode = strings.ToLower(strings.TrimSpace(s))
	}
	switch egressMode {
	case "", "none", "deny", "gateway", "host":
	default:
		return "", nil, nil, fmt.Errorf("egress must be one of none, deny, gateway, or host, got %q", egressMode)
	}

	hostSet := make(map[string]bool)
	ruleByHost := make(map[string]sandbox.GatewayRule)
	var ruleOrder []string
	recordHost := func(h string) {
		h = strings.ToLower(strings.TrimSpace(h))
		if h != "" {
			hostSet[h] = true
		}
	}
	ingestMap := func(m map[string]any, label string) error {
		if v, ok := m["egress"]; ok && v != nil {
			s, isStr := v.(string)
			if !isStr {
				return fmt.Errorf("%s.egress must be a string", label)
			}
			em := strings.ToLower(strings.TrimSpace(s))
			switch em {
			case "", "none", "deny", "gateway", "host":
			default:
				return fmt.Errorf("%s.egress must be one of none, deny, gateway, or host, got %q", label, em)
			}
			if em == "gateway" && egressMode == "" {
				egressMode = "gateway"
			}
		}
		if v, ok := m["network_allowlist"]; ok && v != nil {
			hosts, serr := swarmStringSlice(v, label+".network_allowlist")
			if serr != nil {
				return serr
			}
			for _, h := range hosts {
				recordHost(h)
			}
		}
		if v, ok := m["gateway_rules"]; ok && v != nil {
			items, isList := v.([]any)
			if !isList {
				return fmt.Errorf("%s.gateway_rules must be an array of objects", label)
			}
			for i, item := range items {
				rm, isMap := item.(map[string]any)
				if !isMap || rm == nil {
					return fmt.Errorf("%s.gateway_rules[%d] must be an object", label, i)
				}
				host, _ := rm["host"].(string)
				host = strings.ToLower(strings.TrimSpace(host))
				if host == "" {
					return fmt.Errorf("%s.gateway_rules[%d].host is required", label, i)
				}
				rule := sandbox.GatewayRule{Host: host}
				if s, ok := rm["scheme"].(string); ok {
					rule.Scheme = strings.ToLower(strings.TrimSpace(s))
				}
				if pp, ok := rm["path_prefixes"]; ok && pp != nil {
					prefixes, serr := swarmStringSlice(pp, fmt.Sprintf("%s.gateway_rules[%d].path_prefixes", label, i))
					if serr != nil {
						return serr
					}
					rule.PathPrefixes = prefixes
				}
				if hdrs, ok := rm["inject_headers"].(map[string]any); ok && len(hdrs) > 0 {
					rule.InjectHeaders = make(map[string]string, len(hdrs))
					for k, hv := range hdrs {
						if hs, ok := hv.(string); ok {
							rule.InjectHeaders[k] = hs
						}
					}
				}
				if al, ok := rm["allow_loopback"].(bool); ok {
					rule.AllowLoopback = al
				}
				recordHost(host)
				if _, exists := ruleByHost[host]; !exists {
					ruleOrder = append(ruleOrder, host)
				}
				ruleByHost[host] = rule
			}
		}
		return nil
	}

	if err := ingestMap(params, "swarm"); err != nil {
		return "", nil, nil, err
	}
	for i, rw := range rawWorkers {
		wm, ok := rw.(map[string]any)
		if !ok || wm == nil {
			continue
		}
		if err := ingestMap(wm, fmt.Sprintf("workers[%d]", i)); err != nil {
			return "", nil, nil, err
		}
	}

	allowlist = make([]string, 0, len(hostSet))
	for h := range hostSet {
		allowlist = append(allowlist, h)
	}
	sort.Strings(allowlist)

	seenRule := make(map[string]bool, len(ruleOrder))
	for _, h := range ruleOrder {
		rules = append(rules, ruleByHost[h])
		seenRule[h] = true
	}
	for _, h := range allowlist {
		if !seenRule[h] {
			rules = append(rules, sandbox.GatewayRule{Host: h, Scheme: "https"})
		}
	}
	return egressMode, allowlist, rules, nil
}

func swarmReceiptCallback(ctx context.Context) func(json.RawMessage) {
	if ctx == nil {
		return nil
	}
	callback, _ := ctx.Value(swarmReceiptContextKey{}).(func(json.RawMessage))
	return callback
}

func emitSwarmReceipt(callback func(json.RawMessage), record swarmRecord) {
	if callback == nil {
		return
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return
	}
	callback(raw)
}

var swarmWorkerFields = map[string]bool{
	"initial_task": true, "model": true, "effort": true,
	"allowed_tools": true, "max_model_requests": true,
	"max_tool_calls": true, "max_cost_usd": true,
	"timeout_seconds": true, "resources": true, "verification_command": true,
	"isolation": true, "id": true, "depends_on": true, "hydrate": true,
	"profile": true, "role": true, "gate": true, "handoff": true,
	"max_retries": true, "fallback_model": true, "pause_before": true,
	"auto_commit": true, "initiative": true, "auto_context": true,
	"race_models": true, "strategy": true, "tournament_n": true,
	"tournament_models": true, "verify_mode": true, "turn_window": true,
	"context_fold_tool_calls": true, "fold_tool_calls": true, "on_scope_fault": true,
	"egress": true, "network_allowlist": true, "gateway_rules": true, "secrets": true, "image": true,
}

var swarmWorkerIDRegexp = regexp.MustCompile("^[A-Za-z0-9._-]{1,64}$")

// parseSwarmElasticParams parses min_concurrency / elastic swarm params.
// min_concurrency must be in [1, concurrency] when present. elastic may be
// a bool or "auto"; "auto" (and the absent default) enables scaling when
// workerCount >= 6 or modelPoolCount >= 2, and an explicit min_concurrency
// enables scaling unless elastic == false.
func parseSwarmElasticParams(params map[string]any, concurrency, workerCount, modelPoolCount int) (minConcurrency int, enabled bool, err error) {
	if concurrency < 1 {
		concurrency = 1
	}
	minExplicit := false
	if v, present := params["min_concurrency"]; present {
		if v == nil {
			return 0, false, fmt.Errorf("min_concurrency must be an integer")
		}
		n, _, ierr := swarmIntValue(v, "min_concurrency")
		if ierr != nil {
			return 0, false, ierr
		}
		if n < 1 || n > concurrency {
			return 0, false, fmt.Errorf("min_concurrency must be between 1 and max_concurrency (%d)", concurrency)
		}
		minConcurrency = n
		minExplicit = true
	}
	autoEnabled := workerCount >= 6 || modelPoolCount >= 2
	switch v := params["elastic"].(type) {
	case nil:
		enabled = autoEnabled || minExplicit
	case bool:
		enabled = v
	case string:
		if !strings.EqualFold(strings.TrimSpace(v), "auto") {
			return 0, false, fmt.Errorf("elastic must be a bool or \"auto\"")
		}
		enabled = autoEnabled || minExplicit
	default:
		return 0, false, fmt.Errorf("elastic must be a bool or \"auto\"")
	}
	return minConcurrency, enabled, nil
}

func parseSwarmMinFreeMemMB(params map[string]any, elasticEnabled bool) (int, error) {
	if v, present := params["min_free_mem_mb"]; present {
		if v == nil {
			return 0, fmt.Errorf("min_free_mem_mb must be a non-negative integer")
		}
		n, _, err := swarmIntValue(v, "min_free_mem_mb")
		if err != nil || n < 0 {
			return 0, fmt.Errorf("min_free_mem_mb must be a non-negative integer")
		}
		return n, nil
	}
	if elasticEnabled {
		return defaultSwarmMinFreeMemMB, nil
	}
	return 0, nil
}

func computeVerifyChildGOMAXPROCS(verifyConcurrency, hostCPUs int) int {
	if verifyConcurrency <= 1 || hostCPUs <= 0 {
		return 0
	}
	return max(1, hostCPUs/verifyConcurrency)
}

func parseSwarmWorker(raw any, index, groupTimeout int, defaults swarmDefaults) (swarmWorker, error) {
	m, ok := raw.(map[string]any)
	if !ok {
		return swarmWorker{}, fmt.Errorf("workers[%d] must be an object", index)
	}
	unknown := make([]string, 0)
	for k := range m {
		if !swarmWorkerFields[k] {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return swarmWorker{}, fmt.Errorf("workers[%d]: unknown field %q", index, unknown[0])
	}
	w := swarmWorker{index: index}
	if groupTimeout > 0 {
		w.timeoutSeconds = groupTimeout
	} else {
		w.timeoutSeconds = defaultSwarmTimeoutSeconds
	}
	task, _ := m["initial_task"].(string)
	if strings.TrimSpace(task) == "" {
		return swarmWorker{}, fmt.Errorf("workers[%d].initial_task must be a non-empty string", index)
	}
	w.task = task
	if v, present := m["id"]; present {
		s, ok := v.(string)
		if !ok || !swarmWorkerIDRegexp.MatchString(s) {
			return swarmWorker{}, fmt.Errorf("workers[%d].id must be 1..64 chars of [A-Za-z0-9._-]", index)
		}
		w.id = s
	}
	if v, present := m["initiative"]; present {
		s, ok := v.(string)
		if !ok {
			return swarmWorker{}, fmt.Errorf("workers[%d].initiative must be a string", index)
		}
		w.initiative = strings.TrimSpace(s)
	}
	if v, present := m["auto_context"]; present {
		b, ok := v.(bool)
		if !ok {
			return swarmWorker{}, fmt.Errorf("workers[%d].auto_context must be a bool", index)
		}
		ptr := b
		w.autoContext = &ptr
	} else if defaults.autoContext != nil {
		ptr := *defaults.autoContext
		w.autoContext = &ptr
	}
	if v, present := m["depends_on"]; present && v == nil {
		return swarmWorker{}, fmt.Errorf("workers[%d].depends_on must not be null", index)
	}
	deps, derr := swarmStringSlice(m["depends_on"], fmt.Sprintf("workers[%d].depends_on", index))
	if derr != nil {
		return swarmWorker{}, derr
	}
	seenDeps := make(map[string]bool, len(deps))
	for _, dep := range deps {
		if strings.TrimSpace(dep) == "" {
			return swarmWorker{}, fmt.Errorf("workers[%d].depends_on must not contain empty entries", index)
		}
		if seenDeps[dep] {
			return swarmWorker{}, fmt.Errorf("workers[%d].depends_on contains duplicate %q", index, dep)
		}
		seenDeps[dep] = true
	}
	w.dependsOn = deps
	if v, present := m["hydrate"]; present {
		b, ok := v.(bool)
		if !ok {
			return swarmWorker{}, fmt.Errorf("workers[%d].hydrate must be a bool", index)
		}
		ptr := b
		w.hydrate = &ptr
	}
	var profileExplicit string
	if v, present := m["profile"]; present {
		s, ok := v.(string)
		if !ok {
			return swarmWorker{}, fmt.Errorf("workers[%d].profile must be a string", index)
		}
		trimmed := strings.ToLower(strings.TrimSpace(s))
		if trimmed != "" {
			prof, ok := pkgeusocia.ResolveWorkerProfile(trimmed)
			if !ok {
				return swarmWorker{}, fmt.Errorf("workers[%d].profile %q is unknown (valid: %s)", index, s, strings.Join(pkgeusocia.ValidWorkerProfileNames(), ", "))
			}
			profileExplicit = prof.Name
		}
	}
	var roleExplicit string
	var roleProfName string
	if v, present := m["role"]; present {
		s, ok := v.(string)
		if !ok {
			return swarmWorker{}, fmt.Errorf("workers[%d].role must be a string", index)
		}
		trimmed := strings.ToLower(strings.TrimSpace(s))
		if trimmed != "" {
			prof, ok := pkgeusocia.ResolveWorkerProfile(trimmed)
			if !ok {
				return swarmWorker{}, fmt.Errorf("workers[%d].role %q is unknown (valid: %s)", index, s, strings.Join(pkgeusocia.ValidWorkerProfileNames(), ", "))
			}
			roleExplicit = trimmed
			roleProfName = prof.Name
		}
	}
	if profileExplicit != "" && roleProfName != "" && profileExplicit != roleProfName {
		return swarmWorker{}, fmt.Errorf("workers[%d]: conflicting profile %q and role %q", index, profileExplicit, roleExplicit)
	}
	switch {
	case profileExplicit != "" && roleExplicit == "":
		w.profile = profileExplicit
		w.role = profileExplicit
	case roleExplicit != "":
		w.role = roleExplicit
		w.profile = roleProfName
	case defaults.profile != "":
		w.profile = defaults.profile
		w.role = defaults.profile
	}
	if v, present := m["gate"]; present {
		b, ok := v.(bool)
		if !ok {
			return swarmWorker{}, fmt.Errorf("workers[%d].gate must be a bool", index)
		}
		ptr := b
		w.gate = &ptr
	}
	if v, present := m["handoff"]; present {
		b, ok := v.(bool)
		if !ok {
			return swarmWorker{}, fmt.Errorf("workers[%d].handoff must be a bool", index)
		}
		ptr := b
		w.handoff = &ptr
	}
	if v, present := m["max_retries"]; present {
		n, _, ierr := swarmIntValue(v, "max_retries")
		if ierr != nil || n < 0 || n > 3 {
			return swarmWorker{}, fmt.Errorf("workers[%d].max_retries must be between 0 and 3", index)
		}
		ptr := n
		w.maxRetries = &ptr
	}
	if v, present := m["fallback_model"]; present {
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return swarmWorker{}, fmt.Errorf("workers[%d].fallback_model must be a non-empty string", index)
		}
		w.fallbackModel = strings.TrimSpace(s)
	}
	if v, present := m["pause_before"]; present {
		b, ok := v.(bool)
		if !ok {
			return swarmWorker{}, fmt.Errorf("workers[%d].pause_before must be a bool", index)
		}
		w.pauseBefore = b
	}
	if v, present := m["auto_commit"]; present {
		b, ok := v.(bool)
		if !ok {
			return swarmWorker{}, fmt.Errorf("workers[%d].auto_commit must be a bool", index)
		}
		ptr := b
		w.autoCommit = &ptr
	}
	if v, present := m["race_models"]; present && v != nil {
		rm, err := swarmStringSlice(v, fmt.Sprintf("workers[%d].race_models", index))
		if err != nil {
			return swarmWorker{}, err
		}
		for _, item := range rm {
			if strings.TrimSpace(item) == "" {
				return swarmWorker{}, fmt.Errorf("workers[%d].race_models must not contain empty model strings", index)
			}
			w.raceModels = append(w.raceModels, strings.TrimSpace(item))
		}
	}
	if v, present := m["model"]; present {
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return swarmWorker{}, fmt.Errorf("workers[%d].model must be a non-empty string", index)
		}
		w.model = strings.TrimSpace(s)
	} else if defaults.model != "" {
		w.model = defaults.model
	} else if len(w.raceModels) > 0 {
		w.model = w.raceModels[0]
	} else {
		return swarmWorker{}, fmt.Errorf("workers[%d].model must be a non-empty string", index)
	}
	if v, present := m["effort"]; present {
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return swarmWorker{}, fmt.Errorf("workers[%d].effort must be a non-empty string", index)
		}
		parsed, err := config.ParseReasoningEffort(s)
		if err != nil {
			return swarmWorker{}, fmt.Errorf("workers[%d].effort: %w", index, err)
		}
		w.effort = parsed
		w.effortExplicit = true
	} else if defaults.effort != "" {
		w.effort = defaults.effort
		w.effortExplicit = true
	}
	var err error
	if v, present := m["allowed_tools"]; present && v == nil {
		return swarmWorker{}, fmt.Errorf("workers[%d].allowed_tools must not be null", index)
	}
	if v, present := m["resources"]; present && v == nil {
		return swarmWorker{}, fmt.Errorf("workers[%d].resources must not be null", index)
	}
	if w.allowedTools, err = swarmStringSlice(m["allowed_tools"], fmt.Sprintf("workers[%d].allowed_tools", index)); err != nil {
		return swarmWorker{}, err
	}
	if w.resources, err = swarmStringSlice(m["resources"], fmt.Sprintf("workers[%d].resources", index)); err != nil {
		return swarmWorker{}, err
	}
	for _, field := range []struct {
		name string
		dst  *int
	}{
		{"max_model_requests", &w.maxModelRequests},
		{"max_tool_calls", &w.maxToolCalls},
	} {
		if v, present := m[field.name]; present {
			n, _, ierr := swarmIntValue(v, field.name)
			if ierr != nil || n < 0 {
				if ierr == nil {
					ierr = fmt.Errorf("%s must be non-negative", field.name)
				}
				return swarmWorker{}, fmt.Errorf("workers[%d].%s", index, ierr.Error())
			}
			*field.dst = n
		}
	}
	if v, present := m["max_cost_usd"]; present && v != nil {
		if _, isString := v.(string); isString {
			return swarmWorker{}, fmt.Errorf("workers[%d].max_cost_usd must be a number", index)
		}
		f, ierr := parseNonNegativeFloatParam(v, 0)
		if ierr != nil {
			return swarmWorker{}, fmt.Errorf("workers[%d].max_cost_usd must be a number", index)
		}
		w.maxCostUSD = f
	}
	if v, present := m["timeout_seconds"]; present {
		n, _, ierr := swarmIntValue(v, "timeout_seconds")
		if ierr != nil {
			return swarmWorker{}, fmt.Errorf("workers[%d].timeout_seconds: %s", index, ierr.Error())
		}
		if n <= 0 || n > maxSwarmTimeoutSeconds {
			return swarmWorker{}, fmt.Errorf("workers[%d].timeout_seconds must be between 1 and %d", index, maxSwarmTimeoutSeconds)
		}
		w.timeoutSeconds = n
		if groupTimeout > 0 && w.timeoutSeconds > groupTimeout {
			w.timeoutSeconds = groupTimeout
		}
	}
	verificationCommand := strings.TrimSpace(defaults.verificationCommand)
	if v, present := m["verification_command"]; present {
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return swarmWorker{}, fmt.Errorf("workers[%d].verification_command must be a non-empty string", index)
		}
		verificationCommand = strings.TrimSpace(s)
	}
	if strings.EqualFold(verificationCommand, "auto") {
		verificationCommand = "auto"
	} else if verificationCommand != "" {
		if reason := CoordinatorVerificationCommandRejection(verificationCommand); reason != "" {
			return swarmWorker{}, fmt.Errorf("workers[%d].verification_command: %s", index, reason)
		}
	}
	w.verificationCommand = verificationCommand
	if v, present := m["isolation"]; present {
		s, ok := v.(string)
		if !ok {
			return swarmWorker{}, fmt.Errorf("workers[%d].isolation must be none, shared, overlay, cell, or vm", index)
		}
		switch strings.TrimSpace(s) {
		case "", overlay.ModeNone, overlay.ModeShared, overlay.ModeOverlay, overlay.ModeCell, overlay.ModeVM:
			w.isolation = strings.TrimSpace(s)
		default:
			return swarmWorker{}, fmt.Errorf("workers[%d].isolation must be none, shared, overlay, cell, or vm", index)
		}
	}
	w.strategy = defaults.strategy
	if v, present := m["strategy"]; present {
		s, ok := v.(string)
		if !ok {
			return swarmWorker{}, fmt.Errorf("workers[%d].strategy must be default or tournament", index)
		}
		trimmed := strings.ToLower(strings.TrimSpace(s))
		switch trimmed {
		case "", "default", "tournament":
			w.strategy = trimmed
		default:
			return swarmWorker{}, fmt.Errorf("workers[%d].strategy must be default or tournament", index)
		}
	}
	w.tournamentN = defaults.tournamentN
	if v, present := m["tournament_n"]; present {
		n, _, ierr := swarmIntValue(v, "tournament_n")
		if ierr != nil || n < 1 || n > 8 {
			return swarmWorker{}, fmt.Errorf("workers[%d].tournament_n must be an integer between 1 and 8", index)
		}
		w.tournamentN = n
	}
	if v, present := m["tournament_models"]; present && v != nil {
		tm, err := swarmStringSlice(v, fmt.Sprintf("workers[%d].tournament_models", index))
		if err != nil {
			return swarmWorker{}, err
		}
		for _, item := range tm {
			if strings.TrimSpace(item) == "" {
				return swarmWorker{}, fmt.Errorf("workers[%d].tournament_models must not contain empty model strings", index)
			}
			w.tournamentModels = append(w.tournamentModels, strings.TrimSpace(item))
		}
	} else if len(defaults.tournamentModels) > 0 {
		w.tournamentModels = append([]string(nil), defaults.tournamentModels...)
	}
	w.verifyMode = defaults.verifyMode
	if v, present := m["verify_mode"]; present {
		s, ok := v.(string)
		if !ok {
			return swarmWorker{}, fmt.Errorf("workers[%d].verify_mode must be standard, adversarial, or batch", index)
		}
		trimmed := strings.ToLower(strings.TrimSpace(s))
		switch trimmed {
		case "", "standard", "adversarial", "batch":
			w.verifyMode = trimmed
		default:
			return swarmWorker{}, fmt.Errorf("workers[%d].verify_mode must be standard, adversarial, or batch", index)
		}
	}
	w.turnWindow = defaults.turnWindow
	if v, present := m["turn_window"]; present {
		n, _, ierr := swarmIntValue(v, "turn_window")
		if ierr != nil || n < 0 {
			return swarmWorker{}, fmt.Errorf("workers[%d].turn_window must be a non-negative integer", index)
		}
		w.turnWindow = n
	}
	if defaults.contextFoldToolCalls != nil {
		cp := *defaults.contextFoldToolCalls
		w.contextFoldToolCalls = &cp
	}
	for _, foldKey := range []string{"fold_tool_calls", "context_fold_tool_calls"} {
		if v, present := m[foldKey]; present && v != nil {
			n, _, ierr := swarmIntValue(v, foldKey)
			if ierr != nil {
				return swarmWorker{}, fmt.Errorf("workers[%d].%s must be an integer", index, foldKey)
			}
			cp := n
			w.contextFoldToolCalls = &cp
		}
	}
	w.onScopeFault = defaults.onScopeFault
	if v, present := m["on_scope_fault"]; present {
		s, ok := v.(string)
		if !ok {
			return swarmWorker{}, fmt.Errorf("workers[%d].on_scope_fault must be fail or escalate", index)
		}
		trimmed := strings.ToLower(strings.TrimSpace(s))
		switch trimmed {
		case "", "fail", "escalate":
			w.onScopeFault = trimmed
		default:
			return swarmWorker{}, fmt.Errorf("workers[%d].on_scope_fault must be fail or escalate", index)
		}
	}
	applySwarmRolePreset(&w)
	return w, nil
}

func (w swarmWorker) params() map[string]any {
	p := map[string]any{
		"initial_task":       w.task,
		"model":              w.model,
		"effort":             w.effort,
		"max_model_requests": w.maxModelRequests,
		"max_tool_calls":     w.maxToolCalls,
		"max_cost_usd":       w.maxCostUSD,
		"timeout_seconds":    w.timeoutSeconds,
		"resources":          w.resources,
	}
	if w.allowedTools != nil {
		tools := w.allowedTools
		if w.verificationCommand != "" && !slices.Contains(tools, "run_verification") {
			tools = append(append([]string(nil), tools...), "run_verification")
		}
		p["allowed_tools"] = tools
	}
	if w.verificationCommand != "" {
		p["verification_command"] = w.verificationCommand
	}
	if w.isolation != "" {
		p["isolation"] = w.isolation
	}
	return p
}

func resolvedWorkerProfile(w swarmWorker) (pkgeusocia.WorkerProfile, bool) {
	if w.profile != "" {
		if prof, ok := pkgeusocia.ResolveWorkerProfile(w.profile); ok {
			return prof, true
		}
	}
	if w.role != "" {
		if prof, ok := pkgeusocia.ResolveWorkerProfile(w.role); ok {
			return prof, true
		}
	}
	return pkgeusocia.WorkerProfile{}, false
}

func workerReceivesReviewDiff(w swarmWorker) bool {
	if prof, ok := resolvedWorkerProfile(w); ok {
		return prof.ReceiveReviewDiff
	}
	return w.role == "review" || w.role == "reviewer"
}

func workerIsWritable(w swarmWorker, economy bool) bool {
	if economy {
		return false
	}
	if prof, ok := resolvedWorkerProfile(w); ok {
		if prof.WriteScope == pkgeusocia.ProfileWriteNone {
			return false
		}
	} else if w.role == "review" || w.role == "reviewer" || w.role == "scout" || w.role == "verifier" || w.role == "recon" || w.role == "auditor" || w.role == "debugger" {
		return false
	}
	return w.allowedTools == nil ||
		slices.Contains(w.allowedTools, "edit_file") ||
		slices.Contains(w.allowedTools, "edit_decl") ||
		slices.Contains(w.allowedTools, "edit_decls") ||
		slices.Contains(w.allowedTools, "write_file") ||
		slices.Contains(w.allowedTools, "apply_patch") ||
		slices.Contains(w.allowedTools, "insert_text") ||
		slices.Contains(w.allowedTools, "delete_lines") ||
		slices.Contains(w.allowedTools, "search_replace")
}

func rustCrateConflictRoot(target string) string {
	cleaned := path.Clean(strings.ReplaceAll(target, "\\", "/"))
	if path.Base(cleaned) == "Cargo.toml" {
		return path.Clean(path.Dir(cleaned))
	}
	for _, marker := range []string{"/src/", "/tests/", "/benches/", "/examples/"} {
		if idx := strings.Index(cleaned, marker); idx >= 0 {
			if idx == 0 {
				return "."
			}
			return path.Clean(cleaned[:idx])
		}
	}
	for _, top := range []string{"src/", "tests/", "benches/", "examples/"} {
		if strings.HasPrefix(cleaned, top) {
			return "."
		}
	}
	return path.Clean(path.Dir(cleaned))
}

func workerBuildPackageConflicts(w swarmWorker, economy bool) (pkgs []string, verifies bool) {
	writable := workerIsWritable(w, economy)
	if !writable {
		return nil, false
	}
	verifies = w.allowedTools == nil || slices.Contains(w.allowedTools, "run_verification") || w.verificationCommand != ""
	seen := make(map[string]bool)
	add := func(key string) {
		if key != "" && !seen[key] {
			seen[key] = true
			pkgs = append(pkgs, key)
		}
	}
	for _, r := range w.resources {
		target := r
		if idx := strings.Index(target, "::decl:"); idx >= 0 {
			target = target[:idx]
		}
		target = strings.ReplaceAll(target, "\\", "/")
		if strings.HasSuffix(target, ".go") {
			add(path.Clean(path.Dir(target)))
			continue
		}
		if strings.HasSuffix(target, ".rs") || path.Base(path.Clean(target)) == "Cargo.toml" {
			add("cargo:" + rustCrateConflictRoot(target))
		}
	}
	sort.Strings(pkgs)
	return pkgs, verifies
}

func workspaceUsesCargo(workDir string, workers []swarmWorker) bool {
	if strings.TrimSpace(workDir) != "" {
		if info, err := os.Stat(filepath.Join(workDir, "Cargo.toml")); err == nil && !info.IsDir() {
			return true
		}
	}
	for _, w := range workers {
		vc := strings.ToLower(strings.TrimSpace(w.verificationCommand))
		if strings.HasPrefix(vc, "cargo ") || vc == "cargo" {
			return true
		}
		for _, r := range w.resources {
			base := r
			if idx := strings.Index(base, "::decl:"); idx >= 0 {
				base = base[:idx]
			}
			base = strings.ReplaceAll(base, "\\", "/")
			if strings.HasSuffix(base, ".rs") || path.Base(path.Clean(base)) == "Cargo.toml" {
				return true
			}
		}
	}
	return false
}

func validateSwarmDAG(workers []swarmWorker) (depIndices [][]int, hasDAG bool, err error) {
	depIndices = make([][]int, len(workers))
	idToIdx := make(map[string]int, len(workers))
	for i, w := range workers {
		if w.id == "" {
			continue
		}
		if _, dup := idToIdx[w.id]; dup {
			return nil, false, fmt.Errorf("workers[%d].id %q is duplicated", i, w.id)
		}
		idToIdx[w.id] = i
	}
	for i, w := range workers {
		for _, depID := range w.dependsOn {
			hasDAG = true
			depIdx, ok := idToIdx[depID]
			if !ok {
				return nil, hasDAG, fmt.Errorf("workers[%d].depends_on references unknown worker id %q", i, depID)
			}
			if depID == w.id {
				return nil, hasDAG, fmt.Errorf("workers[%d].depends_on must not depend on itself (self-dependency)", i)
			}
			depIndices[i] = append(depIndices[i], depIdx)
		}
	}
	if !hasDAG {
		return depIndices, false, nil
	}
	indegree := make([]int, len(workers))
	dependents := make([][]int, len(workers))
	for i, deps := range depIndices {
		indegree[i] = len(deps)
		for _, depIdx := range deps {
			dependents[depIdx] = append(dependents[depIdx], i)
		}
	}
	queue := make([]int, 0, len(workers))
	for i, degree := range indegree {
		if degree == 0 {
			queue = append(queue, i)
		}
	}
	visited := 0
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		visited++
		for _, m := range dependents[n] {
			indegree[m]--
			if indegree[m] == 0 {
				queue = append(queue, m)
			}
		}
	}
	if visited != len(workers) {
		return nil, hasDAG, fmt.Errorf("workers dependency cycle detected")
	}
	return depIndices, true, nil
}

func workerTimeoutBudgetSeconds(w swarmWorker) int {
	retries := 0
	if w.maxRetries != nil && *w.maxRetries > 0 {
		retries = *w.maxRetries
	}
	return w.timeoutSeconds * (1 + retries)
}

func deriveSwarmTimeoutSecondsWithDAG(workers []swarmWorker, concurrency int, economy bool, overlayEnabled bool, depIndices [][]int) int {
	maxWorker := 0
	sumWorkers := 0
	type pkgTimeout struct {
		sum         int
		count       int
		anyVerifies bool
	}
	pkgTimeouts := make(map[string]*pkgTimeout)
	for _, w := range workers {
		budget := workerTimeoutBudgetSeconds(w)
		if budget > maxWorker {
			maxWorker = budget
		}
		sumWorkers += budget
		if !overlayEnabled {
			pkgs, verifies := workerBuildPackageConflicts(w, economy)
			for _, pkg := range pkgs {
				entry, ok := pkgTimeouts[pkg]
				if !ok {
					entry = &pkgTimeout{}
					pkgTimeouts[pkg] = entry
				}
				entry.sum += budget
				entry.count++
				if verifies {
					entry.anyVerifies = true
				}
			}
		}
	}
	var derived int
	if len(workers) <= concurrency {
		derived = maxWorker
	} else if concurrency <= 1 {
		derived = sumWorkers
	} else {
		derived = maxWorker + (sumWorkers-maxWorker+concurrency-1)/concurrency
	}
	pkgTimeoutSum := 0
	for _, entry := range pkgTimeouts {
		if entry.count >= 2 && entry.anyVerifies && entry.sum > pkgTimeoutSum {
			pkgTimeoutSum = entry.sum
		}
	}
	if pkgTimeoutSum > derived {
		derived = pkgTimeoutSum
	}
	if len(depIndices) == len(workers) {
		memo := make([]int, len(workers))
		state := make([]int, len(workers))
		var longest func(int) int
		longest = func(i int) int {
			if state[i] == 2 {
				return memo[i]
			}
			if state[i] == 1 {
				return 0
			}
			state[i] = 1
			best := 0
			for _, depIdx := range depIndices[i] {
				if depIdx < 0 || depIdx >= len(workers) {
					continue
				}
				if v := longest(depIdx); v > best {
					best = v
				}
			}
			memo[i] = workerTimeoutBudgetSeconds(workers[i]) + best
			state[i] = 2
			return memo[i]
		}
		criticalPath := 0
		for i := range workers {
			if v := longest(i); v > criticalPath {
				criticalPath = v
			}
		}
		if criticalPath > derived {
			derived = criticalPath
		}
	}
	if derived < 1 {
		derived = 1
	}
	if derived > maxSwarmTimeoutSeconds {
		derived = maxSwarmTimeoutSeconds
	}
	return derived
}

func (r *swarmRecord) applyRun(run agentcoord.Run) {
	if run.ID != "" {
		r.RunID = run.ID
	}
	if run.State != "" {
		r.State = string(run.State)
	}
	if run.Result.Answer != nil {
		r.Answer = *run.Result.Answer
	}
	if run.Result.Summary != "" {
		r.Summary = run.Result.Summary
	}
	if run.Result.Error != "" {
		r.Error = run.Result.Error
	}
	if len(run.Result.EvidenceRefs) > 0 {
		r.EvidenceRefs = run.Result.EvidenceRefs
	}
	if run.Result.Usage != nil || len(r.RetryHistory) > 0 {
		if len(r.RetryHistory) == 0 {
			r.Usage = run.Result.Usage.Clone()
		} else {
			items := make([]*agentcoord.WorkerUsage, 0, len(r.RetryHistory)+1)
			for _, a := range r.RetryHistory {
				items = append(items, a.Usage)
			}
			items = append(items, run.Result.Usage)
			sum := agentcoord.SumWorkerUsage(items)
			r.Usage = &sum
		}
	}
}

func dedupeSummary(summary, answer string) string {
	ans := strings.TrimSpace(answer)
	if ans == "" {
		return strings.TrimSpace(summary)
	}
	padded := "\n" + strings.TrimSpace(summary) + "\n"
	return strings.TrimSpace(strings.Replace(padded, "\n"+ans+"\n", "\n", 1))
}

// CompactSwarmData returns a model-facing copy of swarm data without mutating input.
// Non-swarm data is returned unchanged. Non-brief removes summary text that
// exactly duplicates the trimmed answer. Brief keeps only index, run_id,
// state and all evidence references per worker.
func CompactSwarmData(data map[string]any, brief bool) map[string]any {
	if data == nil {
		return data
	}
	raw, ok := data["workers"]
	if !ok {
		return data
	}
	switch workers := raw.(type) {
	case []swarmRecord:
		out := maps.Clone(data)
		if brief {
			list := make([]map[string]any, len(workers))
			for i, r := range workers {
				list[i] = briefSwarmWorker(r.Index, r.RunID, r.State, r.EvidenceRefs)
				if r.Usage != nil && (r.Usage.CostKnown || r.Usage.CostUSD > 0) {
					list[i]["cost_usd"] = r.Usage.CostUSD
				}
			}
			out["workers"] = list
			out["compact"] = true
			out["omitted"] = []string{"answer", "summary"}
		} else {
			cp := make([]swarmRecord, len(workers))
			copy(cp, workers)
			for i := range cp {
				cp[i].Summary = dedupeSummary(cp[i].Summary, cp[i].Answer)
			}
			out["workers"] = cp
		}
		return out
	case []any:
		if len(workers) == 0 {
			return data
		}
		for _, item := range workers {
			m, ok := item.(map[string]any)
			if !ok {
				return data
			}
			_, hasIndex := m["index"]
			_, hasState := m["state"]
			_, hasRun := m["run_id"]
			if !hasIndex || (!hasState && !hasRun) {
				return data
			}
		}
		out := maps.Clone(data)
		if brief {
			list := make([]map[string]any, len(workers))
			for i, item := range workers {
				m, _ := item.(map[string]any)
				list[i] = briefSwarmWorker(swarmAnyInt(m["index"]), swarmAnyString(m["run_id"]), swarmAnyString(m["state"]), swarmAnyRefs(m["evidence_refs"]))
				if costUSD, known, ok := swarmAnyCostUSD(m["usage"]); ok && (known || costUSD > 0) {
					list[i]["cost_usd"] = costUSD
				} else if !ok {
					if costUSD, known2, ok2 := swarmAnyCostUSD(m); ok2 && (known2 || costUSD > 0) {
						list[i]["cost_usd"] = costUSD
					}
				}
			}
			out["workers"] = list
			out["compact"] = true
			out["omitted"] = []string{"answer", "summary"}
		} else {
			list := make([]any, len(workers))
			for i, item := range workers {
				m, _ := item.(map[string]any)
				cp := maps.Clone(m)
				if ans := strings.TrimSpace(swarmAnyString(cp["answer"])); ans != "" {
					if sum, ok := cp["summary"].(string); ok {
						if cleaned := dedupeSummary(sum, ans); cleaned == "" {
							delete(cp, "summary")
						} else {
							cp["summary"] = cleaned
						}
					}
				}
				list[i] = cp
			}
			out["workers"] = list
		}
		return out
	}
	return data
}

func swarmAnyString(v any) string { s, _ := v.(string); return s }

func swarmAnyInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case float32:
		return int(n)
	}
	return 0
}

func swarmAnyRefs(v any) []string {
	switch refs := v.(type) {
	case []string:
		return refs
	case []any:
		out := make([]string, 0, len(refs))
		for _, r := range refs {
			if s, ok := r.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func swarmAnyFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	}
	return 0, false
}

func swarmAnyCostUSD(v any) (float64, bool, bool) {
	switch u := v.(type) {
	case *agentcoord.WorkerUsage:
		if u == nil {
			return 0, false, false
		}
		return u.CostUSD, u.CostKnown, true
	case agentcoord.WorkerUsage:
		return u.CostUSD, u.CostKnown, true
	case map[string]any:
		cost, ok := swarmAnyFloat64(u["cost_usd"])
		if !ok {
			return 0, false, false
		}
		known, _ := u["cost_known"].(bool)
		return cost, known, true
	}
	return 0, false, false
}

func briefSwarmWorker(index int, runID, state string, refs []string) map[string]any {
	m := map[string]any{"index": index, "run_id": runID, "state": state}
	if len(refs) > 0 {
		copied := make([]string, len(refs))
		copy(copied, refs)
		m["evidence_refs"] = copied
	}
	return m
}

func cloneSwarmCostPtr(v *float64) *float64 {
	if v == nil {
		return nil
	}
	out := *v
	return &out
}

func buildSwarmCostSummary(records []swarmRecord, total agentcoord.WorkerUsage) SwarmCostSummary {
	workers := make([]WorkerCostSummary, len(records))
	for i, r := range records {
		wc := WorkerCostSummary{Index: r.Index, ID: r.ID, Model: r.Model, Attempts: r.Attempts, CostSource: "unknown"}
		if r.Usage != nil {
			wc.CostUSD = r.Usage.CostUSD
			wc.EstimatedCostUSD = r.Usage.EstimatedCostUSD
			wc.ProviderCostUSD = cloneSwarmCostPtr(r.Usage.ProviderCostUSD)
			wc.CostKnown = r.Usage.CostKnown
			wc.CostSource = r.Usage.CostSource
			if wc.CostSource == "" {
				wc.CostSource = "unknown"
			}
			wc.BilledTo = r.Usage.BilledTo
		}
		workers[i] = wc
	}
	return SwarmCostSummary{
		TotalCostUSD:          total.CostUSD,
		TotalEstimatedCostUSD: total.EstimatedCostUSD,
		TotalProviderCostUSD:  cloneSwarmCostPtr(total.ProviderCostUSD),
		CostKnown:             total.CostKnown,
		CostSource:            total.CostSource,
		BilledTo:              total.BilledTo,
		Workers:               workers,
	}
}

func swarmResult(records []swarmRecord, groupErr string) *Result {
	summary := groupErr
	usage := computeSwarmUsage(records)
	cost := buildSwarmCostSummary(records, usage)
	if groupErr == "" {
		if cost.CostKnown || cost.TotalCostUSD > 0 {
			summary = fmt.Sprintf("swarm completed (%d workers, $%.6f)", len(records), cost.TotalCostUSD)
		} else {
			summary = fmt.Sprintf("swarm completed (%d workers)", len(records))
		}
	}
	return &Result{
		Success:     groupErr == "",
		Error:       groupErr,
		Data:        map[string]any{"workers": records, "usage": usage, "cost": cost},
		DisplayData: map[string]any{"summary": summary},
	}
}

func DispatchSwarm(ctx context.Context, params map[string]any, peers []string, send func(context.Context, string, []byte) ([]byte, error)) (*Result, error) {
	return dispatchSwarm(ctx, params, peers, send, false)
}

func DispatchWritableSwarm(ctx context.Context, params map[string]any, peers []string, send func(context.Context, string, []byte) ([]byte, error)) (*Result, error) {
	return dispatchSwarm(ctx, params, peers, send, true)
}

func dispatchSwarm(ctx context.Context, params map[string]any, peers []string, send func(context.Context, string, []byte) ([]byte, error), allowWrites bool) (*Result, error) {
	if len(peers) == 0 {
		return swarmResult(nil, "peers must be non-empty"), nil
	}
	for _, peer := range peers {
		if strings.TrimSpace(peer) == "" {
			return swarmResult(nil, "peers must be non-empty"), nil
		}
	}
	if send == nil {
		return swarmResult(nil, "send must be non-nil"), nil
	}
	return (&SubagentTool{}).runSwarm(ctx, nil, params, false, peers, send, allowWrites)
}

func expandSwarmSource(params map[string]any, workDir string) (map[string]any, error) {
	if params == nil {
		return nil, nil
	}
	rawEUS, hasEUS := params["eus"]
	rawSource, hasSource := params["source"]
	if (!hasEUS || rawEUS == nil) && (!hasSource || rawSource == nil) {
		return params, nil
	}
	if hasEUS && rawEUS != nil && hasSource && rawSource != nil {
		return nil, fmt.Errorf("specify either eus or source, not both")
	}

	var text string
	allowSunset, _ := params["allow_sunset"].(bool)
	rawParams := params["params"]

	if hasEUS && rawEUS != nil {
		s, ok := rawEUS.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return nil, fmt.Errorf("eus must be a non-empty Eusocia source string")
		}
		text = s
	} else {
		switch src := rawSource.(type) {
		case string:
			if strings.TrimSpace(src) == "" {
				return nil, fmt.Errorf("source must be a non-empty Eusocia source string")
			}
			text = src
		case map[string]any:
			if formatRaw, hasFormat := src["format"]; hasFormat && formatRaw != nil {
				fmtStr, ok := formatRaw.(string)
				format := strings.ToLower(strings.TrimSpace(fmtStr))
				if !ok || format != "eus" {
					return nil, fmt.Errorf("source.format must be \"eus\" (JSON swarm definitions are no longer supported)")
				}
			}
			s, ok := src["text"].(string)
			if !ok || strings.TrimSpace(s) == "" {
				return nil, fmt.Errorf("source.text must be a non-empty string")
			}
			text = s
			if b, ok := src["allow_sunset"].(bool); ok {
				allowSunset = b
			}
			if p, ok := src["params"]; ok && p != nil {
				rawParams = p
			}
		default:
			return nil, fmt.Errorf("source must be an Eusocia source string or object with text")
		}
	}

	eusParams, err := anyMapToEusParams(rawParams)
	if err != nil {
		return nil, fmt.Errorf("eus params: %w", err)
	}
	compiled, err := pkgeusocia.CompileSwarm("inline.eus", []byte(text), pkgeusocia.CompileOptions{
		AllowSunset: allowSunset,
		CheckClaims: true,
		WorkDir:     workDir,
		Params:      eusParams,
	})
	if err != nil {
		return nil, err
	}

	expanded := maps.Clone(compiled.Params)
	if expanded == nil {
		expanded = make(map[string]any)
	}
	for k, v := range params {
		if k == "source" || k == "eus" || k == "allow_sunset" || k == "params" {
			continue
		}
		expanded[k] = v
	}
	return expanded, nil
}

func anyMapToEusParams(raw any) (map[string]eusocia.Value, error) {
	if raw == nil {
		return nil, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("params must be an object")
	}
	if len(m) == 0 {
		return nil, nil
	}
	out := make(map[string]eusocia.Value, len(m))
	for k, v := range m {
		ev, err := anyToEusValue(v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		out[k] = ev
	}
	return out, nil
}

func anyToEusValue(v any) (eusocia.Value, error) {
	switch tv := v.(type) {
	case nil:
		return eusocia.Value{Kind: eusocia.ValueString, String: ""}, nil
	case bool:
		return eusocia.Value{Kind: eusocia.ValueBool, Bool: tv}, nil
	case int:
		return eusocia.Value{Kind: eusocia.ValueInt, Int: int64(tv)}, nil
	case int64:
		return eusocia.Value{Kind: eusocia.ValueInt, Int: tv}, nil
	case float64:
		if math.IsNaN(tv) || math.IsInf(tv, 0) {
			return eusocia.Value{}, fmt.Errorf("non-finite number")
		}
		if tv == math.Trunc(tv) && tv >= float64(math.MinInt64) && tv < float64(math.MaxInt64) {
			return eusocia.Value{Kind: eusocia.ValueInt, Int: int64(tv)}, nil
		}
		return eusocia.Value{Kind: eusocia.ValueDecimal, Decimal: fmt.Sprintf("%g", tv)}, nil
	case json.Number:
		s := tv.String()
		if n, err := tv.Int64(); err == nil {
			return eusocia.Value{Kind: eusocia.ValueInt, Int: n}, nil
		}
		return eusocia.Value{Kind: eusocia.ValueDecimal, Decimal: s}, nil
	case string:
		return eusocia.Value{Kind: eusocia.ValueString, String: tv}, nil
	case []string:
		list := make([]eusocia.Value, len(tv))
		for i, s := range tv {
			list[i] = eusocia.Value{Kind: eusocia.ValueString, String: s}
		}
		return eusocia.Value{Kind: eusocia.ValueList, List: list}, nil
	case []any:
		list := make([]eusocia.Value, 0, len(tv))
		for _, elem := range tv {
			ev, err := anyToEusValue(elem)
			if err != nil {
				return eusocia.Value{}, err
			}
			list = append(list, ev)
		}
		return eusocia.Value{Kind: eusocia.ValueList, List: list}, nil
	case map[string]any:
		m := make(map[string]eusocia.Value, len(tv))
		for k, elem := range tv {
			ev, err := anyToEusValue(elem)
			if err != nil {
				return eusocia.Value{}, err
			}
			m[k] = ev
		}
		return eusocia.Value{Kind: eusocia.ValueMap, Map: m}, nil
	default:
		return eusocia.Value{}, fmt.Errorf("unsupported parameter type %T", v)
	}
}

func (t *SubagentTool) swarm(ctx context.Context, coordinator agentcoord.Coordinator, params map[string]any, userInitiated bool) (*Result, error) {
	return t.runSwarm(ctx, coordinator, params, userInitiated, nil, nil, false)
}

func (t *SubagentTool) runSwarm(ctx context.Context, coordinator agentcoord.Coordinator, params map[string]any, userInitiated bool, peers []string, send func(context.Context, string, []byte) ([]byte, error), allowWrites bool) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var err error
	params, err = expandSwarmSource(params, t.workDir)
	if err != nil {
		return swarmResult(nil, err.Error()), nil
	}
	explicitGroupTimeout := 0
	if v, present := params["timeout_seconds"]; present {
		n, _, err := swarmIntValue(v, "timeout_seconds")
		if err != nil {
			return swarmResult(nil, err.Error()), nil
		}
		if n <= 0 || n > maxSwarmTimeoutSeconds {
			return swarmResult(nil, fmt.Sprintf("timeout_seconds must be between 1 and %d", maxSwarmTimeoutSeconds)), nil
		}
		explicitGroupTimeout = n
	}
	concurrency := defaultSwarmConcurrency
	if v, present := params["max_concurrency"]; present {
		if v == nil {
			return swarmResult(nil, "max_concurrency must be an integer"), nil
		}
		n, _, err := swarmIntValue(v, "max_concurrency")
		if err != nil {
			return swarmResult(nil, err.Error()), nil
		}
		if n < 1 || n > maxSwarmConcurrency {
			return swarmResult(nil, fmt.Sprintf("max_concurrency must be between 1 and %d", maxSwarmConcurrency)), nil
		}
		concurrency = n
	}
	var defaults swarmDefaults
	if v, present := params["model"]; present {
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return swarmResult(nil, "model must be a non-empty string"), nil
		}
		defaults.model = strings.TrimSpace(s)
	}
	if v, present := params["effort"]; present {
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return swarmResult(nil, "effort must be a non-empty string"), nil
		}
		parsed, err := config.ParseReasoningEffort(s)
		if err != nil {
			return swarmResult(nil, fmt.Sprintf("effort: %v", err)), nil
		}
		defaults.effort = parsed
	}
	if v, present := params["profile"]; present {
		s, ok := v.(string)
		if !ok {
			return swarmResult(nil, "profile must be a string"), nil
		}
		trimmed := strings.ToLower(strings.TrimSpace(s))
		if trimmed != "" {
			prof, ok := pkgeusocia.ResolveWorkerProfile(trimmed)
			if !ok {
				return swarmResult(nil, fmt.Sprintf("profile %q is unknown (valid: %s)", s, strings.Join(pkgeusocia.ValidWorkerProfileNames(), ", "))), nil
			}
			defaults.profile = prof.Name
		}
	}
	if v, present := params["strategy"]; present {
		s, ok := v.(string)
		if !ok {
			return swarmResult(nil, "strategy must be default or tournament"), nil
		}
		trimmed := strings.ToLower(strings.TrimSpace(s))
		if trimmed != "" && trimmed != "default" && trimmed != "tournament" {
			return swarmResult(nil, "strategy must be default or tournament"), nil
		}
		defaults.strategy = trimmed
	}
	if v, present := params["tournament_n"]; present {
		n, _, ierr := swarmIntValue(v, "tournament_n")
		if ierr != nil || n < 1 || n > 8 {
			return swarmResult(nil, "tournament_n must be an integer between 1 and 8"), nil
		}
		defaults.tournamentN = n
	}
	if v, present := params["tournament_models"]; present && v != nil {
		tm, terr := swarmStringSlice(v, "tournament_models")
		if terr != nil {
			return swarmResult(nil, terr.Error()), nil
		}
		for _, item := range tm {
			if strings.TrimSpace(item) == "" {
				return swarmResult(nil, "tournament_models must not contain empty strings"), nil
			}
			defaults.tournamentModels = append(defaults.tournamentModels, strings.TrimSpace(item))
		}
	}
	if v, present := params["verify_mode"]; present {
		s, ok := v.(string)
		if !ok {
			return swarmResult(nil, "verify_mode must be standard, adversarial, or batch"), nil
		}
		trimmed := strings.ToLower(strings.TrimSpace(s))
		if trimmed != "" && trimmed != "standard" && trimmed != "adversarial" && trimmed != "batch" {
			return swarmResult(nil, "verify_mode must be standard, adversarial, or batch"), nil
		}
		defaults.verifyMode = trimmed
	}
	if v, present := params["turn_window"]; present {
		n, _, ierr := swarmIntValue(v, "turn_window")
		if ierr != nil || n < 0 {
			return swarmResult(nil, "turn_window must be a non-negative integer"), nil
		}
		defaults.turnWindow = n
	}
	for _, foldKey := range []string{"fold_tool_calls", "context_fold_tool_calls"} {
		if v, present := params[foldKey]; present && v != nil {
			n, _, ierr := swarmIntValue(v, foldKey)
			if ierr != nil {
				return swarmResult(nil, fmt.Sprintf("%s must be an integer", foldKey)), nil
			}
			cp := n
			defaults.contextFoldToolCalls = &cp
		}
	}
	if v, present := params["on_scope_fault"]; present {
		s, ok := v.(string)
		if !ok {
			return swarmResult(nil, "on_scope_fault must be fail or escalate"), nil
		}
		trimmed := strings.ToLower(strings.TrimSpace(s))
		if trimmed != "" && trimmed != "fail" && trimmed != "escalate" {
			return swarmResult(nil, "on_scope_fault must be fail or escalate"), nil
		}
		defaults.onScopeFault = trimmed
	}
	if v, present := params["verification_command"]; present {
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return swarmResult(nil, "verification_command must be a non-empty string"), nil
		}
		trimmed := strings.TrimSpace(s)
		if strings.EqualFold(trimmed, "auto") {
			defaults.verificationCommand = "auto"
		} else {
			if reason := CoordinatorVerificationCommandRejection(trimmed); reason != "" {
				return swarmResult(nil, "verification_command: "+reason), nil
			}
			defaults.verificationCommand = trimmed
		}
	}
	verificationWrapper := ""
	if v, present := params["verification_wrapper"]; present {
		s, ok := v.(string)
		if !ok {
			return swarmResult(nil, "verification_wrapper must be a string"), nil
		}
		trimmed := strings.TrimSpace(s)
		if err := ValidateVerificationWrapper(trimmed); err != nil {
			return swarmResult(nil, fmt.Sprintf("verification_wrapper: %v", err)), nil
		}
		verificationWrapper = trimmed
	} else {
		envVW := strings.TrimSpace(os.Getenv("BUCKLEY_VERIFICATION_WRAPPER"))
		if envVW != "" && ValidateVerificationWrapper(envVW) == nil {
			verificationWrapper = envVW
		}
	}
	executionMode := executionModeAuto
	if v, present := params["execution_mode"]; present {
		s, ok := v.(string)
		if !ok {
			return swarmResult(nil, "execution_mode must be a string"), nil
		}
		parsed, err := normalizeExecutionMode(s)
		if err != nil {
			return swarmResult(nil, err.Error()), nil
		}
		executionMode = parsed
	}
	topIsolation := ""
	if v, present := params["isolation"]; present {
		s, ok := v.(string)
		if !ok {
			return swarmResult(nil, "isolation must be none, shared, overlay, cell, or vm"), nil
		}
		switch strings.TrimSpace(s) {
		case overlay.ModeNone, overlay.ModeShared, overlay.ModeOverlay, overlay.ModeCell, overlay.ModeVM:
			topIsolation = strings.TrimSpace(s)
		default:
			return swarmResult(nil, "isolation must be none, shared, overlay, cell, or vm"), nil
		}
	}
	overlayExplicitTrue := false
	overlayExplicitFalse := false
	if v, present := params["overlay"]; present {
		switch val := v.(type) {
		case bool:
			if val {
				overlayExplicitTrue = true
			} else {
				overlayExplicitFalse = true
			}
		case string:
			if !strings.EqualFold(strings.TrimSpace(val), "auto") {
				return swarmResult(nil, "overlay must be a bool or \"auto\""), nil
			}
		default:
			return swarmResult(nil, "overlay must be a bool or \"auto\""), nil
		}
	}
	if overlayExplicitTrue && (topIsolation == overlay.ModeNone || topIsolation == overlay.ModeShared) {
		return swarmResult(nil, fmt.Sprintf("overlay: true conflicts with isolation: %s", topIsolation)), nil
	}
	if overlayExplicitFalse && (topIsolation == overlay.ModeOverlay || topIsolation == overlay.ModeCell || topIsolation == overlay.ModeVM) {
		return swarmResult(nil, fmt.Sprintf("overlay: false conflicts with isolation: %s", topIsolation)), nil
	}
	economy := false
	if v, present := params["economy"]; present {
		b, ok := v.(bool)
		if !ok {
			return swarmResult(nil, "economy must be a bool"), nil
		}
		economy = b
	}
	hydrateExplicitTrue := false
	hydrateExplicitFalse := false
	if v, present := params["hydrate"]; present {
		switch val := v.(type) {
		case bool:
			if val {
				hydrateExplicitTrue = true
			} else {
				hydrateExplicitFalse = true
			}
		case string:
			if !strings.EqualFold(strings.TrimSpace(val), "auto") {
				return swarmResult(nil, "hydrate must be a bool or \"auto\""), nil
			}
		default:
			return swarmResult(nil, "hydrate must be a bool or \"auto\""), nil
		}
	}
	swarmID := ""
	if v, present := params["swarm_id"]; present {
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return swarmResult(nil, "swarm_id must be a non-empty string"), nil
		}
		if err := validateSwarmID(s); err != nil {
			return swarmResult(nil, err.Error()), nil
		}
		swarmID = strings.TrimSpace(s)
	}
	controlDir := ""
	if v, present := params["control_dir"]; present {
		s, ok := v.(string)
		if !ok {
			return swarmResult(nil, "control_dir must be a string"), nil
		}
		controlDir = strings.TrimSpace(s)
	}
	if v, present := params["handoff"]; present {
		if _, ok := v.(bool); !ok {
			return swarmResult(nil, "handoff must be a bool"), nil
		}
	}
	defaultMaxRetries := 0
	if v, present := params["max_retries"]; present {
		n, _, ierr := swarmIntValue(v, "max_retries")
		if ierr != nil || n < 0 || n > 3 {
			return swarmResult(nil, "max_retries must be between 0 and 3"), nil
		}
		defaultMaxRetries = n
	}
	defaultFallbackModel := ""
	if v, present := params["fallback_model"]; present {
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return swarmResult(nil, "fallback_model must be a non-empty string"), nil
		}
		defaultFallbackModel = strings.TrimSpace(s)
	}
	autoRepair := false
	if v, present := params["auto_repair"]; present {
		b, ok := v.(bool)
		if !ok {
			return swarmResult(nil, "auto_repair must be a bool"), nil
		}
		autoRepair = b
	}
	repairModel := ""
	if v, present := params["repair_model"]; present {
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return swarmResult(nil, "repair_model must be a non-empty string"), nil
		}
		repairModel = strings.TrimSpace(s)
	}
	maxRepairAttempts := 0
	if autoRepair {
		maxRepairAttempts = 1
	}
	if v, present := params["max_repair_attempts"]; present {
		n, _, ierr := swarmIntValue(v, "max_repair_attempts")
		if ierr != nil || n < 0 || n > 2 {
			return swarmResult(nil, "max_repair_attempts must be between 0 and 2"), nil
		}
		maxRepairAttempts = n
	}
	commitPolicy := "all"
	if v, present := params["commit_policy"]; present {
		s, ok := v.(string)
		if !ok {
			return swarmResult(nil, "commit_policy must be all or completed"), nil
		}
		trimmed := strings.ToLower(strings.TrimSpace(s))
		if trimmed != "all" && trimmed != "completed" {
			return swarmResult(nil, "commit_policy must be all or completed"), nil
		}
		commitPolicy = trimmed
	}
	pauseAfterList, err := swarmStringSlice(params["pause_after"], "pause_after")
	if err != nil {
		return swarmResult(nil, err.Error()), nil
	}
	progressEnabled := false
	if v, present := params["progress"]; present {
		b, ok := v.(bool)
		if !ok {
			return swarmResult(nil, "progress must be a bool"), nil
		}
		progressEnabled = b
	}
	autoCommitDefault := os.Getenv("BUCKLEY_SWARM_AUTO_COMMIT") == "1"
	if v, present := params["auto_commit"]; present {
		b, ok := v.(bool)
		if !ok {
			return swarmResult(nil, "auto_commit must be a bool"), nil
		}
		autoCommitDefault = b
	}
	commitPush := false
	if v, present := params["commit_push"]; present {
		b, ok := v.(bool)
		if !ok {
			return swarmResult(nil, "commit_push must be a bool"), nil
		}
		commitPush = b
	}
	dryRun := false
	if v, present := params["dry_run"]; present {
		b, ok := v.(bool)
		if !ok {
			return swarmResult(nil, "dry_run must be a bool"), nil
		}
		dryRun = b
	}
	scratchEnabled := !scratch.IsDisabledByEnv()
	if v, present := params["scratch"]; present {
		b, ok := v.(bool)
		if !ok {
			return swarmResult(nil, "scratch must be a bool"), nil
		}
		scratchEnabled = b && !scratch.IsDisabledByEnv()
	}
	autoContextDefault := false
	if v, present := params["auto_context"]; present {
		switch val := v.(type) {
		case bool:
			autoContextDefault = val
		case string:
			if !strings.EqualFold(strings.TrimSpace(val), "auto") {
				return swarmResult(nil, "auto_context must be a bool or \"auto\""), nil
			}
			autoContextDefault = true
		default:
			return swarmResult(nil, "auto_context must be a bool or \"auto\""), nil
		}
		ac := autoContextDefault
		defaults.autoContext = &ac
	}
	promoteByInitiative := false
	if v, present := params["promote_by_initiative"]; present {
		b, ok := v.(bool)
		if !ok {
			return swarmResult(nil, "promote_by_initiative must be a bool"), nil
		}
		promoteByInitiative = b
	}
	promoteIncremental := false
	if v, present := params["promote_incremental"]; present {
		b, ok := v.(bool)
		if !ok {
			return swarmResult(nil, "promote_incremental must be a bool"), nil
		}
		promoteIncremental = b
	}
	verifyTimeoutSeconds := 0.0
	if v, present := params["verify_timeout_seconds"]; present {
		f, err := swarmFloatValue(v, "verify_timeout_seconds")
		if err != nil {
			return swarmResult(nil, err.Error()), nil
		}
		verifyTimeoutSeconds = f
	}
	autoContinuePartials := false
	autoContinuePartialsSet := false
	if v, present := params["auto_continue_partials"]; present {
		b, ok := v.(bool)
		if !ok {
			return swarmResult(nil, "auto_continue_partials must be a bool"), nil
		}
		autoContinuePartials = b
		autoContinuePartialsSet = true
	}
	maxContinuations := 0
	maxContinuationsSet := false
	if v, present := params["max_continuations"]; present {
		n, _, ierr := swarmIntValue(v, "max_continuations")
		if ierr != nil || n < 0 || n > 3 {
			return swarmResult(nil, "max_continuations must be between 0 and 3"), nil
		}
		maxContinuations = n
		maxContinuationsSet = true
	}
	maxVerifyConcurrency := 0
	maxVerifyConcurrencyExplicit := false
	if v, present := params["max_verify_concurrency"]; present {
		n, _, ierr := swarmIntValue(v, "max_verify_concurrency")
		if ierr != nil || n < 0 {
			return swarmResult(nil, "max_verify_concurrency must be a non-negative integer"), nil
		}
		maxVerifyConcurrency = n
		maxVerifyConcurrencyExplicit = true
	}
	modelPool, err := parseSwarmModelPool(params)
	if err != nil {
		return swarmResult(nil, err.Error()), nil
	}
	adaptivePool := newSwarmModelPool(modelPool)
	elasticWorkerCount := 0
	if ws, ok := params["workers"].([]any); ok {
		elasticWorkerCount = len(ws)
	}
	elasticMinConcurrency, elasticEnabled, elasticErr := parseSwarmElasticParams(params, concurrency, elasticWorkerCount, len(modelPool))
	if elasticErr != nil {
		return swarmResult(nil, elasticErr.Error()), nil
	}
	elasticMinFreeMemMB, memErr := parseSwarmMinFreeMemMB(params, elasticEnabled)
	if memErr != nil {
		return swarmResult(nil, memErr.Error()), nil
	}
	qualityGates, err := parseQualityGates(params)
	if err != nil {
		return swarmResult(nil, err.Error()), nil
	}
	bisectOnVerifyFailure := commitPolicy == "completed" && !(autoRepair && maxRepairAttempts > 0) && !promoteByInitiative && !promoteIncremental
	if v, present := params["bisect_on_verify_failure"]; present {
		b, ok := v.(bool)
		if !ok {
			return swarmResult(nil, "bisect_on_verify_failure must be a bool"), nil
		}
		bisectOnVerifyFailure = b
	}
	allowSelfSpawn := false
	if v, present := params["allow_self_spawn"]; present {
		b, ok := v.(bool)
		if !ok {
			return swarmResult(nil, "allow_self_spawn must be a bool"), nil
		}
		allowSelfSpawn = b
	}
	var resumeSnap *swarmResumeSnapshot
	if rawSnap, present := params["_resume_snapshot"]; present && rawSnap != nil {
		switch s := rawSnap.(type) {
		case swarmResumeSnapshot:
			cp := s
			resumeSnap = &cp
		case *swarmResumeSnapshot:
			resumeSnap = s
		}
	}
	rawWorkers, ok := params["workers"].([]any)
	if !ok || len(rawWorkers) == 0 || len(rawWorkers) > maxSwarmWorkers {
		return swarmResult(nil, fmt.Sprintf("workers must be an array of 1 to %d workers", maxSwarmWorkers)), nil
	}
	rawWorkers, err = mergeSwarmWorkerDefaults(params, rawWorkers)
	if err != nil {
		return swarmResult(nil, err.Error()), nil
	}
	workers := make([]swarmWorker, len(rawWorkers))
	for i, raw := range rawWorkers {
		workerDefaults := defaults
		assignedFromPool := false
		if workerDefaults.model == "" && len(modelPool) > 0 {
			if rawMap, ok := raw.(map[string]any); ok {
				if _, hasModel := rawMap["model"]; !hasModel {
					workerDefaults.model = modelPool[i%len(modelPool)]
					assignedFromPool = true
				}
			} else {
				workerDefaults.model = modelPool[i%len(modelPool)]
				assignedFromPool = true
			}
		}
		w, err := parseSwarmWorker(raw, i, explicitGroupTimeout, workerDefaults)
		if err != nil {
			return swarmResult(nil, err.Error()), nil
		}
		w.fromModelPool = assignedFromPool
		if economy {
			if w.verificationCommand != "" {
				return swarmResult(nil, fmt.Sprintf("workers[%d].verification_command cannot be set when economy is true", i)), nil
			}
			if len(w.allowedTools) > 0 {
				return swarmResult(nil, fmt.Sprintf("workers[%d].allowed_tools must be empty when economy is true", i)), nil
			}
			if w.maxModelRequests > 1 {
				return swarmResult(nil, fmt.Sprintf("workers[%d].max_model_requests must be at most 1 when economy is true", i)), nil
			}
			w.allowedTools = []string{}
			w.maxModelRequests = 1
			if w.effort == "" {
				w.effort = "minimal"
			}
		}
		workers[i] = w
	}
	depIndices, hasDAG, err := validateSwarmDAG(workers)
	if err != nil {
		return swarmResult(nil, err.Error()), nil
	}
	if hasDAG && send != nil {
		return swarmResult(nil, "depends_on is not supported with peer swarms"), nil
	}
	if send == nil && !economy && !autoRepair && topIsolation != overlay.ModeNone && len(workers) > 1 {
		claimWorkers := make([]any, 0, len(workers))
		for idx, w := range workers {
			id := strings.TrimSpace(w.id)
			if id == "" {
				id = fmt.Sprintf("workers[%d]", idx)
			}
			cw := map[string]any{
				"id":         id,
				"profile":    w.profile,
				"role":       w.role,
				"depends_on": w.dependsOn,
				"resources":  w.resources,
			}
			if w.allowedTools != nil {
				cw["allowed_tools"] = w.allowedTools
			}
			claimWorkers = append(claimWorkers, cw)
		}
		if claimDiags := pkgeusocia.CheckClaims(claimWorkers); eusocia.HasErrors(claimDiags) {
			return swarmResult(nil, formatClaimDiagnostics(claimDiags)), nil
		}
	}
	pauseAfterMap := make(map[string]bool, len(pauseAfterList))
	if len(pauseAfterList) > 0 {
		validIDs := make(map[string]bool, len(workers))
		for _, w := range workers {
			if w.id != "" {
				validIDs[w.id] = true
			}
		}
		for _, pid := range pauseAfterList {
			if !validIDs[pid] {
				return swarmResult(nil, fmt.Sprintf("pause_after references unknown worker id %q", pid)), nil
			}
			pauseAfterMap[pid] = true
		}
	}
	if repairModel == "" {
		if defaults.model != "" {
			repairModel = defaults.model
		} else if len(workers) > 0 {
			repairModel = workers[0].model
		}
	}
	t.mu.Lock()
	runner := t.runner
	workDir := t.workDir
	mgr := t.manager
	t.mu.Unlock()
	handoffDefault := !economy && send == nil && strings.TrimSpace(workDir) != ""
	if v, present := params["handoff"]; present {
		b, _ := v.(bool)
		handoffDefault = b
	}
	hydrateDefault := send == nil && strings.TrimSpace(workDir) != ""
	hydrateOutlineOnly := economy && !hydrateExplicitTrue && !hydrateExplicitFalse
	if hydrateExplicitFalse {
		hydrateDefault = false
	}
	if mgr != nil {
		if capVal := mgr.MaxConcurrent(); capVal > 0 {
			concurrency = min(concurrency, capVal)
		}
	}
	concurrency = min(concurrency, len(workers))
	if !maxVerifyConcurrencyExplicit && concurrency >= 2 {
		maxVerifyConcurrency = min(3, max(2, runtime.GOMAXPROCS(0)/6))
	}
	overlayCapable := runner != nil && runner.OverlaySupported()
	if !overlayCapable && coordinator != nil {
		if oc, ok := coordinator.(OverlayCapable); ok {
			overlayCapable = oc.OverlaySupported()
		}
	}
	var overlayEnabled bool
	if overlayExplicitTrue || topIsolation == overlay.ModeOverlay || topIsolation == overlay.ModeCell || topIsolation == overlay.ModeVM {
		overlayEnabled = !economy && send == nil
	} else if overlayExplicitFalse || topIsolation == overlay.ModeNone || topIsolation == overlay.ModeShared {
		overlayEnabled = false
	} else {
		writableClaimed := 0
		for _, w := range workers {
			if workerIsWritable(w, economy) && len(w.resources) > 0 {
				writableClaimed++
			}
		}
		overlayEnabled = !economy && send == nil && overlayCapable && overlay.DetectBwrap() && ((concurrency > 1 && writableClaimed >= 2) || (hasDAG && writableClaimed >= 1))
	}
	if !autoContinuePartialsSet {
		autoContinuePartials = overlayEnabled
	}
	if !maxContinuationsSet && autoContinuePartials {
		maxContinuations = 1
	}
	if topIsolation != "" {
		for i := range workers {
			if workers[i].isolation == "" && workerIsWritable(workers[i], economy) {
				workers[i].isolation = topIsolation
			}
		}
	} else if overlayEnabled {
		for i := range workers {
			if workers[i].isolation == "" && workerIsWritable(workers[i], economy) {
				workers[i].isolation = overlay.ModeOverlay
			}
		}
	}
	groupTimeout := explicitGroupTimeout
	if groupTimeout <= 0 {
		timeoutWorkers := workers
		if defaultMaxRetries > 0 {
			timeoutWorkers = make([]swarmWorker, len(workers))
			copy(timeoutWorkers, workers)
			for i := range timeoutWorkers {
				if timeoutWorkers[i].maxRetries == nil {
					r := defaultMaxRetries
					timeoutWorkers[i].maxRetries = &r
				}
			}
		}
		groupTimeout = deriveSwarmTimeoutSecondsWithDAG(timeoutWorkers, concurrency, economy, overlayEnabled, depIndices)
	}
	if dryRun {
		runnerCmd := ""
		if runner != nil {
			runnerCmd = runner.command
		}
		return &Result{
			Success: true,
			Data: buildSwarmDryRunPreview(
				workDir, workers, depIndices, concurrency, maxVerifyConcurrency,
				overlayEnabled, scratchEnabled, autoContextDefault, promoteByInitiative,
				executionMode, runnerCmd,
			),
		}, nil
	}
	var verifySem chan struct{}
	if maxVerifyConcurrency > 0 {
		verifySem = make(chan struct{}, maxVerifyConcurrency)
	}
	if err := GetDelegationGuard().CheckAndRecordSwarm(len(workers), DelegationCheckOptions{SkipSameToolCooldown: userInitiated}); err != nil {
		return swarmResult(nil, err.Error()), nil
	}
	// Operator abort must also stop verification during the post-worker grace period.
	operatorCtx, abort := context.WithCancel(ctx)
	defer abort()
	waitCtx, cancel := context.WithTimeout(operatorCtx, time.Duration(groupTimeout)*time.Second)
	defer cancel()
	if send != nil {
		return dispatchPeerWorkers(waitCtx, params, workers, concurrency, peers, send, allowWrites), nil
	}
	cargoEnabled := workspaceUsesCargo(workDir, workers)
	egressMode, gatewayAllowlist, gatewayRules, gwCfgErr := parseSwarmGatewayConfig(params, rawWorkers)
	if gwCfgErr != nil {
		return swarmResult(nil, gwCfgErr.Error()), nil
	}
	wantGateway := shouldStartSwarmGateway(egressMode, gatewayAllowlist, gatewayRules)
	var batch *swarmOverlayBatch
	var batchOverlay *overlay.OverlayReceipt
	if runner != nil && (overlayEnabled || wantGateway || cargoEnabled || verificationWrapper != "" || hasDAG || autoRepair || executionMode != executionModeProcess || verifySem != nil) {
		poolSize := max(2, min(4, concurrency))
		if maxVerifyConcurrency > 0 {
			poolSize = maxVerifyConcurrency
		}
		batch = &swarmOverlayBatch{
			verificationWrapper:   verificationWrapper,
			executionMode:         executionMode,
			swarmID:               swarmID,
			workerReceipts:        make(map[string]overlay.OverlayReceipt),
			verifyTmpPool:         make(chan string, poolSize),
			verifySem:             verifySem,
			verifyChildGOMAXPROCS: verifierCPUShare(maxVerifyConcurrency),
		}
		if cargoEnabled {
			batch.cargoTargetPool = make(chan string, poolSize)
		}
		if wantGateway {
			gwDir, err := os.MkdirTemp("", "bky-gw-")
			if err != nil {
				return swarmResult(nil, fmt.Sprintf("create swarm egress gateway dir: %v", err)), nil
			}
			if len(filepath.Join(gwDir, "egress.sock")) > 96 {
				_ = os.RemoveAll(gwDir)
				gwDir, err = os.MkdirTemp("/tmp", "bky-gw-")
				if err != nil {
					return swarmResult(nil, fmt.Sprintf("create short swarm egress gateway dir: %v", err)), nil
				}
			}
			gw, err := sandbox.NewEgressGateway(sandbox.GatewayConfig{Rules: gatewayRules})
			if err != nil {
				_ = os.RemoveAll(gwDir)
				return swarmResult(nil, fmt.Sprintf("configure swarm egress gateway: %v", err)), nil
			}
			sockPath := filepath.Join(gwDir, "egress.sock")
			if err := gw.StartUnix(sockPath); err != nil {
				_ = gw.Close(context.Background())
				_ = os.RemoveAll(gwDir)
				return swarmResult(nil, fmt.Sprintf("start swarm egress gateway: %v", err)), nil
			}
			batch.egressGateway = gw
			batch.egressGatewayDir = gwDir
			batch.gatewaySocket = gw.SocketPath()
			batch.gatewayAllowlist = gatewayAllowlist
		}
		batch.verifyTrain = newSwarmVerifyTrain(workDir, verificationWrapper, verifySem, batch.verifyChildGOMAXPROCS)
		cellOpts := overlay.CellSessionOptions{
			GatewaySocket: batch.gatewaySocket,
			Allowlist:     batch.gatewayAllowlist,
		}
		if topIsolation == overlay.ModeVM {
			cellOpts.MinimumTier = cells.TierDedicatedVM
		}
		batch.verifyTrain.SetCellIsolation(topIsolation == overlay.ModeCell || topIsolation == overlay.ModeVM, cellOpts)
		if (overlayEnabled || autoRepair) && strings.TrimSpace(workDir) != "" {
			rec, err := overlay.NewReconciler(workDir)
			if err != nil {
				batch.cleanupVerifyTmpDirs()
				return swarmResult(nil, err.Error()), nil
			}
			batch.reconciler = rec
		}
		runner.setBatch(batch)
		defer runner.clearBatch(batch)
		defer batch.cleanupVerifyTmpDirs()
	}
	if swarmID == "" && (strings.TrimSpace(workDir) != "" || strings.TrimSpace(controlDir) != "") {
		swarmID = generateSwarmID()
	}
	var progressWriter io.Writer
	if progressEnabled {
		progressWriter = swarmProgressWriterFromContext(ctx)
		if progressWriter == nil {
			progressWriter = os.Stderr
		}
	}
	ctrl, err := newSwarmController(
		swarmID, workDir, controlDir,
		coordinator, batch, waitCtx, abort, progressWriter,
		params, defaults,
		hydrateDefault, handoffDefault, overlayEnabled, economy,
		defaultMaxRetries, defaultFallbackModel, topIsolation, swarmElasticConfig{
			Enabled:            elasticEnabled,
			MinConcurrency:     elasticMinConcurrency,
			MaxConcurrency:     concurrency,
			InitialConcurrency: concurrency,
			Cooldown:           5 * time.Second,
			MinFreeMemMB:       elasticMinFreeMemMB,
		},
		autoCommitDefault, commitPush, commitPolicy, pauseAfterMap,
		workers, depIndices,
	)
	if err != nil {
		return swarmResult(nil, err.Error()), nil
	}
	defer ctrl.close()
	if !scratchEnabled {
		_ = ctrl.SetScratchDisabled(true)
	}
	if batch != nil {
		batch.mu.Lock()
		batch.swarmID = ctrl.swarmID
		batch.scratchNamespace = ctrl.scratchNamespace()
		if scratchEnabled {
			batch.scratchStore = ctrl.scratchStore
		} else {
			batch.scratchStore = nil
		}
		batch.signalFn = func(ctx context.Context, workerID, action, message string, resources []string) (SwarmControlActionResult, error) {
			return ctrl.WorkerSignal(ctx, SwarmWorkerSignalRequest{
				WorkerID:  workerID,
				Action:    action,
				Message:   message,
				Resources: resources,
			})
		}
		if allowSelfSpawn {
			batch.addWorkersFn = ctrl.Add
		}
		batch.mu.Unlock()
	}

	// Restore completed workers & staged overlay changes when resuming.
	if resumeSnap != nil {
		ctrl.mu.Lock()
		var restoredIDs []string
		for _, rec := range resumeSnap.CompletedRecords {
			if rec.Index >= 0 && rec.Index < len(ctrl.workers) && rec.State == string(agentcoord.RunCompleted) {
				ctrl.records[rec.Index] = rec
				ctrl.launched[rec.Index] = true
				ctrl.done[rec.Index] = true
				ctrl.succeeded[rec.Index] = true
				ctrl.removeFromPendingLocked(rec.Index)
				if rec.RunID != "" {
					restoredIDs = append(restoredIDs, rec.RunID)
				}
			}
		}
		ctrl.mu.Unlock()
		if batch != nil && batch.reconciler != nil && len(resumeSnap.StagedChanges) > 0 && len(restoredIDs) > 0 {
			lastID := restoredIDs[len(restoredIDs)-1]
			prevIDs := restoredIDs[:len(restoredIDs)-1]
			_ = batch.reconciler.ImportStagedChanges(lastID, prevIDs, resumeSnap.StagedChanges)
		}
		if partials := loadPersistedPartialOverlays(ctrl.controlDir, ctrl.workers); len(partials) > 0 {
			ctrl.mu.Lock()
			for idx, changes := range partials {
				if idx >= 0 && idx < len(ctrl.workers) && !ctrl.done[idx] {
					ctrl.workerPartialChanges[idx] = mergeOverlayChanges(ctrl.workerPartialChanges[idx], changes)
					ctrl.records[idx].PartialFiles = overlayChangePaths(ctrl.workerPartialChanges[idx])
				}
			}
			ctrl.mu.Unlock()
		}
		ctrl.mu.Lock()
		ctrl.writeStateSnapshotLocked()
		ctrl.mu.Unlock()
	}

	ctrl.emitEvent("swarm.started", "", -1, "", fmt.Sprintf("started %d workers", len(ctrl.workers)), nil)

	receipt := swarmReceiptCallback(ctx)
	emitted := make(map[int]bool, len(workers))
	emitRecord := func(i int) {
		if receipt == nil || emitted[i] {
			return
		}
		emitted[i] = true
		ctrl.mu.Lock()
		rec := ctrl.records[i]
		ctrl.mu.Unlock()
		emitSwarmReceipt(receipt, rec)
	}
	completions := make(chan swarmCompletion, max(64, len(workers)*4))

	var waitErr error
	launchOne := func(i int) bool {
		ctrl.mu.Lock()
		w := ctrl.workers[i]
		if w.pauseBefore {
			w.pauseBefore = false
			ctrl.workers[i] = w
			ctrl.paused = true
			ctrl.pauseReason = "pause_before " + ctrl.workerIDOrIndex(i)
			ctrl.pending = append([]int{i}, ctrl.pending...)
			ctrl.releasePkgsLocked(i)
			snap := ctrl.snapshotLocked()
			reason := ctrl.pauseReason
			label := ctrl.workerIDOrIndex(i)
			ctrl.mu.Unlock()
			ctrl.writeSnapshot(snap)
			ctrl.emitEvent("swarm.paused", label, i, "", reason, nil)
			return false
		}
		if adaptivePool != nil && w.fromModelPool {
			selected := adaptivePool.Select(w.model)
			if selected != "" {
				w.model = selected
				ctrl.workers[i].model = selected
			}
		}
		ctrl.attempts[i]++
		attemptNum := ctrl.attempts[i]
		ctrl.records[i].Attempts = attemptNum
		ctrl.records[i].Model = w.model
		ctrl.attemptStarted[i] = time.Now()
		ctrl.nextToken++
		token := ctrl.nextToken
		ctrl.activeAttemptToken[i] = token
		wantHandoff := handoffDefault
		if w.handoff != nil {
			wantHandoff = *w.handoff
		}
		var depRunIDs []string
		var handoffs []swarmHandoff
		for _, depIdx := range ctrl.depIndices[i] {
			if ctrl.waivedDeps[i][depIdx] {
				continue
			}
			rec := &ctrl.records[depIdx]
			if rec.RunID != "" {
				depRunIDs = append(depRunIDs, rec.RunID)
			}
			if wantHandoff {
				handoffs = append(handoffs, snapshotHandoff(&ctrl.workers[depIdx], rec))
			}
		}
		queued := append([]string(nil), ctrl.queuedUpdates[i]...)
		ctrl.queuedUpdates[i] = nil
		feedback := ctrl.retryFeedback[i]
		ctrl.retryFeedback[i] = ""
		forceRehydrate := ctrl.rehydrateOnLaunch[i]
		ctrl.rehydrateOnLaunch[i] = false
		partialChanges := ctrl.workerPartialChanges[i]
		ctrl.workerPartialChanges[i] = nil
		taskID := "swarm-" + uuid.NewString()
		ctrl.workerTaskIDs[i] = taskID
		workerLabel := ctrl.workerIDOrIndex(i)
		ctrl.mu.Unlock()

		var seedChanges []overlay.FileChange
		if batch != nil && batch.reconciler != nil && len(depRunIDs) > 0 {
			var sErr error
			seedChanges, sErr = batch.reconciler.SeedChangesForWorkers(depRunIDs)
			if sErr != nil {
				ctrl.mu.Lock()
				ctrl.failed[i] = true
				ctrl.done[i] = true
				ctrl.records[i].Error = sErr.Error()
				ctrl.mu.Unlock()
				emitRecord(i)
				return false
			}
		}
		if len(partialChanges) > 0 {
			seedChanges = mergeOverlayChanges(seedChanges, partialChanges)
		}

		applySelfSpawnTools(&w, allowSelfSpawn)
		launchParams := w.params()
		batchVerify := strings.EqualFold(w.verifyMode, "batch") && overlayEnabled && !economy
		resolvedVC := w.verificationCommand
		if batchVerify {
			if batch != nil {
				batch.recordBatchVerifyCommand(resolvedVC)
			}
			delete(launchParams, "verification_command")
			if w.allowedTools != nil {
				filtered := make([]string, 0, len(w.allowedTools))
				for _, tn := range w.allowedTools {
					if tn != "run_verification" {
						filtered = append(filtered, tn)
					}
				}
				launchParams["allowed_tools"] = filtered
			}
		} else if resolvedVC == "auto" {
			resolvedVC = overlay.SuggestVerificationCommand(workDir, w.resources, seedChanges)
			if resolvedVC != "" {
				launchParams["verification_command"] = resolvedVC
				if w.allowedTools != nil && !slices.Contains(w.allowedTools, "run_verification") {
					launchParams["allowed_tools"] = append(append([]string(nil), w.allowedTools...), "run_verification")
				}
			} else {
				delete(launchParams, "verification_command")
				if w.allowedTools != nil {
					launchParams["allowed_tools"] = append([]string(nil), w.allowedTools...)
				}
			}
		}
		if overlayEnabled && workerReceivesReviewDiff(w) && len(seedChanges) > 0 && w.isolation == "" {
			launchParams["isolation"] = overlay.ModeOverlay
		}

		var promptBlocks []string
		wantHydrate := hydrateDefault
		if w.hydrate != nil {
			wantHydrate = *w.hydrate
		}
		if forceRehydrate {
			wantHydrate = true
		}
		wantAutoCtx := autoContextDefault
		if w.autoContext != nil {
			wantAutoCtx = *w.autoContext
		}
		if (wantHydrate || wantAutoCtx) && strings.TrimSpace(workDir) != "" && len(w.resources) > 0 {
			var hydrated string
			if wantAutoCtx {
				hydrated, _ = overlay.PackAutoContext(workDir, w.resources, seedChanges, 24*1024)
			} else {
				hydrateOpts := overlay.HydrateOptions{TaskHint: w.task}
				if hydrateOutlineOnly && w.hydrate == nil {
					hydrateOpts.OutlineOnly = true
					hydrateOpts.MaxBytes = 4096
					hydrateOpts.MaxOutlineSymbols = 30
				}
				hydrated, _ = overlay.HydrateContext(workDir, w.resources, seedChanges, hydrateOpts)
			}
			if hydrated != "" {
				promptBlocks = append(promptBlocks, hydrated)
			}
		}
		if text := buildUpstreamHandoffBlock(handoffs); text != "" {
			promptBlocks = append(promptBlocks, text)
		}
		if workerReceivesReviewDiff(w) {
			promptBlocks = append(promptBlocks, buildReviewContextBlock(seedChanges))
		}
		if len(partialChanges) > 0 {
			if partialBlock := buildResumedPartialBlock(partialChanges); partialBlock != "" {
				promptBlocks = append(promptBlocks, partialBlock)
			}
		}
		if scratchEnabled && ctrl != nil && ctrl.scratchStore != nil {
			if scratchBlock := buildScratchHydrationBlock(waitCtx, ctrl.scratchStore, ctrl.scratchNamespace(), workerLabel, w.task, w.resources, 4096); scratchBlock != "" {
				promptBlocks = append(promptBlocks, scratchBlock)
			}
		}
		if wantHydrate && scratchEnabled && strings.TrimSpace(workDir) != "" {
			if gotchaBlock := buildRepoGotchaHydrationBlock(waitCtx, workDir, w.resources, 4096); gotchaBlock != "" {
				promptBlocks = append(promptBlocks, gotchaBlock)
			}
		}
		if feedback != "" {
			promptBlocks = append(promptBlocks, feedback)
		}
		if len(queued) > 0 {
			promptBlocks = append(promptBlocks, strings.Join(queued, "\n\n"))
		}
		if batchVerify {
			promptBlocks = append(promptBlocks, "Verification mode: batch — do not run go test or other verification commands yourself; focus on your scoped edits and one combined verification pass will validate the wave.")
		}
		promptBlocks = append(promptBlocks, w.task)
		launchParams["initial_task"] = strings.Join(promptBlocks, "\n\n")

		if strings.EqualFold(w.strategy, "tournament") && !economy && overlayEnabled {
			if len(depRunIDs) > 0 {
				launchParams["dependencies"] = depRunIDs
			}
			return launchTournament(
				waitCtx, t, coordinator, runner, batch, ctrl, workDir, i, attemptNum, token,
				w, launchParams, depRunIDs, seedChanges, partialChanges, !scratchEnabled, userInitiated,
				verifySem, defaults.verificationCommand, verificationWrapper, emitRecord, completions,
			)
		}
		if strings.EqualFold(w.verifyMode, "adversarial") && !economy && overlayEnabled {
			if len(depRunIDs) > 0 {
				launchParams["dependencies"] = depRunIDs
			}
			return launchAdversarialPair(
				waitCtx, t, coordinator, runner, batch, ctrl, workDir, i, attemptNum, token,
				w, launchParams, depRunIDs, seedChanges, partialChanges, !scratchEnabled, userInitiated,
				verifySem, defaults.verificationCommand, verificationWrapper, emitRecord, completions,
			)
		}
		if len(w.raceModels) >= 2 && !economy {
			if len(depRunIDs) > 0 {
				launchParams["dependencies"] = depRunIDs
			}
			return launchSpeculativeRace(
				waitCtx, t, coordinator, runner, batch, ctrl, i, attemptNum, token,
				w, launchParams, depRunIDs, seedChanges, partialChanges, !scratchEnabled, userInitiated,
				adaptivePool, emitRecord, completions,
			)
		}

		launchParams["task_id"] = taskID
		if len(depRunIDs) > 0 {
			launchParams["dependencies"] = depRunIDs
		}
		if runner != nil {
			var workerDeadline time.Time
			if dl, ok := waitCtx.Deadline(); ok {
				workerDeadline = dl
			}
			runner.registerWorkerEnv(taskID, buildWorkerEnvExtras(ctrl, w, !scratchEnabled, workerDeadline))
		}
		if batch != nil {
			batch.registerWorkerLaunch(taskID, depRunIDs, seedChanges, partialChanges)
		}
		res, err := t.spawnAdmitted(waitCtx, coordinator, launchParams, userInitiated, true)

		ctrl.mu.Lock()
		if ctrl.activeAttemptToken[i] != token {
			// Superseded (recalled or restarted while spawning).
			var spawnedRunID string
			if res != nil {
				if run, ok := res.Data["run"].(agentcoord.Run); ok {
					spawnedRunID = run.ID
				}
			}
			ctrl.mu.Unlock()
			if spawnedRunID != "" && coordinator != nil {
				_, _ = coordinator.Cancel(context.Background(), spawnedRunID, "superseded by operator control")
			}
			return false
		}
		if err != nil {
			ctrl.failed[i] = true
			ctrl.done[i] = true
			ctrl.records[i].Error = err.Error()
			snap, writeSnap := ctrl.maybeSnapshotLocked(ctrl.paused || ctrl.aborted)
			ctrl.mu.Unlock()
			if writeSnap {
				ctrl.writeSnapshot(snap)
			}
			emitRecord(i)
			return false
		}
		if res != nil {
			if run, ok := res.Data["run"].(agentcoord.Run); ok && run.ID != "" {
				ctrl.records[i].applyRun(run)
				ctrl.launched[i] = true
			}
		}
		if res == nil || !res.Success || !ctrl.launched[i] {
			if res != nil && res.Error != "" && ctrl.records[i].Error == "" {
				ctrl.records[i].Error = res.Error
			}
			if ctrl.records[i].Error == "" && !ctrl.launched[i] {
				if res == nil || !res.Success {
					ctrl.records[i].Error = "spawn failed"
				} else {
					ctrl.records[i].Error = "spawn did not return a run"
				}
			}
			ctrl.failed[i] = true
			ctrl.done[i] = true
			snap, writeSnap := ctrl.maybeSnapshotLocked(ctrl.paused || ctrl.aborted)
			ctrl.mu.Unlock()
			if writeSnap {
				ctrl.writeSnapshot(snap)
			}
			emitRecord(i)
			return false
		}
		runID := ctrl.records[i].RunID
		midSpawnQueued := append([]string(nil), ctrl.queuedUpdates[i]...)
		ctrl.queuedUpdates[i] = nil
		ctrl.running++
		snap, writeSnap := ctrl.maybeSnapshotLocked(ctrl.paused || ctrl.aborted)
		label := ctrl.workerIDOrIndex(i)
		ctrl.mu.Unlock()

		if writeSnap {
			ctrl.writeSnapshot(snap)
		}
		ctrl.emitEvent("worker.launched", label, i, runID, fmt.Sprintf("attempt %d model=%s", attemptNum, w.model), nil)
		for _, queuedMsg := range midSpawnQueued {
			if coordinator != nil {
				_, _ = coordinator.Steer(waitCtx, runID, queuedMsg)
			}
		}

		go func(idx int, rid string, tok uint64) {
			run, werr := coordinator.Wait(waitCtx, rid)
			comp := swarmCompletion{index: idx, token: tok, run: run, err: werr}
			select {
			case completions <- comp:
			default:
				select {
				case completions <- comp:
				case <-waitCtx.Done():
				}
			}
		}(i, runID, token)
		return true
	}

	launch := func(idx int, notify bool) {
		ok := launchOne(idx)
		ctrl.mu.Lock()
		ctrl.launching--
		if !ok {
			ctrl.releasePkgsLocked(idx)
		}
		ctrl.mu.Unlock()
		if notify {
			select {
			case ctrl.launchWake <- struct{}{}:
			default:
			}
		}
	}

	continuationsByWorker := make(map[int]int)
	for {
		ctrl.mu.Lock()
		skipped := ctrl.cascadeSkippedLocked()
		launchLimit := ctrl.scaler.EffectiveLimit()
		var toLaunch []int
		for {
			if ctrl.paused || ctrl.aborted || waitCtx.Err() != nil || (ctrl.running+ctrl.launching) >= launchLimit {
				break
			}
			picked := false
			for pos := 0; pos < len(ctrl.pending) && (ctrl.running+ctrl.launching) < launchLimit; {
				idx := ctrl.pending[pos]
				if !ctrl.canLaunchLocked(idx) {
					pos++
					continue
				}
				ctrl.pending = append(ctrl.pending[:pos], ctrl.pending[pos+1:]...)
				ctrl.acquirePkgsLocked(idx)
				ctrl.launching++
				toLaunch = append(toLaunch, idx)
				picked = true
			}
			if !picked {
				break
			}
		}
		moreSkipped := ctrl.cascadeSkippedLocked()
		skipped = append(skipped, moreSkipped...)
		runningNow := ctrl.running
		launchingNow := ctrl.launching
		pendingLen := len(ctrl.pending)
		pausedNow := ctrl.paused
		abortedNow := ctrl.aborted
		var snap SwarmStateSnapshot
		type skippedEvt struct {
			idx   int
			label string
			err   string
		}
		var skippedEvts []skippedEvt
		if len(skipped) > 0 {
			snap = ctrl.snapshotLocked()
			for _, sidx := range skipped {
				skippedEvts = append(skippedEvts, skippedEvt{idx: sidx, label: ctrl.workerIDOrIndex(sidx), err: ctrl.records[sidx].Error})
			}
		}
		ctrl.mu.Unlock()

		for _, launchIdx := range toLaunch {
			ctrl.mu.Lock()
			lw := ctrl.workers[launchIdx]
			ctrl.mu.Unlock()
			asyncLaunch := !economy && overlayEnabled && (strings.EqualFold(lw.strategy, "tournament") || strings.EqualFold(lw.verifyMode, "adversarial"))
			if asyncLaunch {
				go launch(launchIdx, true)
			} else {
				launch(launchIdx, false)
			}
		}

		if len(toLaunch) > 0 {
			ctrl.mu.Lock()
			runningNow = ctrl.running
			launchingNow = ctrl.launching
			pendingLen = len(ctrl.pending)
			pausedNow = ctrl.paused
			abortedNow = ctrl.aborted
			ctrl.mu.Unlock()
		}

		for _, se := range skippedEvts {
			ctrl.emitEvent("worker.skipped", se.label, se.idx, "", se.err, nil)
			emitRecord(se.idx)
		}
		if len(skipped) > 0 {
			ctrl.writeSnapshot(snap)
		}

		if abortedNow || waitCtx.Err() != nil {
			// Drain any completions that are already finishing (e.g. fast peers
			// or Wait calls unblocked by waitCtx cancellation) before running
			// cleanup Cancel on remaining non-terminal runs.
			if runningNow > 0 || launchingNow > 0 {
				drainTimer := time.NewTimer(50 * time.Millisecond)
			drainLoop:
				for runningNow > 0 || launchingNow > 0 {
					select {
					case <-ctrl.launchWake:
						ctrl.mu.Lock()
						runningNow = ctrl.running
						launchingNow = ctrl.launching
						ctrl.mu.Unlock()
					case c := <-completions:
						ctrl.mu.Lock()
						if c.token == ctrl.activeAttemptToken[c.index] {
							ctrl.running--
							runningNow = ctrl.running
							ctrl.releasePkgsLocked(c.index)
							ctrl.records[c.index].applyRun(c.run)
							if c.run.State.Terminal() {
								ctrl.done[c.index] = true
								if c.run.State == agentcoord.RunCompleted && c.err == nil && ctrl.records[c.index].Error == "" {
									ctrl.succeeded[c.index] = true
								} else {
									ctrl.failed[c.index] = true
								}
							} else {
								werr := c.err
								if werr == nil {
									werr = fmt.Errorf("worker %d wait ended in non-terminal state %q", c.index, c.run.State)
								}
								if waitErr == nil {
									waitErr = werr
								}
								if ctrl.records[c.index].Error == "" {
									ctrl.records[c.index].Error = werr.Error()
								}
							}
						}
						launchingNow = ctrl.launching
						ctrl.mu.Unlock()
					case <-drainTimer.C:
						break drainLoop
					}
				}
				drainTimer.Stop()
			}
			break
		}
		if runningNow == 0 && launchingNow == 0 && (!pausedNow || pendingLen == 0) {
			break
		}

		select {
		case <-ctrl.launchWake:
			continue
		case c := <-completions:
			ctrl.mu.Lock()
			if c.token != ctrl.activeAttemptToken[c.index] {
				ctrl.mu.Unlock()
				continue
			}
			ctrl.running--
			ctrl.releasePkgsLocked(c.index)
			if ctrl.records[c.index].State == "faulted" {
				if c.run.Result.Usage != nil {
					savedState := ctrl.records[c.index].State
					savedErr := ctrl.records[c.index].Error
					ctrl.records[c.index].applyRun(c.run)
					ctrl.records[c.index].State = savedState
					ctrl.records[c.index].Error = savedErr
				}
				ctrl.done[c.index] = true
				ctrl.failed[c.index] = true
				label := ctrl.workerIDOrIndex(c.index)
				snap, writeSnap := ctrl.maybeSnapshotLocked(true)
				ctrl.mu.Unlock()
				if writeSnap {
					ctrl.writeSnapshot(snap)
				}
				if overlayEnabled && c.run.ID != "" {
					releaseCoordinatorClaims(context.Background(), coordinator, c.run.ID, "faulted worker ended")
				}
				ctrl.emitEvent("worker.faulted", label, c.index, c.run.ID, ctrl.records[c.index].Error, nil)
				emitRecord(c.index)
				continue
			}
			if c.winnerModel != "" {
				ctrl.workers[c.index].model = c.winnerModel
				ctrl.records[c.index].Model = c.winnerModel
			}
			if c.winnerTask != "" {
				ctrl.workerTaskIDs[c.index] = c.winnerTask
			}
			ctrl.records[c.index].applyRun(c.run)
			w := ctrl.workers[c.index]
			attempt := ctrl.attempts[c.index]
			lastTaskID := ctrl.workerTaskIDs[c.index]
			durMS := time.Since(ctrl.attemptStarted[c.index]).Milliseconds()
			if batch != nil && c.run.ID != "" {
				batch.mu.Lock()
				if wr, ok := batch.workerReceipts[c.run.ID]; ok {
					wrCopy := wr
					ctrl.records[c.index].Overlay = &wrCopy
				}
				if wm, ok := batch.workerModes[c.run.ID]; ok && wm != "" {
					ctrl.records[c.index].ExecutionMode = wm
				}
				batch.mu.Unlock()
			}
			werr := c.err
			if werr == nil && !c.run.State.Terminal() {
				werr = fmt.Errorf("worker %d wait ended in non-terminal state %q", c.index, c.run.State)
			}
			if werr != nil && ctrl.records[c.index].Error == "" {
				ctrl.records[c.index].Error = werr.Error()
			}

			runOK := c.run.State == agentcoord.RunCompleted && werr == nil && ctrl.records[c.index].Error == ""
			if adaptivePool != nil && !c.raced {
				if runOK {
					adaptivePool.RecordSuccess(ctrl.records[c.index].Model, time.Duration(durMS)*time.Millisecond)
				} else {
					adaptivePool.RecordFailure(ctrl.records[c.index].Model, isSwarmRateLimitError(ctrl.records[c.index].Error))
				}
			}
			readyForScaler := 0
			for _, pendingIdx := range ctrl.pending {
				if ctrl.canLaunchLocked(pendingIdx) {
					readyForScaler++
				}
			}
			scalerErrText := ctrl.records[c.index].Error
			if scalerErrText == "" && c.err != nil {
				scalerErrText = c.err.Error()
			}
			scalerRateLimited := isSwarmRateLimitError(scalerErrText)
			scalerTimedOut := strings.Contains(strings.ToLower(scalerErrText), "timeout") || strings.Contains(strings.ToLower(scalerErrText), "timed out") || strings.Contains(strings.ToLower(scalerErrText), "deadline exceeded")
			scaleChanged, scaleDirection, scaleNewLimit, scaleReason := ctrl.recordCompletionForScaler(runOK, scalerRateLimited, scalerTimedOut, time.Duration(durMS)*time.Millisecond, readyForScaler)
			var capturedPartial []overlay.FileChange
			if runOK {
				ctrl.workerPartialChanges[c.index] = nil
				ctrl.records[c.index].PartialFiles = nil
			} else if batch != nil && lastTaskID != "" {
				if partial := batch.takePartialChanges(lastTaskID); len(partial) > 0 {
					ctrl.workerPartialChanges[c.index] = partial
					ctrl.records[c.index].PartialFiles = overlayChangePaths(partial)
					capturedPartial = partial
				}
			}
			partialLabel := ctrl.workerIDOrIndex(c.index)
			partialControlDir := ctrl.controlDir
			gateEnabled := w.gate != nil && *w.gate
			if !gateEnabled && w.gate == nil {
				if prof, ok := resolvedWorkerProfile(w); ok && prof.DefaultGate {
					gateEnabled = true
				}
			}
			if runOK && gateEnabled {
				passed, gateReason := parseReviewGateVerdict(ctrl.records[c.index].Answer)
				ctrl.records[c.index].GatePassed = &passed
				if !passed {
					runOK = false
					ctrl.records[c.index].State = "failed"
					ctrl.records[c.index].Error = "review gate rejected: " + gateReason
				}
			}

			wantAutoCommit := autoCommitDefault
			if w.autoCommit != nil {
				wantAutoCommit = *w.autoCommit
			}
			ctrl.mu.Unlock()
			if len(capturedPartial) > 0 {
				persistPartialOverlay(partialControlDir, partialLabel, capturedPartial)
			}

			// Non-overlay workers invoke `buckley commit` before marking succeeded & unblocking dependents.
			if runOK && !overlayEnabled && wantAutoCommit && workerIsWritable(w, economy) {
				changedPaths := changedWorkerGitPaths(waitCtx, workDir, w.resources)
				if len(changedPaths) > 0 {
					sha, _, commitErr := runSwarmWorkerCommit(waitCtx, t.command, workDir, w.model, w.effort, changedPaths, commitPush)
					ctrl.mu.Lock()
					if commitErr != nil {
						runOK = false
						ctrl.records[c.index].CommitError = commitErr.Error()
						ctrl.records[c.index].Error = commitErr.Error()
						ctrl.records[c.index].State = "failed"
					} else {
						ctrl.records[c.index].CommitSHA = sha
						ctrl.commits = append(ctrl.commits, swarmCommitSummary{
							WorkerIndex: w.index,
							WorkerID:    w.id,
							RunID:       c.run.ID,
							Model:       w.model,
							CommitSHA:   sha,
							Paths:       changedPaths,
						})
					}
					ctrl.mu.Unlock()
					if commitErr == nil {
						ctrl.emitEvent("worker.committed", ctrl.workerIDOrIndex(c.index), c.index, c.run.ID, sha, map[string]any{"paths": changedPaths})
					}
				}
			}

			ctrl.mu.Lock()
			// Re-verify attempt token wasn't invalidated while running commit.
			if c.token != ctrl.activeAttemptToken[c.index] {
				ctrl.mu.Unlock()
				continue
			}

			maxRetries := defaultMaxRetries
			if w.maxRetries != nil {
				maxRetries = *w.maxRetries
			}
			fallbackModel := defaultFallbackModel
			if w.fallbackModel != "" {
				fallbackModel = w.fallbackModel
			}
			canRetry := !runOK && !ctrl.recalled[c.index] && !ctrl.aborted && waitCtx.Err() == nil && attempt <= maxRetries
			if canRetry {
				var attemptUsage *agentcoord.WorkerUsage
				if c.run.Result.Usage != nil {
					attemptUsage = c.run.Result.Usage.Clone()
				}
				ctrl.records[c.index].RetryHistory = append(ctrl.records[c.index].RetryHistory, swarmAttemptRecord{
					Attempt:    attempt,
					RunID:      ctrl.records[c.index].RunID,
					Model:      ctrl.workers[c.index].model,
					State:      ctrl.records[c.index].State,
					Error:      ctrl.records[c.index].Error,
					DurationMS: durMS,
					Usage:      attemptUsage,
				})
				prevRunID := ctrl.records[c.index].RunID
				ctrl.retryFeedback[c.index] = formatRetryFeedback(attempt, maxRetries, ctrl.records[c.index].Error, ctrl.records[c.index].Summary, ctrl.records[c.index].Answer)
				if fallbackModel != "" {
					ctrl.workers[c.index].model = fallbackModel
					ctrl.records[c.index].Model = fallbackModel
				}
				ctrl.launched[c.index] = false
				ctrl.done[c.index] = false
				ctrl.failed[c.index] = false
				ctrl.records[c.index].Error = ""
				ctrl.records[c.index].CommitError = ""
				ctrl.records[c.index].State = "retrying"
				ctrl.pending = append(ctrl.pending, c.index)
				label := ctrl.workerIDOrIndex(c.index)
				snap, writeSnap := ctrl.maybeSnapshotLocked(ctrl.paused || ctrl.aborted)
				ctrl.mu.Unlock()

				if batch != nil && batch.reconciler != nil && prevRunID != "" {
					batch.reconciler.DiscardWorker(prevRunID)
				}
				releaseCoordinatorClaims(waitCtx, coordinator, prevRunID, "retrying failed worker")
				if writeSnap {
					ctrl.writeSnapshot(snap)
				}
				ctrl.emitEvent("worker.retrying", label, c.index, prevRunID, fmt.Sprintf("retrying after failure (attempt %d/%d)", attempt, maxRetries), nil)
				ctrl.notifyScalerChange(scaleChanged, scaleDirection, scaleNewLimit, scaleReason, c.index, c.run.ID)
				continue
			}
			canContinue := !runOK && !canRetry && !ctrl.recalled[c.index] && !ctrl.aborted && waitCtx.Err() == nil &&
				overlayEnabled && autoContinuePartials && len(capturedPartial) > 0 &&
				isAutoContinueEligibleError(ctrl.records[c.index].Error) &&
				continuationsByWorker[c.index] < maxContinuations
			if canContinue {
				continuationsByWorker[c.index]++
				contAttempt := continuationsByWorker[c.index]
				var attemptUsage *agentcoord.WorkerUsage
				if c.run.Result.Usage != nil {
					attemptUsage = c.run.Result.Usage.Clone()
				}
				ctrl.records[c.index].RetryHistory = append(ctrl.records[c.index].RetryHistory, swarmAttemptRecord{
					Attempt:    attempt,
					RunID:      ctrl.records[c.index].RunID,
					Model:      ctrl.workers[c.index].model,
					State:      ctrl.records[c.index].State,
					Error:      ctrl.records[c.index].Error,
					DurationMS: durMS,
					Usage:      attemptUsage,
				})
				prevRunID := ctrl.records[c.index].RunID
				ctrl.retryFeedback[c.index] = formatPartialContinuationFeedback(contAttempt, maxContinuations, ctrl.records[c.index].Error, ctrl.records[c.index].PartialFiles)
				ctrl.launched[c.index] = false
				ctrl.done[c.index] = false
				ctrl.failed[c.index] = false
				ctrl.records[c.index].Error = ""
				ctrl.records[c.index].CommitError = ""
				ctrl.records[c.index].State = "continuing"
				ctrl.pending = append(ctrl.pending, c.index)
				label := ctrl.workerIDOrIndex(c.index)
				snap, writeSnap := ctrl.maybeSnapshotLocked(ctrl.paused || ctrl.aborted)
				ctrl.mu.Unlock()

				if batch != nil && batch.reconciler != nil && prevRunID != "" {
					batch.reconciler.DiscardWorker(prevRunID)
				}
				releaseCoordinatorClaims(waitCtx, coordinator, prevRunID, "continuing partial worker")
				if writeSnap {
					ctrl.writeSnapshot(snap)
				}
				ctrl.emitEvent("worker.continuing", label, c.index, prevRunID, fmt.Sprintf("continuing from partial overlay (%d/%d)", contAttempt, maxContinuations), map[string]any{"partial_files": overlayChangePaths(capturedPartial)})
				continue
			}

			if c.run.State.Terminal() || !runOK {
				ctrl.done[c.index] = true
			}
			if runOK {
				ctrl.succeeded[c.index] = true
			} else {
				ctrl.failed[c.index] = true
			}
			triggeredPauseAfter := false
			if runOK && w.id != "" && pauseAfterMap[w.id] && len(ctrl.pending) > 0 {
				ctrl.paused = true
				ctrl.pauseReason = "pause_after " + w.id
				triggeredPauseAfter = true
			}
			skippedAfter := ctrl.cascadeSkippedLocked()
			type skippedAfterEvt struct {
				idx   int
				label string
				err   string
			}
			var skippedAfterEvts []skippedAfterEvt
			for _, sidx := range skippedAfter {
				skippedAfterEvts = append(skippedAfterEvts, skippedAfterEvt{idx: sidx, label: ctrl.workerIDOrIndex(sidx), err: ctrl.records[sidx].Error})
			}
			snap, writeSnap := ctrl.maybeSnapshotLocked(triggeredPauseAfter || ctrl.paused || ctrl.aborted)
			label := ctrl.workerIDOrIndex(c.index)
			doneNow := ctrl.done[c.index]
			succeededNow := ctrl.succeeded[c.index]
			errMsg := ctrl.records[c.index].Error
			var workerCostUSD float64
			var hasWorkerCost bool
			if u := ctrl.records[c.index].Usage; u != nil && (u.CostKnown || u.CostUSD > 0) {
				workerCostUSD = u.CostUSD
				hasWorkerCost = true
			}
			ctrl.mu.Unlock()
			ctrl.notifyScalerChange(scaleChanged, scaleDirection, scaleNewLimit, scaleReason, c.index, c.run.ID)

			if doneNow {
				if succeededNow {
					removePartialOverlay(partialControlDir, partialLabel)
				}
				if overlayEnabled && c.run.ID != "" {
					releaseCoordinatorClaims(context.Background(), coordinator, c.run.ID, "overlay worker completed")
				}
				evMsg := "completed"
				var evData map[string]any
				if hasWorkerCost {
					evMsg = fmt.Sprintf("completed (cost=$%.6f)", workerCostUSD)
					evData = map[string]any{"cost_usd": workerCostUSD, "cost": workerCostUSD}
				}
				if runOK {
					ctrl.emitEvent("worker.completed", label, c.index, c.run.ID, evMsg, evData)
				} else {
					failMsg := errMsg
					if hasWorkerCost {
						if failMsg != "" {
							failMsg = fmt.Sprintf("%s (cost=$%.6f)", failMsg, workerCostUSD)
						} else {
							failMsg = fmt.Sprintf("cost=$%.6f", workerCostUSD)
						}
					}
					ctrl.emitEvent("worker.failed", label, c.index, c.run.ID, failMsg, evData)
				}
				emitRecord(c.index)
			}
			if triggeredPauseAfter {
				ctrl.emitEvent("swarm.paused", label, c.index, c.run.ID, "pause_after "+w.id, nil)
			}
			for _, se := range skippedAfterEvts {
				ctrl.emitEvent("worker.skipped", se.label, se.idx, "", se.err, nil)
				emitRecord(se.idx)
			}
			if writeSnap {
				ctrl.writeSnapshot(snap)
			}
			if doneNow && runOK && overlayEnabled && promoteByInitiative && w.initiative != "" {
				batchOverlay = maybePromoteReadyInitiative(waitCtx, workDir, ctrl, batch, verifySem, economy, defaults.verificationCommand, verificationWrapper, w.initiative, batchOverlay)
			} else if doneNow && runOK && overlayEnabled && promoteIncremental && !promoteByInitiative {
				promoteCtx := waitCtx
				var cancelPromote context.CancelFunc
				if operatorCtx.Err() == nil {
					promoteCtx, cancelPromote = context.WithTimeout(operatorCtx, commitVerifyTimeout(verifyTimeoutSeconds, 1))
				}
				batchOverlay = maybePromoteReadyWorker(promoteCtx, workDir, ctrl, batch, verifySem, economy, defaults.verificationCommand, verificationWrapper, c.index, batchOverlay)
				if cancelPromote != nil {
					cancelPromote()
				}
			}

			if werr != nil && !c.run.State.Terminal() {
				if waitErr == nil {
					waitErr = werr
				}
				cancel()
			}
		case <-ctrl.wakeCh:
			continue
		case <-waitCtx.Done():
			continue
		}
	}

	ctrl.mu.Lock()
	for _, i := range ctrl.pending {
		reason := "not started"
		if ctrl.abortReason != "" {
			reason = ctrl.abortReason
		} else if waitErr != nil {
			reason = waitErr.Error()
		} else if waitCtx.Err() != nil {
			reason = waitCtx.Err().Error()
		}
		ctrl.records[i].Error = fmt.Sprintf("worker not started: %s", reason)
	}
	groupErr := ""
	if ctrl.abortReason != "" {
		groupErr = ctrl.abortReason
	} else if waitCtx.Err() != nil || waitErr != nil {
		if waitErr != nil {
			groupErr = waitErr.Error()
		} else {
			groupErr = waitCtx.Err().Error()
		}
	}
	workersCopy := append([]swarmWorker(nil), ctrl.workers...)
	launchedCopy := append([]bool(nil), ctrl.launched...)
	doneCopy := append([]bool(nil), ctrl.done...)
	recordsCopy := make([]swarmRecord, len(ctrl.records))
	copy(recordsCopy, ctrl.records)
	ctrl.mu.Unlock()

	if waitCtx.Err() != nil || waitErr != nil || groupErr != "" {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
		cleanupErrs := make([]error, len(workersCopy))
		var cleanupWG sync.WaitGroup
		for i := range workersCopy {
			if launchedCopy[i] && !doneCopy[i] && recordsCopy[i].RunID != "" {
				cleanupWG.Add(1)
				go func(i int) {
					defer cleanupWG.Done()
					run, err := coordinator.Cancel(cleanupCtx, recordsCopy[i].RunID, "swarm timeout or cancellation")
					ctrl.mu.Lock()
					ctrl.records[i].applyRun(run)
					if err != nil {
						cleanupErrs[i] = err
						if ctrl.records[i].Error == "" {
							ctrl.records[i].Error = err.Error()
						}
						ctrl.mu.Unlock()
						return
					}
					ctrl.mu.Unlock()
					if !run.State.Terminal() {
						waitRun, wErr := coordinator.Wait(cleanupCtx, recordsCopy[i].RunID)
						ctrl.mu.Lock()
						ctrl.records[i].applyRun(waitRun)
						if wErr != nil {
							cleanupErrs[i] = wErr
							if ctrl.records[i].Error == "" {
								ctrl.records[i].Error = wErr.Error()
							}
						}
						ctrl.mu.Unlock()
					}
				}(i)
			}
		}
		cleanupWG.Wait()
		cleanupCancel()
		for i, cerr := range cleanupErrs {
			if cerr != nil {
				groupErr = fmt.Sprintf("%s; cancelling worker %d failed: %s", groupErr, i, cerr)
			}
		}
	}

	ctrl.mu.Lock()
	if groupErr == "" {
		for i := range ctrl.records {
			if ctrl.records[i].Skipped {
				continue
			}
			if ctrl.records[i].Error != "" {
				groupErr = ctrl.records[i].Error
				break
			}
			if ctrl.launched[i] && ctrl.records[i].State != string(agentcoord.RunCompleted) {
				groupErr = fmt.Sprintf("worker %d ended in state %s", i, ctrl.records[i].State)
				break
			}
		}
		if groupErr == "" {
			for i := range ctrl.records {
				if ctrl.records[i].Skipped && ctrl.records[i].Error != "" {
					groupErr = ctrl.records[i].Error
					break
				}
			}
		}
	}
	if batch != nil {
		batch.mu.Lock()
		for i := range ctrl.records {
			if ctrl.records[i].Overlay == nil {
				if wr, ok := batch.workerReceipts[ctrl.records[i].RunID]; ok {
					wrCopy := wr
					ctrl.records[i].Overlay = &wrCopy
				}
			}
		}
		batch.mu.Unlock()
	}
	finalWorkers := append([]swarmWorker(nil), ctrl.workers...)
	finalDepIndices := make([][]int, len(ctrl.depIndices))
	copy(finalDepIndices, ctrl.depIndices)
	finalRecords := make([]swarmRecord, len(ctrl.records))
	copy(finalRecords, ctrl.records)
	finalSucceeded := append([]bool(nil), ctrl.succeeded...)
	ctrl.mu.Unlock()

	var (
		repairRec              *swarmRecord
		qualityGateResults     []overlay.QualityGateResult
		qualityGateMu          sync.Mutex
		gatesEvaluatedInVerify bool
		bisectRes              *overlay.BisectResult
	)
	commitCtx := waitCtx
	var cancelCommit context.CancelFunc
	if operatorCtx.Err() == nil {
		stagedForTimeout := 0
		if batch != nil && batch.reconciler != nil {
			stagedForTimeout = batch.reconciler.StagedWorkerCount()
		}
		vTimeout := commitVerifyTimeout(verifyTimeoutSeconds, stagedForTimeout)
		needFreshCommitCtx := verifyTimeoutSeconds > 0 || waitCtx.Err() != nil
		if dl, ok := waitCtx.Deadline(); ok && time.Until(dl) < vTimeout {
			needFreshCommitCtx = true
		}
		if needFreshCommitCtx {
			commitCtx, cancelCommit = context.WithTimeout(operatorCtx, vTimeout)
			defer cancelCommit()
		}
	}

	if batch != nil && batch.reconciler != nil && (groupErr == "" || commitPolicy == "completed") {
		stagedCount := batch.reconciler.StagedWorkerCount()
		var allowed map[string]bool
		if groupErr != "" {
			allowed = make(map[string]bool)
			eligible := 0
			for i, worker := range finalWorkers {
				if finalRecords[i].RunID != "" && workerIsWritable(worker, economy) {
					allowed[finalRecords[i].RunID] = finalSucceeded[i]
					if finalSucceeded[i] {
						eligible++
					}
				}
			}
			stagedCount = min(stagedCount, eligible)
		}
		if stagedCount > 0 {
			command := batch.resolvedCombinedVerifyCommand(defaults.verificationCommand)
			baseVerifyFn := buildCombinedVerifyFn(workDir, command, verificationWrapper, stagedCount, batch.verifyChildGOMAXPROCS)
			baseVerifyFn = wrapVerifyWithQualityGates(baseVerifyFn, qualityGates, &qualityGateMu, &qualityGateResults, &gatesEvaluatedInVerify)
			verifyFn := wrapVerifyFnWithSemaphore(verifySem, baseVerifyFn)
			var receiptVal overlay.OverlayReceipt
			var commitErr error
			switch {
			case bisectOnVerifyFailure:
				br, err := batch.reconciler.CommitSelectedWithBisect(commitCtx, allowed, verifyFn)
				bisectRes = &br
				receiptVal, commitErr = br.Receipt, err
				if message := ctrl.recordVerificationOutcome(br, finalSucceeded); message != "" {
					if commitErr == nil {
						commitErr = br.VerificationError
					}
					if commitErr != nil {
						commitErr = fmt.Errorf("%s: %w", message, commitErr)
					} else {
						commitErr = fmt.Errorf("%s", message)
					}
				}
			case allowed != nil:
				receiptVal, commitErr = batch.reconciler.CommitSelected(commitCtx, allowed, verifyFn)
			default:
				receiptVal, commitErr = batch.reconciler.CommitBatch(commitCtx, verifyFn)
				if commitErr != nil && autoRepair && maxRepairAttempts > 0 && commitCtx.Err() == nil {
					receiptVal, _, repairRec, commitErr = runCombinedOverlayAutoRepair(
						commitCtx, t, coordinator, batch, ctrl, workDir, repairModel,
						command, verificationWrapper, maxRepairAttempts, receiptVal, commitErr,
					)
				}
			}
			if receiptVal.Backend != "" || len(receiptVal.PromotedFiles) > 0 || len(receiptVal.MergedFiles) > 0 || len(receiptVal.ConflictFiles) > 0 || receiptVal.Patch != "" {
				batchOverlay = mergeOverlayReceipts(batchOverlay, receiptVal)
			}
			if commitErr != nil {
				if groupErr != "" {
					groupErr = fmt.Sprintf("%s; partial commit failed: %v", groupErr, commitErr)
				} else {
					groupErr = fmt.Sprintf("overlay reconcile failed: %v", commitErr)
				}
			}
		}
	}
	if len(qualityGates) > 0 && !gatesEvaluatedInVerify && groupErr == "" {
		resGates, gateErr := overlay.EvaluateQualityGates(commitCtx, workDir, qualityGates)
		qualityGateResults = resGates
		if gateErr != nil {
			groupErr = gateErr.Error()
		}
	}

	// Overlay auto_commit: commit promoted files per succeeded worker (and repair pass) using each worker's own model.
	if overlayEnabled && batchOverlay != nil && len(batchOverlay.PromotedFiles) > 0 && (groupErr == "" || commitPolicy == "completed") {
		commitPlan := attributePromotedFilesForCommit(finalWorkers, finalDepIndices, finalRecords, finalSucceeded, batchOverlay.PromotedFiles, repairRec)
		for _, item := range commitPlan {
			wantCommit := autoCommitDefault
			if item.workerIdx >= 0 && finalWorkers[item.workerIdx].autoCommit != nil {
				wantCommit = *finalWorkers[item.workerIdx].autoCommit
			}
			if !wantCommit {
				continue
			}
			changedPaths := changedWorkerGitPaths(commitCtx, workDir, item.paths)
			if len(changedPaths) == 0 {
				continue
			}
			sha, _, cerr := runSwarmWorkerCommit(commitCtx, t.command, workDir, item.model, item.effort, changedPaths, commitPush)
			ctrl.mu.Lock()
			if item.workerIdx >= 0 && item.workerIdx < len(ctrl.records) {
				if cerr != nil {
					ctrl.records[item.workerIdx].CommitError = cerr.Error()
				} else {
					ctrl.records[item.workerIdx].CommitSHA = sha
				}
			}
			ctrl.commits = append(ctrl.commits, swarmCommitSummary{
				WorkerIndex: item.workerIdx,
				WorkerID:    item.id,
				RunID:       item.runID,
				Model:       item.model,
				CommitSHA:   sha,
				Paths:       changedPaths,
				Error:       errString(cerr),
			})
			ctrl.mu.Unlock()
			if cerr != nil {
				if groupErr == "" {
					groupErr = cerr.Error()
				}
				break
			}
			ctrl.emitEvent("worker.committed", item.id, item.workerIdx, item.runID, sha, map[string]any{"paths": changedPaths})
		}
	}

	ctrl.mu.Lock()
	now := time.Now().UTC()
	ctrl.finishedAt = &now
	ctrl.groupErr = groupErr
	ctrl.batchOverlay = batchOverlay
	finalSnap := ctrl.snapshotLocked()
	finalRecsOut := make([]swarmRecord, len(ctrl.records))
	copy(finalRecsOut, ctrl.records)
	commitsOut := append([]swarmCommitSummary(nil), ctrl.commits...)
	ctrl.mu.Unlock()

	ctrl.writeSnapshot(finalSnap)
	for _, rec := range finalRecsOut {
		releaseCoordinatorClaims(context.Background(), coordinator, rec.RunID, "swarm finished")
	}
	ctrl.writeResumeSnapshot(groupErr)
	swarmUsage := computeSwarmUsage(finalRecsOut)
	swarmCost := buildSwarmCostSummary(finalRecsOut, swarmUsage)
	swarmMsg := groupErr
	swarmData := map[string]any{"success": groupErr == ""}
	if swarmCost.CostKnown || swarmCost.TotalCostUSD > 0 {
		swarmData["cost_usd"] = swarmCost.TotalCostUSD
		swarmData["cost"] = swarmCost.TotalCostUSD
		if swarmMsg != "" {
			swarmMsg = fmt.Sprintf("%s (cost=$%.6f)", swarmMsg, swarmCost.TotalCostUSD)
		} else {
			swarmMsg = fmt.Sprintf("cost=$%.6f", swarmCost.TotalCostUSD)
		}
	}
	ctrl.emitEvent("swarm.completed", "", -1, "", swarmMsg, swarmData)

	for i := range finalRecsOut {
		emitRecord(i)
	}
	res := swarmResult(finalRecsOut, groupErr)
	if swarmID != "" {
		res.Data["swarm_id"] = swarmID
	}
	if ctrl.controlDir != "" {
		res.Data["control_dir"] = ctrl.controlDir
	}
	if batchOverlay != nil {
		res.Data["overlay"] = *batchOverlay
	}
	if len(commitsOut) > 0 {
		res.Data["commits"] = commitsOut
	}
	if len(qualityGateResults) > 0 {
		res.Data["quality_gate_results"] = qualityGateResults
	}
	if len(finalSnap.Faults) > 0 {
		res.Data["faults"] = finalSnap.Faults
	}
	if bisectRes != nil && (len(bisectRes.CulpritWorkers) > 0 || len(bisectRes.BlockedWorkers) > 0) {
		res.Data["bisected"] = bisectRes.Bisected
		if len(bisectRes.BlockedWorkers) > 0 {
			res.Data["blocked_workers"] = bisectRes.BlockedWorkers
		}
		if len(bisectRes.CulpritWorkers) > 0 {
			res.Data["culprit_workers"] = bisectRes.CulpritWorkers
		}
		if len(bisectRes.CommittedWorkers) > 0 {
			res.Data["committed_workers"] = bisectRes.CommittedWorkers
		}
	}
	if batch != nil && batch.verifyTrain != nil {
		if stats := batch.verifyTrain.Stats(); len(stats) > 0 {
			res.Data["verify_train"] = stats
		}
	}
	return res, nil
}

func (c *swarmController) recordVerificationOutcome(br overlay.BisectResult, succeeded []bool) string {
	committed := make(map[string]bool, len(br.CommittedWorkers))
	for _, id := range br.CommittedWorkers {
		committed[id] = true
	}
	excluded := make(map[string]string, len(br.CulpritWorkers)+len(br.BlockedWorkers))
	for _, id := range br.CulpritWorkers {
		excluded[id] = "excluded by combined verification"
	}
	for _, id := range br.BlockedWorkers {
		excluded[id] = "dependency excluded from combined verification"
	}
	c.mu.Lock()
	for i := range c.records {
		rec := &c.records[i]
		if reason, ok := excluded[rec.RunID]; ok {
			rec.State, rec.Error, rec.Promoted = string(agentcoord.RunFailed), reason, false
			if rec.Overlay != nil {
				receipt := *rec.Overlay
				receipt.PromotedFiles = nil
				rec.Overlay = &receipt
			}
			c.succeeded[i], c.failed[i], succeeded[i] = false, true, false
		} else if committed[rec.RunID] {
			rec.Promoted = true
		}
	}
	c.mu.Unlock()
	if len(excluded) == 0 {
		return ""
	}
	msg := "excluded workers: " + strings.Join(slices.Concat(br.CulpritWorkers, br.BlockedWorkers), ", ")
	c.emitEvent("overlay.bisected", "", -1, "", msg, map[string]any{
		"culprit_workers": br.CulpritWorkers, "blocked_workers": br.BlockedWorkers, "committed_workers": br.CommittedWorkers,
	})
	return msg
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func formatClaimDiagnostics(diags []eusocia.Diagnostic) string {
	if len(diags) == 0 {
		return ""
	}
	parts := make([]string, 0, len(diags))
	for _, d := range diags {
		if f := d.Format(); f != "" {
			parts = append(parts, f)
		} else if d.Code != "" {
			parts = append(parts, fmt.Sprintf("[%s] %s", d.Code, d.Message))
		} else {
			parts = append(parts, d.Message)
		}
	}
	return "stage-2 claim barrier failed: " + strings.Join(parts, "; ")
}
