package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/config"
)

const (
	defaultSwarmTimeoutSeconds = 120
	maxSwarmTimeoutSeconds     = 3600
	maxSwarmWorkers            = 64
	defaultSwarmConcurrency    = 4
	maxSwarmConcurrency        = 8
)

type swarmWorker struct {
	index               int
	task                string
	model               string
	effort              string
	allowedTools        []string
	maxModelRequests    int
	maxToolCalls        int
	maxCostUSD          float64
	timeoutSeconds      int
	verificationCommand string
	resources           []string
}

type swarmRecord struct {
	Index        int                     `json:"index"`
	Model        string                  `json:"model"`
	Peer         string                  `json:"peer,omitempty"`
	RunID        string                  `json:"run_id,omitempty"`
	State        string                  `json:"state,omitempty"`
	Answer       string                  `json:"answer,omitempty"`
	Summary      string                  `json:"summary,omitempty"`
	Error        string                  `json:"error,omitempty"`
	EvidenceRefs []string                `json:"evidence_refs,omitempty"`
	Usage        *agentcoord.WorkerUsage `json:"usage,omitempty"`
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
}

func swarmIntParam(value any, name string) (int, bool, error) {
	if value == nil {
		return 0, false, nil
	}
	f, ok := value.(float64)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
		return 0, true, fmt.Errorf("%s must be an integer", name)
	}
	if f < 0 || f >= float64(math.MaxInt) {
		return 0, true, fmt.Errorf("%s must be a non-negative integer", name)
	}
	return int(f), true, nil
}

func swarmIntValue(value any, name string) (int, bool, error) {
	switch v := value.(type) {
	case int:
		return v, true, nil
	case int64:
		return int(v), true, nil
	case float64:
		return swarmIntParam(v, name)
	default:
		return 0, value != nil, fmt.Errorf("%s must be an integer", name)
	}
}

func swarmStringSlice(value any, name string) ([]string, error) {
	if value == nil {
		return nil, nil
	}
	arr, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("%s must be an array of strings", name)
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		s, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("%s must be an array of strings", name)
		}
		out = append(out, s)
	}
	return out, nil
}

type swarmDefaults struct {
	model               string
	effort              string
	verificationCommand string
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
	if v, present := m["model"]; present {
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return swarmWorker{}, fmt.Errorf("workers[%d].model must be a non-empty string", index)
		}
		w.model = strings.TrimSpace(s)
	} else if defaults.model != "" {
		w.model = defaults.model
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
	} else if defaults.effort != "" {
		w.effort = defaults.effort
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
	if verificationCommand != "" {
		if reason := VerificationCommandRejection(verificationCommand); reason != "" {
			return swarmWorker{}, fmt.Errorf("workers[%d].verification_command: %s", index, reason)
		}
	}
	w.verificationCommand = verificationCommand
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
	return p
}

func workerGoPackageConflicts(w swarmWorker, economy bool) (pkgs []string, verifies bool) {
	writable := !economy && (w.allowedTools == nil || slices.Contains(w.allowedTools, "edit_file") || slices.Contains(w.allowedTools, "write_file") || slices.Contains(w.allowedTools, "apply_patch"))
	if !writable {
		return nil, false
	}
	verifies = w.allowedTools == nil || slices.Contains(w.allowedTools, "run_verification") || w.verificationCommand != ""
	seen := make(map[string]bool)
	for _, r := range w.resources {
		target := r
		if idx := strings.Index(target, "::decl:"); idx >= 0 {
			target = target[:idx]
		}
		target = strings.ReplaceAll(target, "\\", "/")
		if !strings.HasSuffix(target, ".go") {
			continue
		}
		pkg := path.Clean(path.Dir(target))
		if !seen[pkg] {
			seen[pkg] = true
			pkgs = append(pkgs, pkg)
		}
	}
	sort.Strings(pkgs)
	return pkgs, verifies
}

