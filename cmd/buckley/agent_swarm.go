package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/history"
	"github.com/oklog/ulid/v2"
	"m31labs.dev/buckley/pkg/config"
	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
	"m31labs.dev/buckley/pkg/graft"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/scratch"
	"m31labs.dev/buckley/pkg/tool"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

const maxSwarmRequestSize = 1 << 20

// validateSwarmEnvelope validates the top-level swarm envelope keys and types;
// the swarm core validates per-worker fields.
func validateSwarmEnvelopeBase(envelope map[string]any) (map[string]any, error) {
	if envelope == nil {
		return nil, fmt.Errorf("swarm request is empty")
	}
	for k := range envelope {
		switch k {
		case "action", "workers", "timeout_seconds", "verify_timeout_seconds", "max_concurrency", "economy", "model", "effort", "profile", "verification_command", "overlay", "hydrate", "isolation", "execution_mode", "verification_wrapper",
			"swarm_id", "scratch_dir", "scratch_namespace", "handoff", "max_retries", "fallback_model", "auto_repair", "repair_model", "max_repair_attempts", "commit_policy", "pause_after", "progress", "auto_commit", "commit_push",
			"worker_defaults", "dry_run", "scratch", "max_verify_concurrency", "model_pool", "promote_by_initiative", "promote_incremental", "auto_context",
			"quality_gates", "bisect_on_verify_failure", "allow_self_spawn", "auto_continue_partials", "max_continuations",
			"strategy", "tournament_n", "tournament_models", "verify_mode", "turn_window", "context_fold_tool_calls", "fold_tool_calls", "on_scope_fault", "min_concurrency", "min_free_mem_mb", "elastic",
			"egress", "gateway_rules", "network_allowlist", "image", "secrets":
		default:
			return nil, fmt.Errorf("swarm request: unknown field %q", k)
		}
	}
	if v, present := envelope["action"]; present {
		action, ok := v.(string)
		if !ok || action != "swarm" {
			return nil, fmt.Errorf("swarm request action must be \"swarm\"")
		}
	}
	rawWorkersVal, present := envelope["workers"]
	if !present || rawWorkersVal == nil {
		return nil, fmt.Errorf("swarm request requires workers")
	}
	var rawWorkers []any
	switch ws := rawWorkersVal.(type) {
	case []any:
		for i, w := range ws {
			if _, ok := w.(map[string]any); !ok {
				return nil, fmt.Errorf("parse swarm request workers: workers[%d] must be an object", i)
			}
		}
		rawWorkers = ws
	case []map[string]any:
		rawWorkers = make([]any, len(ws))
		for i, w := range ws {
			if w == nil {
				return nil, fmt.Errorf("parse swarm request workers: workers[%d] must be an object", i)
			}
			rawWorkers[i] = w
		}
	default:
		return nil, fmt.Errorf("parse swarm request workers: workers must be an array")
	}

	params := map[string]any{
		"action":  "swarm",
		"workers": rawWorkers,
	}
	if v, present := envelope["timeout_seconds"]; present {
		timeout, ok := swarmEnvelopeNumber(v)
		if !ok || math.IsNaN(timeout) || math.IsInf(timeout, 0) || timeout < 0 {
			return nil, fmt.Errorf("parse swarm request timeout_seconds: timeout_seconds must be a finite non-negative number")
		}
		params["timeout_seconds"] = timeout
	}
	if v, present := envelope["verify_timeout_seconds"]; present {
		timeout, ok := swarmEnvelopeNumber(v)
		if !ok || math.IsNaN(timeout) || math.IsInf(timeout, 0) || timeout < 0 {
			return nil, fmt.Errorf("parse swarm request verify_timeout_seconds: verify_timeout_seconds must be a finite non-negative number")
		}
		params["verify_timeout_seconds"] = timeout
	}
	if v, present := envelope["max_concurrency"]; present {
		maxConcurrency, ok := swarmEnvelopeInt(v)
		if !ok || maxConcurrency < 0 {
			return nil, fmt.Errorf("parse swarm request max_concurrency: max_concurrency must be a non-negative integer")
		}
		params["max_concurrency"] = float64(maxConcurrency)
	}
	if v, present := envelope["min_concurrency"]; present {
		minConcurrency, ok := swarmEnvelopeInt(v)
		if !ok || minConcurrency <= 0 {
			return nil, fmt.Errorf("parse swarm request min_concurrency: min_concurrency must be a positive integer")
		}
		if maxV, hasMax := params["max_concurrency"]; hasMax {
			if maxF, okF := maxV.(float64); okF && maxF > 0 && float64(minConcurrency) > maxF {
				return nil, fmt.Errorf("parse swarm request min_concurrency: min_concurrency must not exceed max_concurrency")
			}
		}
		params["min_concurrency"] = minConcurrency
	}
	if v, present := envelope["elastic"]; present {
		switch ev := v.(type) {
		case bool:
			params["elastic"] = ev
		case string:
			if !strings.EqualFold(strings.TrimSpace(ev), "auto") {
				return nil, fmt.Errorf("parse swarm request elastic: elastic must be a boolean or \"auto\"")
			}
			params["elastic"] = "auto"
		default:
			return nil, fmt.Errorf("parse swarm request elastic: elastic must be a boolean or \"auto\"")
		}
	}
	if v, present := envelope["economy"]; present {
		economy, ok := v.(bool)
		if !ok {
			return nil, fmt.Errorf("parse swarm request economy: economy must be a boolean")
		}
		params["economy"] = economy
	}
	if v, present := envelope["model"]; present {
		m, ok := v.(string)
		if !ok || strings.TrimSpace(m) == "" {
			return nil, fmt.Errorf("parse swarm request model: model must be a nonempty string")
		}
		params["model"] = m
	}
	if v, present := envelope["effort"]; present {
		effort, ok := v.(string)
		if !ok || strings.TrimSpace(effort) == "" {
			return nil, fmt.Errorf("parse swarm request effort: effort must be a nonempty string")
		}
		params["effort"] = effort
	}
	if v, present := envelope["profile"]; present {
		pStr, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("parse swarm request profile: profile must be a string")
		}
		trimmed := strings.TrimSpace(pStr)
		if trimmed != "" {
			prof, ok := pkgeusocia.ResolveWorkerProfile(trimmed)
			if !ok {
				return nil, fmt.Errorf("parse swarm request profile: unknown profile %q (valid: %s)", pStr, strings.Join(pkgeusocia.ValidWorkerProfileNames(), ", "))
			}
			params["profile"] = prof.Name
		}
	}
	if v, present := envelope["verification_command"]; present {
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return nil, fmt.Errorf("parse swarm request verification_command: verification_command must be a nonempty string")
		}
		trimmed := strings.TrimSpace(s)
		if strings.EqualFold(trimmed, "auto") {
			params["verification_command"] = "auto"
		} else {
			params["verification_command"] = trimmed
		}
	}
	if v, present := envelope["overlay"]; present {
		switch ov := v.(type) {
		case bool:
			params["overlay"] = ov
		case string:
			if !strings.EqualFold(strings.TrimSpace(ov), "auto") {
				return nil, fmt.Errorf("parse swarm request overlay: overlay must be a boolean or \"auto\"")
			}
			params["overlay"] = "auto"
		default:
			return nil, fmt.Errorf("parse swarm request overlay: overlay must be a boolean or \"auto\"")
		}
	}
	if v, present := envelope["hydrate"]; present {
		switch hv := v.(type) {
		case bool:
			params["hydrate"] = hv
		case string:
			if !strings.EqualFold(strings.TrimSpace(hv), "auto") {
				return nil, fmt.Errorf("parse swarm request hydrate: hydrate must be a boolean or \"auto\"")
			}
			params["hydrate"] = "auto"
		default:
			return nil, fmt.Errorf("parse swarm request hydrate: hydrate must be a boolean or \"auto\"")
		}
	}
	if v, present := envelope["isolation"]; present {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("parse swarm request isolation: isolation must be one of \"none\", \"shared\", \"overlay\", \"cell\", or \"vm\"")
		}
		trimmed := strings.TrimSpace(s)
		switch trimmed {
		case "none", "shared", "overlay", "cell", "vm":
			params["isolation"] = trimmed
		default:
			return nil, fmt.Errorf("parse swarm request isolation: isolation must be one of \"none\", \"shared\", \"overlay\", \"cell\", or \"vm\"")
		}
	}
	if v, present := envelope["execution_mode"]; present {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("parse swarm request execution_mode: execution_mode must be one of \"auto\", \"inproc\", or \"process\"")
		}
		trimmed := strings.ToLower(strings.TrimSpace(s))
		switch trimmed {
		case "auto", "inproc", "process":
			params["execution_mode"] = trimmed
		default:
			return nil, fmt.Errorf("parse swarm request execution_mode: execution_mode must be one of \"auto\", \"inproc\", or \"process\"")
		}
	}
	if v, present := envelope["verification_wrapper"]; present {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("parse swarm request verification_wrapper: verification_wrapper must be a string")
		}
		if err := builtin.ValidateVerificationWrapper(s); err != nil {
			return nil, fmt.Errorf("parse swarm request verification_wrapper: %w", err)
		}
		params["verification_wrapper"] = strings.TrimSpace(s)
	}
	if v, present := envelope["swarm_id"]; present {
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return nil, fmt.Errorf("parse swarm request swarm_id: swarm_id must be a nonempty string")
		}
		params["swarm_id"] = strings.TrimSpace(s)
	}
	for _, optStrKey := range []string{"scratch_dir", "scratch_namespace"} {
		if v, present := envelope[optStrKey]; present {
			s, ok := v.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return nil, fmt.Errorf("parse swarm request %s: %s must be a nonempty string", optStrKey, optStrKey)
			}
			params[optStrKey] = strings.TrimSpace(s)
		}
	}
	for _, boolKey := range []string{"handoff", "auto_repair", "progress", "auto_commit", "commit_push"} {
		if v, present := envelope[boolKey]; present {
			b, ok := v.(bool)
			if !ok {
				return nil, fmt.Errorf("parse swarm request %s: %s must be a boolean", boolKey, boolKey)
			}
			params[boolKey] = b
		}
	}
	for _, intBound := range []struct {
		key string
		max int
	}{
		{"max_retries", 3},
		{"max_repair_attempts", 2},
	} {
		if v, present := envelope[intBound.key]; present {
			n, ok := swarmEnvelopeInt(v)
			if !ok || n < 0 || n > intBound.max {
				return nil, fmt.Errorf("parse swarm request %s: %s must be an integer between 0 and %d", intBound.key, intBound.key, intBound.max)
			}
			params[intBound.key] = n
		}
	}
	for _, strKey := range []string{"fallback_model", "repair_model"} {
		if v, present := envelope[strKey]; present {
			s, ok := v.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return nil, fmt.Errorf("parse swarm request %s: %s must be a nonempty string", strKey, strKey)
			}
			params[strKey] = strings.TrimSpace(s)
		}
	}
	if v, present := envelope["commit_policy"]; present {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("parse swarm request commit_policy: commit_policy must be \"all\" or \"completed\"")
		}
		trimmed := strings.ToLower(strings.TrimSpace(s))
		if trimmed != "all" && trimmed != "completed" {
			return nil, fmt.Errorf("parse swarm request commit_policy: commit_policy must be \"all\" or \"completed\"")
		}
		params["commit_policy"] = trimmed
	}
	if v, present := envelope["pause_after"]; present {
		out, err := swarmEnvelopeStringSlice(v, "pause_after")
		if err != nil {
			return nil, err
		}
		params["pause_after"] = out
	}
	if v, present := envelope["worker_defaults"]; present && v != nil {
		m, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("parse swarm request worker_defaults: worker_defaults must be an object")
		}
		params["worker_defaults"] = m
	}
	for _, bKey := range []string{"dry_run", "scratch", "promote_by_initiative", "promote_incremental", "bisect_on_verify_failure", "allow_self_spawn"} {
		if v, present := envelope[bKey]; present {
			b, ok := v.(bool)
			if !ok {
				return nil, fmt.Errorf("parse swarm request %s: %s must be a boolean", bKey, bKey)
			}
			params[bKey] = b
		}
	}
	if v, present := envelope["quality_gates"]; present && v != nil {
		arr, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("parse swarm request quality_gates: quality_gates must be an array")
		}
		params["quality_gates"] = arr
	}
	if v, present := envelope["max_verify_concurrency"]; present {
		n, ok := swarmEnvelopeInt(v)
		if !ok || n < 0 {
			return nil, fmt.Errorf("parse swarm request max_verify_concurrency: max_verify_concurrency must be a non-negative integer")
		}
		params["max_verify_concurrency"] = n
	}
	if v, present := envelope["model_pool"]; present {
		pool, err := swarmEnvelopeStringSlice(v, "model_pool")
		if err != nil {
			return nil, err
		}
		params["model_pool"] = pool
	}
	if v, present := envelope["auto_context"]; present {
		switch ac := v.(type) {
		case bool:
			params["auto_context"] = ac
		case string:
			if !strings.EqualFold(strings.TrimSpace(ac), "auto") {
				return nil, fmt.Errorf("parse swarm request auto_context: auto_context must be a boolean or \"auto\"")
			}
			params["auto_context"] = "auto"
		default:
			return nil, fmt.Errorf("parse swarm request auto_context: auto_context must be a boolean or \"auto\"")
		}
	}
	if v, present := envelope["strategy"]; present {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("parse swarm request strategy: strategy must be \"single\" or \"tournament\"")
		}
		trimmed := strings.ToLower(strings.TrimSpace(s))
		if trimmed != "single" && trimmed != "tournament" {
			return nil, fmt.Errorf("parse swarm request strategy: strategy must be \"single\" or \"tournament\"")
		}
		params["strategy"] = trimmed
	}
	if v, present := envelope["tournament_n"]; present {
		n, ok := swarmEnvelopeInt(v)
		if !ok || n < 0 || n > 5 {
			return nil, fmt.Errorf("parse swarm request tournament_n: tournament_n must be an integer between 0 and 5")
		}
		params["tournament_n"] = n
	}
	if v, present := envelope["tournament_models"]; present {
		models, err := swarmEnvelopeStringSlice(v, "tournament_models")
		if err != nil {
			return nil, err
		}
		params["tournament_models"] = models
	}
	if v, present := envelope["verify_mode"]; present {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("parse swarm request verify_mode: verify_mode must be \"standard\", \"adversarial\", or \"batch\"")
		}
		trimmed := strings.ToLower(strings.TrimSpace(s))
		if trimmed != "standard" && trimmed != "adversarial" && trimmed != "batch" {
			return nil, fmt.Errorf("parse swarm request verify_mode: verify_mode must be \"standard\", \"adversarial\", or \"batch\"")
		}
		params["verify_mode"] = trimmed
	}
	for _, intKey := range []string{"turn_window", "context_fold_tool_calls"} {
		if v, present := envelope[intKey]; present {
			n, ok := swarmEnvelopeInt(v)
			if !ok || n < 0 {
				return nil, fmt.Errorf("parse swarm request %s: %s must be a non-negative integer", intKey, intKey)
			}
			params[intKey] = n
		}
	}
	if v, present := envelope["fold_tool_calls"]; present {
		n, ok := swarmEnvelopeInt(v)
		if !ok || n < 0 {
			return nil, fmt.Errorf("parse swarm request fold_tool_calls: fold_tool_calls must be a non-negative integer")
		}
		if _, hasFold := params["context_fold_tool_calls"]; !hasFold {
			params["context_fold_tool_calls"] = n
		}
	}
	if v, present := envelope["on_scope_fault"]; present {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("parse swarm request on_scope_fault: on_scope_fault must be \"fail\" or \"escalate\"")
		}
		trimmed := strings.ToLower(strings.TrimSpace(s))
		if trimmed != "fail" && trimmed != "escalate" {
			return nil, fmt.Errorf("parse swarm request on_scope_fault: on_scope_fault must be \"fail\" or \"escalate\"")
		}
		params["on_scope_fault"] = trimmed
	}
	if v, present := envelope["egress"]; present && v != nil {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("parse swarm request egress: egress must be one of none, deny, gateway, or host")
		}
		trimmed := strings.ToLower(strings.TrimSpace(s))
		switch trimmed {
		case "", "none", "deny", "gateway", "host":
			params["egress"] = trimmed
		default:
			return nil, fmt.Errorf("parse swarm request egress: egress must be one of none, deny, gateway, or host")
		}
	}
	if v, present := envelope["network_allowlist"]; present && v != nil {
		allowlist, err := swarmEnvelopeStringSlice(v, "network_allowlist")
		if err != nil {
			return nil, err
		}
		params["network_allowlist"] = allowlist
	}
	if v, present := envelope["gateway_rules"]; present && v != nil {
		switch rules := v.(type) {
		case []any:
			for i, item := range rules {
				if _, ok := item.(map[string]any); !ok {
					return nil, fmt.Errorf("parse swarm request gateway_rules: gateway_rules[%d] must be an object", i)
				}
			}
			params["gateway_rules"] = rules
		case []map[string]any:
			out := make([]any, len(rules))
			for i, item := range rules {
				out[i] = item
			}
			params["gateway_rules"] = out
		default:
			return nil, fmt.Errorf("parse swarm request gateway_rules: gateway_rules must be an array of objects")
		}
	}
	if v, present := envelope["image"]; present && v != nil {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("parse swarm request image: image must be a string")
		}
		params["image"] = strings.TrimSpace(s)
	}
	if v, present := envelope["secrets"]; present && v != nil {
		secrets, err := swarmEnvelopeStringSlice(v, "secrets")
		if err != nil {
			return nil, err
		}
		params["secrets"] = secrets
	}
	return params, nil
}