func deriveSwarmTimeoutSeconds(workers []swarmWorker, concurrency int, economy bool) int {
	maxWorker := 0
	sumWorkers := 0
	type pkgTimeout struct {
		sum         int
		count       int
		anyVerifies bool
	}
	pkgTimeouts := make(map[string]*pkgTimeout)
	for _, w := range workers {
		if w.timeoutSeconds > maxWorker {
			maxWorker = w.timeoutSeconds
		}
		sumWorkers += w.timeoutSeconds
		pkgs, verifies := workerGoPackageConflicts(w, economy)
		for _, pkg := range pkgs {
			entry, ok := pkgTimeouts[pkg]
			if !ok {
				entry = &pkgTimeout{}
				pkgTimeouts[pkg] = entry
			}
			entry.sum += w.timeoutSeconds
			entry.count++
			if verifies {
				entry.anyVerifies = true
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
	if run.Result.Usage != nil {
		u := *run.Result.Usage
		r.Usage = &u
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

func briefSwarmWorker(index int, runID, state string, refs []string) map[string]any {
	m := map[string]any{"index": index, "run_id": runID, "state": state}
	if len(refs) > 0 {
		copied := make([]string, len(refs))
		copy(copied, refs)
		m["evidence_refs"] = copied
	}
	return m
}

func swarmResult(records []swarmRecord, groupErr string) *Result {
	summary := groupErr
	if groupErr == "" {
		summary = fmt.Sprintf("swarm completed (%d workers)", len(records))
	}
	usage := agentcoord.WorkerUsage{}
	for _, r := range records {
		if r.Usage == nil {
			usage.Missing = true
			continue
		}
		usage.InputTokens += r.Usage.InputTokens
		usage.OutputTokens += r.Usage.OutputTokens
		usage.ModelRequests += r.Usage.ModelRequests
		usage.StreamRetries += r.Usage.StreamRetries
		usage.ToolCalls += r.Usage.ToolCalls
		if r.Usage.Estimated {
			usage.Estimated = true
		}
		if r.Usage.Missing {
			usage.Missing = true
		}
	}
	return &Result{
		Success:     groupErr == "",
		Error:       groupErr,
		Data:        map[string]any{"workers": records, "usage": usage},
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

func (t *SubagentTool) swarm(ctx context.Context, coordinator agentcoord.Coordinator, params map[string]any, userInitiated bool) (*Result, error) {
	return t.runSwarm(ctx, coordinator, params, userInitiated, nil, nil, false)
}

func (t *SubagentTool) runSwarm(ctx context.Context, coordinator agentcoord.Coordinator, params map[string]any, userInitiated bool, peers []string, send func(context.Context, string, []byte) ([]byte, error), allowWrites bool) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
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
	if v, present := params["verification_command"]; present {
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return swarmResult(nil, "verification_command must be a non-empty string"), nil
		}
		trimmed := strings.TrimSpace(s)
		if reason := VerificationCommandRejection(trimmed); reason != "" {
			return swarmResult(nil, "verification_command: "+reason), nil
		}
		defaults.verificationCommand = trimmed
	}
	economy := false
	if v, present := params["economy"]; present {
		b, ok := v.(bool)
		if !ok {
			return swarmResult(nil, "economy must be a bool"), nil
		}
		economy = b
	}
	rawWorkers, ok := params["workers"].([]any)
	if !ok || len(rawWorkers) == 0 || len(rawWorkers) > maxSwarmWorkers {
		return swarmResult(nil, fmt.Sprintf("workers must be an array of 1 to %d workers", maxSwarmWorkers)), nil
	}
	workers := make([]swarmWorker, len(rawWorkers))
	for i, raw := range rawWorkers {
		w, err := parseSwarmWorker(raw, i, explicitGroupTimeout, defaults)
		if err != nil {
			return swarmResult(nil, err.Error()), nil
		}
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
	t.mu.Lock()
	mgr := t.manager
	t.mu.Unlock()
	if mgr != nil {
		if capVal := mgr.MaxConcurrent(); capVal > 0 {
			concurrency = min(concurrency, capVal)
		}
	}
	concurrency = min(concurrency, len(workers))
	groupTimeout := explicitGroupTimeout
	if groupTimeout <= 0 {
		groupTimeout = deriveSwarmTimeoutSeconds(workers, concurrency, economy)
	}
	if err := GetDelegationGuard().CheckAndRecordSwarm(len(workers), DelegationCheckOptions{SkipSameToolCooldown: userInitiated}); err != nil {
		return swarmResult(nil, err.Error()), nil
	}
	waitCtx, cancel := context.WithTimeout(ctx, time.Duration(groupTimeout)*time.Second)
	defer cancel()
	if send != nil {
		return dispatchPeerWorkers(waitCtx, params, workers, concurrency, peers, send, allowWrites), nil
	}
	records := make([]swarmRecord, len(workers))
	launched := make([]bool, len(workers))
	done := make([]bool, len(workers))
	receipt := swarmReceiptCallback(ctx)
	var emitted []bool
	if receipt != nil {
		emitted = make([]bool, len(workers))
	}
	emitRecord := func(i int) {
		if receipt == nil || emitted[i] {
			return
		}
		emitted[i] = true
		emitSwarmReceipt(receipt, records[i])
	}
	for i, w := range workers {
		records[i] = swarmRecord{Index: w.index, Model: w.model}
	}
	type swarmCompletion struct {
		index int
		run   agentcoord.Run
		err   error
	}
	completions := make(chan swarmCompletion, concurrency)
	workerPkgs := make([][]string, len(workers))
	workerVerifies := make([]bool, len(workers))
	for i, w := range workers {
		pkgs, verifies := workerGoPackageConflicts(w, economy)
		workerPkgs[i] = pkgs
		workerVerifies[i] = verifies
	}
	pending := make([]int, len(workers))
	for i := range workers {
		pending[i] = i
	}
	type pkgLock struct{ writers, verifiers int }
	activePkgs := make(map[string]pkgLock)
	canLaunch := func(idx int) bool {
		for _, pkg := range workerPkgs[idx] {
			st := activePkgs[pkg]
			if st.writers > 0 && (workerVerifies[idx] || st.verifiers > 0) {
				return false
			}
		}
		return true
	}
	acquirePkgs := func(idx int) {
		for _, pkg := range workerPkgs[idx] {
			st := activePkgs[pkg]
			st.writers++
			if workerVerifies[idx] {
				st.verifiers++
			}
			activePkgs[pkg] = st
		}
	}
	releasePkgs := func(idx int) {
		for _, pkg := range workerPkgs[idx] {
			st := activePkgs[pkg]
			st.writers--
			if workerVerifies[idx] {
				st.verifiers--
			}
			if st.writers == 0 && st.verifiers == 0 {
				delete(activePkgs, pkg)
			} else {
				activePkgs[pkg] = st
			}
		}
	}
	running := 0
	var waitErr error
	launchOne := func(i int) bool {
		w := workers[i]
		res, err := t.spawnAdmitted(waitCtx, coordinator, w.params(), userInitiated, true)
		if err != nil {
			records[i].Error = err.Error()
			emitRecord(i)
			return false
		}
		if res != nil {
			if run, ok := res.Data["run"].(agentcoord.Run); ok && run.ID != "" {
				records[i].applyRun(run)
				launched[i] = true
			}
		}
		if res == nil || !res.Success {
			if res != nil && res.Error != "" && records[i].Error == "" {
				records[i].Error = res.Error
			}
			if records[i].Error == "" && !launched[i] {
				records[i].Error = "spawn failed"
			}
			emitRecord(i)
			return false
		}
		if !launched[i] {
			records[i].Error = "spawn did not return a run"
			emitRecord(i)
			return false
		}
		running++
		go func(idx int, runID string) {
			run, werr := coordinator.Wait(waitCtx, runID)
			completions <- swarmCompletion{index: idx, run: run, err: werr}
		}(i, records[i].RunID)
		return true
	}
	for running > 0 || (len(pending) > 0 && waitCtx.Err() == nil) {
		for pos := 0; pos < len(pending) && running < concurrency && waitCtx.Err() == nil; {
			idx := pending[pos]
			if !canLaunch(idx) {
				pos++
				continue
			}
			pending = append(pending[:pos], pending[pos+1:]...)
			acquirePkgs(idx)
			if !launchOne(idx) {
				releasePkgs(idx)
			}
		}
		if running == 0 {
			break
		}
		c := <-completions
		running--
		releasePkgs(c.index)
		records[c.index].applyRun(c.run)
		if c.run.State.Terminal() {
			done[c.index] = true
		}
		werr := c.err
		if werr == nil && !c.run.State.Terminal() {
			werr = fmt.Errorf("worker %d wait ended in non-terminal state %q", c.index, c.run.State)
		}
		if werr != nil && records[c.index].Error == "" {
			records[c.index].Error = werr.Error()
		}
		if done[c.index] {
			emitRecord(c.index)
		}
		if werr != nil && !c.run.State.Terminal() {
			if waitErr == nil {
				waitErr = werr
			}
			cancel()
		}
	}
	for _, i := range pending {
		reason := "not started"
		if waitErr != nil {
			reason = waitErr.Error()
		} else if waitCtx.Err() != nil {
			reason = waitCtx.Err().Error()
		}
		records[i].Error = fmt.Sprintf("worker not started: %s", reason)
	}
	groupErr := ""
	if waitCtx.Err() != nil || waitErr != nil {
		if waitErr != nil {
			groupErr = waitErr.Error()
		} else {
			groupErr = waitCtx.Err().Error()
		}
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
		cleanupErrs := make([]error, len(workers))
		var cleanupWG sync.WaitGroup
		for i := range workers {
			if launched[i] && !done[i] {
				cleanupWG.Add(1)
				go func(i int) {
					defer cleanupWG.Done()
					run, err := coordinator.Cancel(cleanupCtx, records[i].RunID, "swarm timeout or cancellation")
					records[i].applyRun(run)
					if err != nil {
						cleanupErrs[i] = err
						if records[i].Error == "" {
							records[i].Error = err.Error()
						}
						return
					}
					if !run.State.Terminal() {
						waitRun, waitErr := coordinator.Wait(cleanupCtx, records[i].RunID)
						records[i].applyRun(waitRun)
						if waitErr != nil {
							cleanupErrs[i] = waitErr
							if records[i].Error == "" {
								records[i].Error = waitErr.Error()
							}
						}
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
	if groupErr == "" {
		for i := range records {
			if records[i].Error != "" {
				groupErr = records[i].Error
				break
			}
			if launched[i] && records[i].State != string(agentcoord.RunCompleted) {
				groupErr = fmt.Sprintf("worker %d ended in state %s", i, records[i].State)
				break
			}
		}
	}
	if receipt != nil {
		for i := range records {
			emitRecord(i)
		}
	}
	return swarmResult(records, groupErr), nil
}