func emitSwarmResult(result *builtin.Result, compact bool, execErr error) error {
	if result != nil {
		if compact {
			result.Data = builtin.CompactSwarmData(result.Data, false)
		}
		if encErr := json.NewEncoder(os.Stdout).Encode(result); encErr != nil {
			return fmt.Errorf("encode swarm result: %w", encErr)
		}
	}
	if execErr != nil {
		return fmt.Errorf("run swarm: %w", execErr)
	}
	if result == nil {
		return fmt.Errorf("run swarm: empty result")
	}
	if !result.Success {
		if result.Error != "" {
			return fmt.Errorf("run swarm: %s", result.Error)
		}
		return fmt.Errorf("run swarm failed")
	}
	return nil
}

func runAgentSwarm(args []string) error {
	if len(args) > 0 && isSwarmControlSubcommand(args[0]) {
		return runAgentSwarmControlSubcommand(args[0], args[1:])
	}
	for idx, arg := range args {
		if arg == "--plan" {
			workDir, err := os.Getwd()
			if err != nil {
				return fmt.Errorf("get working directory: %w", err)
			}
			planArgs := make([]string, 0, len(args)-1)
			planArgs = append(planArgs, args[:idx]...)
			planArgs = append(planArgs, args[idx+1:]...)
			return runSwarmCtlPlan(workDir, planArgs)
		}
	}
	compact := false
	entities := ""
	entitiesSet := false
	var tailnetPeers []string
	tailnetWrite := false
	tailnetBalance := false
	tailnetReceipts := false
	recordSwarm := ""
	recordSet := false
	recoverSwarm := ""
	recoverSet := false
	overlaySet := false
	noOverlaySet := false
	hydrateTrue := false
	hydrateFalse := false
	elasticTrue := false
	elasticFalse := false
	elasticAuto := false
	isolation := ""
	isolationSet := false
	executionMode := ""
	executionModeSet := false
	verificationWrapper := ""
	verificationWrapperSet := false
	swarmID := ""
	swarmIDSet := false
	detachSet := false
	detachedChild := false
	resumeID := ""
	resumeSet := false
	progressSet := false
	autoRepairSet := false
	repairModel := ""
	repairModelSet := false
	commitPolicy := ""
	commitPolicySet := false
	maxRetries := 0
	maxRetriesSet := false
	fallbackModel := ""
	fallbackModelSet := false
	noHandoffSet := false
	autoCommitTrue := false
	autoCommitFalse := false
	autoContinuePartialsTrue := false
	autoContinuePartialsFalse := false
	maxContinuations := 0
	maxContinuationsSet := false
	commitPushSet := false
	dryRunSet := false
	noScratchSet := false
	profile := ""
	profileSet := false
	maxConcurrency := 0
	maxConcurrencySet := false
	minConcurrency := 0
	minConcurrencySet := false
	maxVerifyConcurrency := 0
	maxVerifyConcurrencySet := false
	promoteByInitiativeSet := false
	verifyTimeoutSeconds := float64(0)
	verifyTimeoutSecondsSet := false
	promoteIncrementalSet := false

	receiveHead := ""
	receiveSet := false
	fileSet := false
	file := "-"
	var rawParams []string
	allowSunset := false
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--file":
			if i+1 >= len(args) {
				return fmt.Errorf("usage: buckley agent swarm --file PATH")
			}
			fileSet = true
			i++
			file = args[i]
		case strings.HasPrefix(args[i], "--file="):
			fileSet = true
			file = strings.TrimPrefix(args[i], "--file=")
		case args[i] == "--entities":
			if entitiesSet {
				return fmt.Errorf("duplicate --entities flag")
			}
			if i+1 >= len(args) || args[i+1] == "" {
				return fmt.Errorf("usage: buckley agent swarm --entities PATH")
			}
			entitiesSet = true
			i++
			entities = args[i]
		case strings.HasPrefix(args[i], "--entities="):
			if entitiesSet {
				return fmt.Errorf("duplicate --entities flag")
			}
			entitiesSet = true
			entities = strings.TrimPrefix(args[i], "--entities=")
			if entities == "" {
				return fmt.Errorf("usage: buckley agent swarm --entities PATH")
			}
		case args[i] == "--tailnet":
			if i+1 >= len(args) || args[i+1] == "" {
				return fmt.Errorf("usage: buckley agent swarm --tailnet [user@]node:/absolute/checkout")
			}
			i++
			tailnetPeers = append(tailnetPeers, args[i])
		case strings.HasPrefix(args[i], "--tailnet="):
			v := strings.TrimPrefix(args[i], "--tailnet=")
			if v == "" {
				return fmt.Errorf("usage: buckley agent swarm --tailnet [user@]node:/absolute/checkout")
			}
			tailnetPeers = append(tailnetPeers, v)
		case args[i] == "--tailnet-write":
			if tailnetWrite {
				return fmt.Errorf("duplicate --tailnet-write flag")
			}
			tailnetWrite = true
		case args[i] == "--tailnet-balance":
			if tailnetBalance {
				return fmt.Errorf("duplicate --tailnet-balance flag")
			}
			tailnetBalance = true
		case args[i] == "--tailnet-receipts":
			if tailnetReceipts {
				return fmt.Errorf("duplicate --tailnet-receipts flag")
			}
			tailnetReceipts = true
		case strings.HasPrefix(args[i], "--record-swarm="):
			if recordSet {
				return fmt.Errorf("duplicate --record-swarm flag")
			}
			recordSet = true
			recordSwarm = strings.TrimPrefix(args[i], "--record-swarm=")
			if recordSwarm == "" {
				return fmt.Errorf("usage: buckley agent swarm --record-swarm=ID")
			}
		case strings.HasPrefix(args[i], "--recover-swarm="):
			if recoverSet {
				return fmt.Errorf("duplicate --recover-swarm flag")
			}
			recoverSet = true
			recoverSwarm = strings.TrimPrefix(args[i], "--recover-swarm=")
			if recoverSwarm == "" {
				return fmt.Errorf("usage: buckley agent swarm --recover-swarm=ID")
			}
		case strings.HasPrefix(args[i], "--receive-writes="):
			if receiveSet {
				return fmt.Errorf("duplicate --receive-writes flag")
			}
			receiveSet = true
			receiveHead = strings.TrimPrefix(args[i], "--receive-writes=")
		case args[i] == "--overlay":
			overlaySet = true
		case args[i] == "--no-overlay":
			noOverlaySet = true
		case args[i] == "--hydrate":
			hydrateTrue = true
		case args[i] == "--no-hydrate":
			hydrateFalse = true
		case args[i] == "--elastic":
			elasticTrue = true
		case args[i] == "--no-elastic":
			elasticFalse = true
		case strings.HasPrefix(args[i], "--elastic="):
			raw := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(args[i], "--elastic=")))
			switch raw {
			case "true":
				elasticTrue = true
			case "false":
				elasticFalse = true
			case "auto":
				elasticAuto = true
			default:
				return fmt.Errorf("invalid --elastic %q: must be true, false, or \"auto\"", raw)
			}
		case args[i] == "--isolation":
			if isolationSet {
				return fmt.Errorf("duplicate --isolation flag")
			}
			if i+1 >= len(args) || args[i+1] == "" {
				return fmt.Errorf("usage: buckley agent swarm --isolation MODE")
			}
			isolationSet = true
			i++
			isolation = strings.TrimSpace(args[i])
			if isolation != "none" && isolation != "shared" && isolation != "overlay" && isolation != "cell" && isolation != "vm" {
				return fmt.Errorf("invalid --isolation %q: must be none, shared, overlay, cell, or vm", args[i])
			}
		case strings.HasPrefix(args[i], "--isolation="):
			if isolationSet {
				return fmt.Errorf("duplicate --isolation flag")
			}
			isolationSet = true
			isolation = strings.TrimSpace(strings.TrimPrefix(args[i], "--isolation="))
			if isolation != "none" && isolation != "shared" && isolation != "overlay" && isolation != "cell" && isolation != "vm" {
				return fmt.Errorf("invalid --isolation %q: must be none, shared, overlay, cell, or vm", isolation)
			}
		case args[i] == "--execution-mode":
			if executionModeSet {
				return fmt.Errorf("duplicate --execution-mode flag")
			}
			if i+1 >= len(args) || args[i+1] == "" {
				return fmt.Errorf("usage: buckley agent swarm --execution-mode MODE")
			}
			executionModeSet = true
			i++
			executionMode = strings.ToLower(strings.TrimSpace(args[i]))
			if executionMode != "auto" && executionMode != "inproc" && executionMode != "process" {
				return fmt.Errorf("invalid --execution-mode %q: must be auto, inproc, or process", args[i])
			}
		case strings.HasPrefix(args[i], "--execution-mode="):
			if executionModeSet {
				return fmt.Errorf("duplicate --execution-mode flag")
			}
			executionModeSet = true
			executionMode = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(args[i], "--execution-mode=")))
			if executionMode != "auto" && executionMode != "inproc" && executionMode != "process" {
				return fmt.Errorf("invalid --execution-mode %q: must be auto, inproc, or process", executionMode)
			}
		case args[i] == "--verification-wrapper":
			if verificationWrapperSet {
				return fmt.Errorf("duplicate --verification-wrapper flag")
			}
			if i+1 >= len(args) || args[i+1] == "" {
				return fmt.Errorf("usage: buckley agent swarm --verification-wrapper WRAPPER")
			}
			verificationWrapperSet = true
			i++
			verificationWrapper = args[i]
			if err := builtin.ValidateVerificationWrapper(verificationWrapper); err != nil {
				return fmt.Errorf("invalid --verification-wrapper %q: %w", verificationWrapper, err)
			}
		case strings.HasPrefix(args[i], "--verification-wrapper="):
			if verificationWrapperSet {
				return fmt.Errorf("duplicate --verification-wrapper flag")
			}
			verificationWrapperSet = true
			verificationWrapper = strings.TrimPrefix(args[i], "--verification-wrapper=")
			if err := builtin.ValidateVerificationWrapper(verificationWrapper); err != nil {
				return fmt.Errorf("invalid --verification-wrapper %q: %w", verificationWrapper, err)
			}
		case args[i] == "--compact":
			compact = true
		case args[i] == "--swarm-id":
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" {
				return fmt.Errorf("usage: buckley agent swarm --swarm-id ID")
			}
			i++
			swarmID = strings.TrimSpace(args[i])
			swarmIDSet = true
		case strings.HasPrefix(args[i], "--swarm-id="):
			swarmID = strings.TrimSpace(strings.TrimPrefix(args[i], "--swarm-id="))
			if swarmID == "" {
				return fmt.Errorf("usage: buckley agent swarm --swarm-id ID")
			}
			swarmIDSet = true
		case args[i] == "--detach":
			detachSet = true
		case args[i] == "--detached-child":
			detachedChild = true
		case args[i] == "--resume":
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" {
				return fmt.Errorf("usage: buckley agent swarm --resume SWARM_ID")
			}
			i++
			resumeID = strings.TrimSpace(args[i])
			resumeSet = true
		case strings.HasPrefix(args[i], "--resume="):
			resumeID = strings.TrimSpace(strings.TrimPrefix(args[i], "--resume="))
			if resumeID == "" {
				return fmt.Errorf("usage: buckley agent swarm --resume SWARM_ID")
			}
			resumeSet = true
		case args[i] == "--progress":
			progressSet = true
		case args[i] == "--auto-repair":
			autoRepairSet = true
		case args[i] == "--repair-model":
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" {
				return fmt.Errorf("usage: buckley agent swarm --repair-model MODEL")
			}
			i++
			repairModel = strings.TrimSpace(args[i])
			repairModelSet = true
		case strings.HasPrefix(args[i], "--repair-model="):
			repairModel = strings.TrimSpace(strings.TrimPrefix(args[i], "--repair-model="))
			if repairModel == "" {
				return fmt.Errorf("usage: buckley agent swarm --repair-model MODEL")
			}
			repairModelSet = true
		case args[i] == "--commit-policy":
			if i+1 >= len(args) {
				return fmt.Errorf("usage: buckley agent swarm --commit-policy all|completed")
			}
			i++
			commitPolicy = strings.ToLower(strings.TrimSpace(args[i]))
			if commitPolicy != "all" && commitPolicy != "completed" {
				return fmt.Errorf("invalid --commit-policy %q: must be all or completed", args[i])
			}
			commitPolicySet = true
		case strings.HasPrefix(args[i], "--commit-policy="):
			commitPolicy = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(args[i], "--commit-policy=")))
			if commitPolicy != "all" && commitPolicy != "completed" {
				return fmt.Errorf("invalid --commit-policy %q: must be all or completed", commitPolicy)
			}
			commitPolicySet = true
		case args[i] == "--max-continuations":
			if maxContinuationsSet {
				return fmt.Errorf("duplicate --max-continuations flag")
			}
			if i+1 >= len(args) {
				return fmt.Errorf("usage: buckley agent swarm --max-continuations N")
			}
			i++
			n, perr := strconv.Atoi(strings.TrimSpace(args[i]))
			if perr != nil || n < 0 || n > 3 {
				return fmt.Errorf("invalid --max-continuations %q: must be 0..3", args[i])
			}
			maxContinuations = n
			maxContinuationsSet = true
		case strings.HasPrefix(args[i], "--max-continuations="):
			if maxContinuationsSet {
				return fmt.Errorf("duplicate --max-continuations flag")
			}
			raw := strings.TrimSpace(strings.TrimPrefix(args[i], "--max-continuations="))
			n, perr := strconv.Atoi(raw)
			if perr != nil || n < 0 || n > 3 {
				return fmt.Errorf("invalid --max-continuations %q: must be 0..3", raw)
			}
			maxContinuations = n
			maxContinuationsSet = true
		case args[i] == "--max-retries":
			if i+1 >= len(args) {
				return fmt.Errorf("usage: buckley agent swarm --max-retries N")
			}
			i++
			n, perr := strconv.Atoi(args[i])
			if perr != nil || n < 0 || n > 3 {
				return fmt.Errorf("invalid --max-retries %q: must be 0..3", args[i])
			}
			maxRetries = n
			maxRetriesSet = true
		case strings.HasPrefix(args[i], "--max-retries="):
			raw := strings.TrimPrefix(args[i], "--max-retries=")
			n, perr := strconv.Atoi(raw)
			if perr != nil || n < 0 || n > 3 {
				return fmt.Errorf("invalid --max-retries %q: must be 0..3", raw)
			}
			maxRetries = n
			maxRetriesSet = true
		case args[i] == "--fallback-model":
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" {
				return fmt.Errorf("usage: buckley agent swarm --fallback-model MODEL")
			}
			i++
			fallbackModel = strings.TrimSpace(args[i])
			fallbackModelSet = true
		case strings.HasPrefix(args[i], "--fallback-model="):
			fallbackModel = strings.TrimSpace(strings.TrimPrefix(args[i], "--fallback-model="))
			if fallbackModel == "" {
				return fmt.Errorf("usage: buckley agent swarm --fallback-model MODEL")
			}
			fallbackModelSet = true
		case args[i] == "--no-handoff":
			noHandoffSet = true
		case args[i] == "--auto-commit":
			autoCommitTrue = true
		case args[i] == "--no-auto-commit":
			autoCommitFalse = true
		case args[i] == "--auto-continue-partials":
			autoContinuePartialsTrue = true
		case args[i] == "--no-auto-continue-partials":
			autoContinuePartialsFalse = true
		case args[i] == "--commit-push":
			commitPushSet = true
		case args[i] == "--dry-run":
			dryRunSet = true
		case args[i] == "--no-scratch":
			noScratchSet = true
		case args[i] == "--profile":
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" {
				return fmt.Errorf("usage: buckley agent swarm --profile NAME")
			}
			i++
			prof, ok := pkgeusocia.ResolveWorkerProfile(args[i])
			if !ok {
				return fmt.Errorf("unknown --profile %q (valid: %s)", args[i], strings.Join(pkgeusocia.ValidWorkerProfileNames(), ", "))
			}
			profile = prof.Name
			profileSet = true
		case strings.HasPrefix(args[i], "--profile="):
			raw := strings.TrimPrefix(args[i], "--profile=")
			prof, ok := pkgeusocia.ResolveWorkerProfile(raw)
			if !ok {
				return fmt.Errorf("unknown --profile %q (valid: %s)", raw, strings.Join(pkgeusocia.ValidWorkerProfileNames(), ", "))
			}
			profile = prof.Name
			profileSet = true
		case args[i] == "--max-concurrency":
			if i+1 >= len(args) {
				return fmt.Errorf("usage: buckley agent swarm --max-concurrency N")
			}
			i++
			n, perr := strconv.Atoi(strings.TrimSpace(args[i]))
			if perr != nil || n < 0 {
				return fmt.Errorf("invalid --max-concurrency %q: must be >= 0", args[i])
			}
			maxConcurrency = n
			maxConcurrencySet = true
		case strings.HasPrefix(args[i], "--max-concurrency="):
			raw := strings.TrimSpace(strings.TrimPrefix(args[i], "--max-concurrency="))
			n, perr := strconv.Atoi(raw)
			if perr != nil || n < 0 {
				return fmt.Errorf("invalid --max-concurrency %q: must be >= 0", raw)
			}
			maxConcurrency = n
			maxConcurrencySet = true
		case args[i] == "--min-concurrency":
			if i+1 >= len(args) {
				return fmt.Errorf("usage: buckley agent swarm --min-concurrency N")
			}
			i++
			n, perr := strconv.Atoi(strings.TrimSpace(args[i]))
			if perr != nil || n <= 0 {
				return fmt.Errorf("invalid --min-concurrency %q: must be a positive integer", args[i])
			}
			minConcurrency = n
			minConcurrencySet = true
		case strings.HasPrefix(args[i], "--min-concurrency="):
			raw := strings.TrimSpace(strings.TrimPrefix(args[i], "--min-concurrency="))
			n, perr := strconv.Atoi(raw)
			if perr != nil || n <= 0 {
				return fmt.Errorf("invalid --min-concurrency %q: must be a positive integer", raw)
			}
			minConcurrency = n
			minConcurrencySet = true
		case args[i] == "--promote-by-initiative":
			promoteByInitiativeSet = true
		case args[i] == "--promote-incremental":
			promoteIncrementalSet = true
		case args[i] == "--verify-timeout-seconds":
			if i+1 >= len(args) {
				return fmt.Errorf("usage: buckley agent swarm --verify-timeout-seconds N")
			}
			i++
			n, perr := strconv.ParseFloat(strings.TrimSpace(args[i]), 64)
			if perr != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
				return fmt.Errorf("invalid --verify-timeout-seconds %q: must be a finite number >= 0", args[i])
			}
			verifyTimeoutSeconds = n
			verifyTimeoutSecondsSet = true
		case strings.HasPrefix(args[i], "--verify-timeout-seconds="):
			raw := strings.TrimSpace(strings.TrimPrefix(args[i], "--verify-timeout-seconds="))
			n, perr := strconv.ParseFloat(raw, 64)
			if perr != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
				return fmt.Errorf("invalid --verify-timeout-seconds %q: must be a finite number >= 0", raw)
			}
			verifyTimeoutSeconds = n
			verifyTimeoutSecondsSet = true
		case args[i] == "--max-verify-concurrency":
			if i+1 >= len(args) {
				return fmt.Errorf("usage: buckley agent swarm --max-verify-concurrency N")
			}
			i++
			n, perr := strconv.Atoi(strings.TrimSpace(args[i]))
			if perr != nil || n < 0 {
				return fmt.Errorf("invalid --max-verify-concurrency %q: must be >= 0", args[i])
			}
			maxVerifyConcurrency = n
			maxVerifyConcurrencySet = true
		case strings.HasPrefix(args[i], "--max-verify-concurrency="):
			raw := strings.TrimSpace(strings.TrimPrefix(args[i], "--max-verify-concurrency="))
			n, perr := strconv.Atoi(raw)
			if perr != nil || n < 0 {
				return fmt.Errorf("invalid --max-verify-concurrency %q: must be >= 0", raw)
			}
			maxVerifyConcurrency = n
			maxVerifyConcurrencySet = true
		case args[i] == "--param":
			if i+1 >= len(args) {
				return fmt.Errorf("usage: buckley agent swarm --param KEY=VALUE")
			}
			i++
			rawParams = append(rawParams, args[i])
		case strings.HasPrefix(args[i], "--param="):
			rawParams = append(rawParams, strings.TrimPrefix(args[i], "--param="))
		case args[i] == "--allow-sunset":
			allowSunset = true
		case args[i] == "-h" || args[i] == "--help":
			fmt.Println("usage: buckley agent swarm [--compact] [--file PATH | PATH]")
			fmt.Println("usage: buckley agent swarm --entities PATH")
			fmt.Println("Example: buckley agent swarm --entities pkg/example/example.go")
			fmt.Println("Reads one Eusocia (.eus) swarm definition from PATH, or stdin when PATH is - or omitted.")
			fmt.Println("Eusocia flags: --param K=V (repeatable), --allow-sunset.")
			fmt.Println("Edits lock the changed declarations automatically. Other changes lock the file.")
			fmt.Println("Set resources to reserve targets at launch. Grant graft_coord for messaging and run_verification for checks. Set top-level verification_command for a shared verification command.")
			fmt.Println("Inspect running workers and locks with buckley agent coord status --json.")
			fmt.Println("--tailnet [user@]node:/absolute/checkout may be repeated to run workers on tailnet peers.")
			fmt.Println("Local and peer checkouts must be trusted, with matching HEAD and no tracked changes.")
			fmt.Println("By default tailnet workers must use allowed_tools [] or only read_file / run_verification and read-only discovery tools search_text, find_files, list_directory, code_outline, find_symbol.")
			fmt.Println("--tailnet cannot be combined with --entities.")
			fmt.Println("--tailnet-write allows edit_file on declared, tracked resources. Review data.patches before applying.")
			fmt.Println("--receive-writes=HEAD is an internal receiver flag and cannot be combined with --tailnet, --tailnet-write, or --entities.")
			fmt.Println("--tailnet-balance requires --tailnet and balances work across peers.")
			fmt.Println("--tailnet-receipts requires --tailnet and streams worker receipts.")
			fmt.Println("--record-swarm=ID is an internal flag requiring stdin, no --tailnet peers, and no --compact.")
			fmt.Println("--recover-swarm=ID is a standalone internal flag; it does not execute a swarm.")
			fmt.Println("--overlay enables an overlay workspace for swarm workers.")
			fmt.Println("--no-overlay disables the overlay workspace for swarm workers.")
			fmt.Println("--hydrate enables hydration for swarm workers, or set hydrate to true, false, or \"auto\" in the swarm request.")
			fmt.Println("--no-hydrate disables hydration for swarm workers.")
			fmt.Println("Workers may set id and depends_on (or `after`) to declare dependencies on other workers.")
			fmt.Println("--isolation MODE selects worker isolation: none, shared, overlay, cell, or vm. Use --isolation=MODE or --isolation MODE.")
			fmt.Println("--execution-mode MODE selects worker runtime: auto (default in-process goroutines when safe), inproc, or process. Use --execution-mode=MODE or --execution-mode MODE.")
			fmt.Println("--verification-wrapper WRAPPER selects the verification wrapper (for example local-heavy). Use --verification-wrapper=WRAPPER or --verification-wrapper WRAPPER.")
			fmt.Println("--overlay, --no-overlay, --isolation, and --verification-wrapper cannot be combined with --recover-swarm or --entities, and --overlay cannot be combined with --no-overlay.")
			fmt.Println("--hydrate and --no-hydrate cannot be combined with --recover-swarm or --entities, and --hydrate cannot be combined with --no-hydrate.")
			fmt.Println("--elastic enables elastic concurrency for swarm workers, or set elastic to true, false, or \"auto\" in the swarm request; --no-elastic disables it.")
			fmt.Println("--min-concurrency N sets the minimum concurrency floor for swarm workers (positive integer; must not exceed --max-concurrency when both are set).")
			fmt.Println("Live steering & control subcommands: profiles, list, status, watch, wait, steer, enrich, redirect, recall, pause, resume, add, abort, plan, diff, scratch, grant-scope.")
			fmt.Println("Control/resilience flags: --swarm-id ID, --profile NAME, --detach, --resume ID, --progress, --auto-repair, --repair-model MODEL, --commit-policy all|completed, --max-retries N, --fallback-model MODEL, --no-handoff, --auto-commit, --no-auto-commit, --commit-push, --dry-run, --no-scratch, --max-concurrency N, --min-concurrency N, --elastic, --no-elastic, --max-verify-concurrency N, --promote-by-initiative.")
			return nil
		default:
			if (!strings.HasPrefix(args[i], "-") || args[i] == "-") && !fileSet {
				fileSet = true
				file = args[i]
				continue
			}
			return fmt.Errorf("usage: buckley agent swarm [--file PATH | PATH]")
		}
	}
	if overlaySet && noOverlaySet {
		return fmt.Errorf("--overlay and --no-overlay cannot be combined")
	}
	if hydrateTrue && hydrateFalse {
		return fmt.Errorf("--hydrate and --no-hydrate cannot be combined")
	}
	if (hydrateTrue || hydrateFalse) && entitiesSet {
		return fmt.Errorf("--hydrate and --no-hydrate cannot be combined with --entities")
	}
	if (elasticTrue && elasticFalse) || (elasticAuto && (elasticTrue || elasticFalse)) {
		return fmt.Errorf("--elastic and --no-elastic cannot be combined")
	}
	if (elasticTrue || elasticFalse || elasticAuto) && entitiesSet {
		return fmt.Errorf("--elastic and --no-elastic cannot be combined with --entities")
	}
	if minConcurrencySet && maxConcurrencySet && maxConcurrency > 0 && minConcurrency > maxConcurrency {
		return fmt.Errorf("--min-concurrency must not exceed --max-concurrency")
	}
	if (overlaySet || noOverlaySet || isolationSet || executionModeSet || verificationWrapperSet) && entitiesSet {
		return fmt.Errorf("--overlay, --no-overlay, --isolation, --execution-mode, and --verification-wrapper cannot be combined with --entities")
	}
	if autoCommitTrue && autoCommitFalse {
		return fmt.Errorf("--auto-commit and --no-auto-commit cannot be combined")
	}
	if autoContinuePartialsTrue && autoContinuePartialsFalse {
		return fmt.Errorf("--auto-continue-partials and --no-auto-continue-partials cannot be combined")
	}
	if detachSet && detachedChild {
		return fmt.Errorf("--detach and --detached-child cannot be combined")
	}
	if detachSet && (resumeSet || len(tailnetPeers) > 0 || entitiesSet || recoverSet || recordSet || receiveSet) {
		return fmt.Errorf("--detach cannot be combined with --resume, --tailnet, --entities, --recover-swarm, --record-swarm, or --receive-writes")
	}
	if resumeSet && (fileSet || entitiesSet || recoverSet || len(tailnetPeers) > 0 || receiveSet || recordSet) {
		return fmt.Errorf("--resume cannot be combined with --file, --entities, --recover-swarm, --tailnet, --receive-writes, or --record-swarm")
	}
	if entitiesSet && (swarmIDSet || profileSet || detachSet || detachedChild || resumeSet || progressSet || autoRepairSet || repairModelSet || commitPolicySet || maxRetriesSet || fallbackModelSet || noHandoffSet || autoCommitTrue || autoCommitFalse || autoContinuePartialsTrue || autoContinuePartialsFalse || maxContinuationsSet || commitPushSet || dryRunSet || noScratchSet || maxConcurrencySet || minConcurrencySet || (elasticTrue || elasticFalse || elasticAuto) || maxVerifyConcurrencySet || promoteByInitiativeSet || verifyTimeoutSecondsSet || promoteIncrementalSet || len(rawParams) > 0 || allowSunset) {
		return fmt.Errorf("--entities cannot be combined with swarm execution control flags")
	}
	if recoverSet {
		if compact || entitiesSet || overlaySet || noOverlaySet || isolationSet || executionModeSet || verificationWrapperSet || hydrateTrue || hydrateFalse || len(tailnetPeers) > 0 || tailnetWrite || tailnetBalance || tailnetReceipts || receiveSet || fileSet || recordSet ||
			swarmIDSet || profileSet || detachSet || detachedChild || resumeSet || progressSet || autoRepairSet || repairModelSet || commitPolicySet || maxRetriesSet || fallbackModelSet || noHandoffSet || autoCommitTrue || autoCommitFalse || autoContinuePartialsTrue || autoContinuePartialsFalse || maxContinuationsSet || commitPushSet || dryRunSet || noScratchSet || maxConcurrencySet || minConcurrencySet || (elasticTrue || elasticFalse || elasticAuto) || maxVerifyConcurrencySet || promoteByInitiativeSet || verifyTimeoutSecondsSet || promoteIncrementalSet || len(rawParams) > 0 || allowSunset {
			return fmt.Errorf("--recover-swarm cannot be combined with other swarm execution flags")
		}
		return recoverSwarmJournal(recoverSwarm)
	}
	if tailnetWrite && len(tailnetPeers) == 0 {
		return fmt.Errorf("--tailnet-write requires --tailnet")
	}
	if tailnetBalance && len(tailnetPeers) == 0 {
		return fmt.Errorf("--tailnet-balance requires --tailnet")
	}
	if tailnetReceipts && len(tailnetPeers) == 0 {
		return fmt.Errorf("--tailnet-receipts requires --tailnet")
	}
	if recordSet {
		if len(tailnetPeers) > 0 || tailnetWrite || tailnetBalance || tailnetReceipts {
			return fmt.Errorf("--record-swarm cannot be combined with --tailnet flags")
		}
		if entitiesSet {
			return fmt.Errorf("--record-swarm cannot be combined with --entities")
		}
		if compact {
			return fmt.Errorf("--record-swarm cannot be combined with --compact")
		}
		if file != "-" {
			return fmt.Errorf("--record-swarm requires stdin (--file -)")
		}
	}
	if receiveSet {
		if !validTailnetHead(receiveHead) {
			return fmt.Errorf("invalid head %q: expected 40 or 64 lowercase hex characters", receiveHead)
		}
		if len(tailnetPeers) > 0 || tailnetWrite || entitiesSet {
			return fmt.Errorf("--receive-writes cannot be combined with --tailnet, --tailnet-write, or --entities")
		}
		if file != "-" {
			return fmt.Errorf("--receive-writes requires --file -")
		}
	}
	if entitiesSet {
		if len(tailnetPeers) > 0 {
			return fmt.Errorf("--tailnet cannot be combined with --entities")
		}
		if compact || fileSet {
			return fmt.Errorf("--entities cannot be combined with --compact or --file")
		}
		resources, err := graft.EntityResources(".", entities)
		if err != nil {
			return err
		}
		if resources == nil {
			resources = []string{}
		}
		return json.NewEncoder(os.Stdout).Encode(resources)
	}
	workDir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("get working directory: %w", err)
	}
	if detachedChild {
		signal.Ignore(syscall.SIGHUP)
	}
	var params map[string]any
	var compiledResult *pkgeusocia.CompileResult
	var swarmSourceName string
	if resumeSet {
		overrides := map[string]any{}
		if hydrateTrue {
			overrides["hydrate"] = true
		} else if hydrateFalse {
			overrides["hydrate"] = false
		}
		if elasticTrue {
			overrides["elastic"] = true
		} else if elasticFalse {
			overrides["elastic"] = false
		} else if elasticAuto {
			overrides["elastic"] = "auto"
		}
		if overlaySet {
			overrides["overlay"] = true
		} else if noOverlaySet {
			overrides["overlay"] = false
		}
		if isolationSet {
			overrides["isolation"] = isolation
		}
		if executionModeSet {
			overrides["execution_mode"] = executionMode
		}
		if verificationWrapperSet {
			overrides["verification_wrapper"] = verificationWrapper
		}
		if verifyTimeoutSecondsSet {
			overrides["verify_timeout_seconds"] = verifyTimeoutSeconds
		}
		if promoteIncrementalSet {
			overrides["promote_incremental"] = true
		}
		if progressSet {
			overrides["progress"] = true
		}
		if autoRepairSet {
			overrides["auto_repair"] = true
		}
		if repairModelSet {
			overrides["repair_model"] = repairModel
		}
		if commitPolicySet {
			overrides["commit_policy"] = commitPolicy
		}
		if maxRetriesSet {
			overrides["max_retries"] = maxRetries
		}
		if fallbackModelSet {
			overrides["fallback_model"] = fallbackModel
		}
		if noHandoffSet {
			overrides["handoff"] = false
		}
		if autoCommitTrue {
			overrides["auto_commit"] = true
		} else if autoCommitFalse {
			overrides["auto_commit"] = false
		}
		if autoContinuePartialsTrue {
			overrides["auto_continue_partials"] = true
		} else if autoContinuePartialsFalse {
			overrides["auto_continue_partials"] = false
		}
		if maxContinuationsSet {
			overrides["max_continuations"] = maxContinuations
		}
		if commitPushSet {
			overrides["commit_push"] = true
		}
		if maxConcurrencySet {
			overrides["max_concurrency"] = float64(maxConcurrency)
		}
		if minConcurrencySet {
			overrides["min_concurrency"] = minConcurrency
		}
		if profileSet {
			overrides["profile"] = profile
		}
		params, err = builtin.PrepareResumeParams(workDir, resumeID, overrides)
		if err != nil {
			return err
		}
	} else {
		var data []byte
		if file == "-" {
			data, err = io.ReadAll(io.LimitReader(os.Stdin, maxSwarmRequestSize+1))
		} else if tplName, tplSrc, isTpl, tplErr := pkgeusocia.ResolveTemplate(file); isTpl {
			if tplErr != nil {
				return tplErr
			}
			swarmSourceName = tplName
			data = tplSrc
		} else {
			var f *os.File
			f, err = os.Open(file)
			if err == nil {
				defer f.Close()
				data, err = io.ReadAll(io.LimitReader(f, maxSwarmRequestSize+1))
			}
		}
		if err != nil {
			return fmt.Errorf("read swarm request: %w", err)
		}
		if fileSet && file != "-" && !strings.HasPrefix(strings.TrimSpace(file), "@") {
			swarmSourceName = file
		}
		eusParams, err := parseEusParams(rawParams)
		if err != nil {
			return err
		}
		params, compiledResult, err = compileSwarmRequest(swarmSourceName, data, allowSunset, workDir, eusParams)
		if err != nil {
			return err
		}
		if swarmIDSet {
			params["swarm_id"] = swarmID
		}
		if hydrateTrue {
			params["hydrate"] = true
		} else if hydrateFalse {
			params["hydrate"] = false
		}
		if elasticTrue {
			params["elastic"] = true
		} else if elasticFalse {
			params["elastic"] = false
		} else if elasticAuto {
			params["elastic"] = "auto"
		}
		if overlaySet {
			params["overlay"] = true
		}
		if noOverlaySet {
			params["overlay"] = false
		}
		if isolationSet {
			params["isolation"] = isolation
		}
		if executionModeSet {
			params["execution_mode"] = executionMode
		}
		if verificationWrapperSet {
			params["verification_wrapper"] = verificationWrapper
		}
		if verifyTimeoutSecondsSet {
			params["verify_timeout_seconds"] = verifyTimeoutSeconds
		}
		if promoteIncrementalSet {
			params["promote_incremental"] = true
		}
		if progressSet {
			params["progress"] = true
		}
		if autoRepairSet {
			params["auto_repair"] = true
		}
		if repairModelSet {
			params["repair_model"] = repairModel
		}
		if commitPolicySet {
			params["commit_policy"] = commitPolicy
		}
		if maxRetriesSet {
			params["max_retries"] = maxRetries
		}
		if fallbackModelSet {
			params["fallback_model"] = fallbackModel
		}
		if noHandoffSet {
			params["handoff"] = false
		}
		if autoCommitTrue {
			params["auto_commit"] = true
		} else if autoCommitFalse {
			params["auto_commit"] = false
		}
		if autoContinuePartialsTrue {
			params["auto_continue_partials"] = true
		} else if autoContinuePartialsFalse {
			params["auto_continue_partials"] = false
		}
		if maxContinuationsSet {
			params["max_continuations"] = maxContinuations
		}
		if commitPushSet {
			params["commit_push"] = true
		}
		if dryRunSet {
			params["dry_run"] = true
		}
		if profileSet {
			params["profile"] = profile
		}
		if maxConcurrencySet {
			params["max_concurrency"] = float64(maxConcurrency)
		}
		if minConcurrencySet {
			if effMax, ok := params["max_concurrency"].(float64); ok && effMax > 0 && float64(minConcurrency) > effMax {
				return fmt.Errorf("--min-concurrency must not exceed --max-concurrency")
			}
			params["min_concurrency"] = minConcurrency
		}
		if maxVerifyConcurrencySet {
			params["max_verify_concurrency"] = maxVerifyConcurrency
		}
		if promoteByInitiativeSet {
			params["promote_by_initiative"] = true
		}
		if noScratchSet {
			params["scratch"] = false
		} else if _, hasScratch := params["scratch"]; !hasScratch {
			if scratch.IsDisabledByEnv() {
				params["scratch"] = false
			} else if cfg, cfgErr := config.Load(); cfgErr == nil && !cfg.Scratch.IsEnabled() {
				params["scratch"] = false
			}
		}
	}
	if detachSet {
		effSwarmID, _ := params["swarm_id"].(string)
		return launchDetachedSwarm(workDir, effSwarmID, params, compact)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if prog, _ := params["progress"].(bool); prog || progressSet {
		ctx = builtin.WithSwarmProgressWriter(ctx, os.Stderr)
	}
	if tailnetBalance {
		ctx = builtin.WithSwarmBalancing(ctx)
	}
	var journal *swarmJournal
	var journalErr error
	var journalErrMu sync.Mutex
	if recordSet {
		var err error
		journal, err = openSwarmJournal(recordSwarm)
		if err != nil {
			return fmt.Errorf("open swarm journal: %w", err)
		}
		defer journal.Close()
		ctx = builtin.WithSwarmReceipt(ctx, func(data json.RawMessage) {
			journalErrMu.Lock()
			defer journalErrMu.Unlock()
			if err := journal.emit("worker", data); err != nil && journalErr == nil {
				journalErr = err
			}
		})
	}
	var paths []string
	if receiveSet {
		var err error
		paths, err = preparePeerWrites(ctx, params, receiveHead)
		if err != nil {
			return err
		}

	}
	if len(tailnetPeers) == 0 {
		tailnetPeers = extractDeclaredHostPeers(params)
	}
	if len(tailnetPeers) > 0 {
		for _, peer := range tailnetPeers {
			_, _, _, err := parseTailnetPeer(peer)
			if err != nil {
				return err
			}
		}
		status, root, _, err := projectTrustStatusForPath(".")
		if err != nil {
			return err
		}
		if status != projectTrustTrusted {
			return fmt.Errorf("tailnet swarm requires trusted project")
		}
		statusOut, err := readGitOutput(root, "status", "--porcelain", "--untracked-files=no")
		if err != nil {
			return err
		}
		if strings.TrimSpace(statusOut) != "" {
			return fmt.Errorf("tailnet swarm requires clean tracked working tree")
		}
		headOut, err := readGitOutput(root, "rev-parse", "HEAD")
		if err != nil {
			return err
		}
		head := strings.TrimSpace(headOut)
		if head == "" {
			return fmt.Errorf("tailnet swarm requires HEAD")
		}
		sender := tailnetStreamSender(head, tailnetWrite, tailnetReceipts)
		if tailnetWrite {
			result, execErr := builtin.DispatchWritableSwarm(ctx, params, tailnetPeers, sender)
			return emitSwarmResult(result, compact, execErr)
		}
		result, execErr := builtin.DispatchSwarm(ctx, params, tailnetPeers, sender)
		return emitSwarmResult(result, compact, execErr)
	}
	stores, closeStores, err := openGoalStores()
	if err != nil {
		return fmt.Errorf("swarm storage failure: %w", err)
	}
	defer closeStores()
	swarmStart := time.Now()
	result, execErr := executeLocalSwarmParams(ctx, workDir, stores, params)
	swarmEnd := time.Now()
	if dryRun, _ := params["dry_run"].(bool); !dryRun && compiledResult != nil && compiledResult.IR != nil {
		if hErr := recordSwarmEusociaHistory(workDir, swarmSourceName, compiledResult.IR, result, execErr, swarmStart, swarmEnd); hErr != nil {
			fmt.Fprintf(os.Stderr, "warning: record eusocia history: %v\n", hErr)
		}
	}

	if receiveSet && result != nil {
		attachPeerPatch(result, receiveHead, paths)
	}
	if recordSet {
		if result == nil {
			if execErr != nil {
				return fmt.Errorf("run swarm: %w", execErr)
			}
			return fmt.Errorf("run swarm: empty result")
		}
		// Worker records have already been flushed. Keep the manifest bounded.
		if result.Data == nil {
			result.Data = make(map[string]any)
		}
		delete(result.Data, "workers")
		result.Data["receipt_count"] = len(params["workers"].([]any))
		finalData, err := json.Marshal(result)
		if err != nil {
			return fmt.Errorf("marshal swarm result: %w", err)
		}
		if err := journal.emit("final", finalData); err != nil {
			return fmt.Errorf("record swarm final: %w", err)
		}
		journalErrMu.Lock()
		receiptErr := journalErr
		journalErrMu.Unlock()
		if receiptErr != nil {
			return fmt.Errorf("record swarm receipt: %w", receiptErr)
		}
		return execErr
	}
	return emitSwarmResult(result, compact, execErr)
}

// extractSwarmModels collects the unique, non-empty model IDs referenced by
// a swarm request, in first-seen order, so model catalog initialization can
// be scoped to only the providers those models use. Blank and non-string
// values are ignored. Sources, in order: top-level model, fallback_model,
// repair_model, and model_pool; worker_defaults model; then each worker's
// model, fallback_model, and race_models.
func extractSwarmModels(params map[string]any) []string {
	var models []string
	seen := make(map[string]struct{})
	add := func(v any) {
		s, ok := v.(string)
		if !ok {
			return
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if _, dup := seen[s]; dup {
			return
		}
		seen[s] = struct{}{}
		models = append(models, s)
	}
	addList := func(v any) {
		switch list := v.(type) {
		case []string:
			for _, item := range list {
				add(item)
			}
		case []any:
			for _, item := range list {
				add(item)
			}
		default:
			add(v)
		}
	}

	add(params["model"])
	add(params["fallback_model"])
	add(params["repair_model"])
	addList(params["model_pool"])
	addList(params["tournament_models"])

	switch defaults := params["worker_defaults"].(type) {
	case map[string]any:
		add(defaults["model"])
		add(defaults["fallback_model"])
		addList(defaults["tournament_models"])
	case map[string]string:
		add(defaults["model"])
		add(defaults["fallback_model"])
	}

	var workers []map[string]any
	switch ws := params["workers"].(type) {
	case []any:
		for _, w := range ws {
			if m, ok := w.(map[string]any); ok {
				workers = append(workers, m)
			}
		}
	case []map[string]any:
		workers = ws
	}
	for _, w := range workers {
		add(w["model"])
		add(w["fallback_model"])
		addList(w["race_models"])
		addList(w["tournament_models"])
	}
	return models
}

func initSwarmModelManager(models []string) (*config.Config, *model.Manager, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, nil, fmt.Errorf("load config for inproc swarm: %w", err)
	}
	if cfg == nil || !cfg.Providers.HasReadyProvider() {
		return cfg, nil, fmt.Errorf("no ready model provider configured for inproc swarm")
	}
	mgr, err := model.NewManager(cfg)
	if err != nil {
		return cfg, nil, fmt.Errorf("create model manager: %w", err)
	}
	if err := mgr.InitializeForModels(models); err != nil {
		return cfg, nil, fmt.Errorf("initialize models: %w", err)
	}
	return cfg, mgr, nil
}

func executeLocalSwarmParams(ctx context.Context, workDir string, stores *goalStores, params map[string]any) (*builtin.Result, error) {
	var cfg *config.Config
	var mgr *model.Manager
	if dryRun, _ := params["dry_run"].(bool); !dryRun {
		mode, _ := params["execution_mode"].(string)
		trimmedMode := strings.ToLower(strings.TrimSpace(mode))
		if trimmedMode != "process" {
			loadedCfg, loadedMgr, err := initSwarmModelManager(extractSwarmModels(params))
			if err != nil {
				if trimmedMode == "inproc" {
					return nil, err
				}
			} else {
				cfg, mgr = loadedCfg, loadedMgr
			}
		}
	}
	return executeLocalSwarmParamsWithManager(ctx, workDir, stores, cfg, mgr, params)
}

func executeLocalSwarmParamsWithManager(ctx context.Context, workDir string, stores *goalStores, cfg *config.Config, mgr *model.Manager, params map[string]any) (*builtin.Result, error) {
	registry := tool.NewEmptyRegistry()
	defer registry.Close()
	subagentTool := &builtin.SubagentTool{}
	sessionID := ulid.Make().String()
	subagentTool.SetTelemetry(nil, sessionID)
	if stores != nil {
		subagentTool.SetDurability(stores.ledger, stores.evidence)
	}
	if cfg != nil && mgr != nil {
		subagentTool.SetModelManager(cfg, mgr)
	}
	registry.Register(subagentTool)
	registry.SetWorkDir(workDir)
	return registry.ExecuteWithContext(ctx, "spawn_subagent", params)
}

func compileSwarmRequest(sourceName string, data []byte, allowSunset bool, workDir string, eusParams map[string]eusocia.Value) (map[string]any, *pkgeusocia.CompileResult, error) {
	if len(data) == 0 {
		return nil, nil, fmt.Errorf("swarm request is empty")
	}
	if len(data) > maxSwarmRequestSize {
		return nil, nil, fmt.Errorf("swarm request exceeds %d bytes", maxSwarmRequestSize)
	}
	res, err := pkgeusocia.CompileSwarm(sourceName, data, pkgeusocia.CompileOptions{
		AllowSunset: allowSunset,
		CheckClaims: true,
		WorkDir:     workDir,
		Params:      eusParams,
	})
	if err != nil {
		return nil, &res, err
	}
	params, err := validateSwarmEnvelope(res.Params)
	if err != nil {
		return nil, &res, err
	}
	return params, &res, nil
}

func recordSwarmEusociaHistory(workDir, sourcePath string, ir *eusocia.IR, result *builtin.Result, execErr error, startedAt, finishedAt time.Time) error {
	return recordSwarmEusociaHistoryTo(workDir, "", "", "", sourcePath, ir, result, execErr, startedAt, finishedAt)
}

func recordSwarmEusociaHistoryTo(workDir, histDir, backend, pipelineOverride, sourcePath string, ir *eusocia.IR, result *builtin.Result, execErr error, startedAt, finishedAt time.Time) error {
	if ir == nil {
		return nil
	}
	pipelineID := strings.TrimSpace(pipelineOverride)
	if pipelineID == "" {
		pipelineID = pkgeusocia.PipelineName(ir, sourcePath)
	}
	planHash, _ := ir.SemanticHash()
	configVersion := ir.Version
	lifecycleStatus := eusocia.LifecycleActive
	if ir.Lifecycle != nil {
		if ir.Lifecycle.Version != "" {
			configVersion = ir.Lifecycle.Version
		}
		if ir.Lifecycle.Status != "" {
			lifecycleStatus = ir.Lifecycle.Status
		}
	}

	status := "ok"
	if execErr != nil || result == nil || !result.Success {
		status = "domain_failed"
	}

	totalDur := finishedAt.Sub(startedAt).Milliseconds()
	if totalDur < 0 {
		totalDur = 0
	}

	steps := extractSwarmStepDiagnostics(workDir, result, startedAt, finishedAt, totalDur)
	totalCostMicrosUSD := int64(0)
	if result != nil {
		if usd, known := swarmDataCostUSD(result.Data); known || usd > 0 {
			totalCostMicrosUSD = eusSwarmUSDToMicros(usd)
		}
	}
	if totalCostMicrosUSD == 0 {
		for _, step := range steps {
			totalCostMicrosUSD += step.CostMicrosUSD
		}
	}
	var tags map[string]string
	if ir.Telemetry != nil && len(ir.Telemetry.Tags) > 0 {
		tags = make(map[string]string, len(ir.Telemetry.Tags))
		for k, v := range ir.Telemetry.Tags {
			tags[k] = v
		}
	}

	diag := eusocia.RunDiagnostic{
		PipelineID:         pipelineID,
		SourcePath:         sourcePath,
		SourceDigest:       ir.Metadata.SourceDigest,
		SemanticPlanHash:   planHash,
		ConfigVersion:      configVersion,
		LifecycleStatus:    lifecycleStatus,
		Environment:        history.CaptureEnvironment(workDir, "buckley-swarm", nil),
		StartedAt:          startedAt.UTC().Format(time.RFC3339Nano),
		FinishedAt:         finishedAt.UTC().Format(time.RFC3339Nano),
		TotalDurationMS:    totalDur,
		TotalCostMicrosUSD: totalCostMicrosUSD,
		Status:             status,
		Steps:              steps,
		Tags:               tags,
	}

	if strings.TrimSpace(histDir) == "" {
		histDir = filepath.Join(workDir, ".eusocia", "history")
	}
	store, err := history.NewStoreWithBackend(histDir, history.BackendKind(strings.TrimSpace(backend)))
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	if _, err := store.RecordRun(diag); err != nil {
		return fmt.Errorf("record run: %w", err)
	}
	if ir.Lifecycle != nil && ir.Lifecycle.Retention != nil {
		_, _ = store.Compact(pipelineID, *ir.Lifecycle.Retention, time.Now())
	}
	return nil
}

func extractSwarmStepDiagnostics(workDir string, result *builtin.Result, startedAt, finishedAt time.Time, runDurMS int64) []eusocia.StepDiagnostic {
	if result == nil || result.Data == nil {
		return nil
	}
	rawWorkers, ok := result.Data["workers"]
	if !ok || rawWorkers == nil {
		return nil
	}
	encoded, err := json.Marshal(rawWorkers)
	if err != nil {
		return nil
	}
	var records []map[string]any
	if err := json.Unmarshal(encoded, &records); err != nil {
		return nil
	}
	steps := make([]eusocia.StepDiagnostic, 0, len(records))
	startStr := startedAt.UTC().Format(time.RFC3339Nano)
	endStr := finishedAt.UTC().Format(time.RFC3339Nano)
	for i, w := range records {
		nodeID, _ := w["id"].(string)
		if nodeID == "" {
			nodeID = fmt.Sprintf("worker[%d]", i)
		}
		state, _ := w["state"].(string)
		stepStatus := "ok"
		if skipped, _ := w["skipped"].(bool); skipped {
			stepStatus = "skipped"
		} else if state == "faulted" || (state != "completed" && state != "") {
			stepStatus = "domain_failed"
		} else if errMsg, _ := w["error"].(string); errMsg != "" {
			stepStatus = "domain_failed"
		}
		attempts := 1
		if a, ok := w["attempts"].(float64); ok && a > 0 {
			attempts = int(a)
		}
		var evRefs []string
		if refs, ok := w["evidence_refs"].([]any); ok {
			for _, r := range refs {
				if s, ok := r.(string); ok && s != "" {
					evRefs = append(evRefs, s)
				}
			}
		}
		costMicrosUSD := swarmUsageCostMicros(w["usage"])
		if costMicrosUSD == 0 {
			costMicrosUSD = swarmUsageCostMicros(w)
		}
		modelStr, _ := w["model"].(string)
		scopeRefs := eusSwarmStringList(w["resources"])
		if len(scopeRefs) == 0 {
			scopeRefs = eusSwarmStringList(w["changed_files"])
		}
		claimedLOC, claimedFiles := measureClaimedScope(workDir, scopeRefs)
		steps = append(steps, eusocia.StepDiagnostic{
			NodeID:          nodeID,
			Kind:            "buckley.worker",
			Model:           strings.TrimSpace(modelStr),
			WorkerID:        nodeID,
			ClaimedLOC:      claimedLOC,
			ClaimedFiles:    claimedFiles,
			Attempt:         attempts,
			Status:          stepStatus,
			StartedAt:       startStr,
			FinishedAt:      endStr,
			DurationMS:      runDurMS,
			CostMicrosUSD:   costMicrosUSD,
			EvidenceDigests: evRefs,
		})
	}
	return steps
}

const maxMeasureClaimFileBytes = 4 << 20

// measureClaimedScope counts unique existing regular files and their lines
// under workDir for the provided resource specs (pure, zero execution).
func measureClaimedScope(workDir string, resources []string) (claimedLOC, claimedFiles int) {
	if len(resources) == 0 {
		return 0, 0
	}
	baseDir := strings.TrimSpace(workDir)
	if baseDir == "" {
		baseDir = "."
	}
	seen := make(map[string]struct{}, len(resources))
	for _, raw := range resources {
		target := strings.TrimSpace(raw)
		if target == "" {
			continue
		}
		if idx := strings.Index(target, "::decl:"); idx >= 0 {
			target = strings.TrimSpace(target[:idx])
		}
		if idx := strings.Index(target, "::"); idx >= 0 {
			target = strings.TrimSpace(target[:idx])
		}
		target = strings.TrimSuffix(target, ":ro")
		target = strings.TrimSuffix(target, ":rw")
		if target == "" {
			continue
		}
		full := target
		if !filepath.IsAbs(full) {
			full = filepath.Join(baseDir, target)
		}
		full = filepath.Clean(full)
		if _, dup := seen[full]; dup {
			continue
		}
		seen[full] = struct{}{}
		info, err := os.Stat(full)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		claimedFiles++
		if info.Size() == 0 || info.Size() > maxMeasureClaimFileBytes {
			continue
		}
		data, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		lines := bytes.Count(data, []byte{'\n'})
		if len(data) > 0 && data[len(data)-1] != '\n' {
			lines++
		}
		claimedLOC += lines
	}
	return claimedLOC, claimedFiles
}
