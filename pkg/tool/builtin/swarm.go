package builtin

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"m31labs.dev/buckley/pkg/agentcoord"
)

const (
	defaultSwarmTimeoutSeconds = 120
	maxSwarmTimeoutSeconds     = 600
	maxSwarmWorkers            = 4
)

type swarmWorker struct {
	index            int
	task             string
	model            string
	effort           string
	allowedTools     []string
	maxModelRequests int
	maxToolCalls     int
	maxCostUSD       float64
	timeoutSeconds   int
	resources        []string
}

type swarmRecord struct {
	Index        int      `json:"index"`
	Model        string   `json:"model"`
	RunID        string   `json:"run_id,omitempty"`
	State        string   `json:"state,omitempty"`
	Answer       string   `json:"answer,omitempty"`
	Summary      string   `json:"summary,omitempty"`
	Error        string   `json:"error,omitempty"`
	EvidenceRefs []string `json:"evidence_refs,omitempty"`
}

var swarmWorkerFields = map[string]bool{
	"initial_task": true, "model": true, "effort": true,
	"allowed_tools": true, "max_model_requests": true,
	"max_tool_calls": true, "max_cost_usd": true,
	"timeout_seconds": true, "resources": true,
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

func parseSwarmWorker(raw any, index, groupTimeout int) (swarmWorker, error) {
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
	w := swarmWorker{index: index, timeoutSeconds: groupTimeout}
	task, _ := m["initial_task"].(string)
	if strings.TrimSpace(task) == "" {
		return swarmWorker{}, fmt.Errorf("workers[%d].initial_task must be a non-empty string", index)
	}
	w.task = task
	model, _ := m["model"].(string)
	if strings.TrimSpace(model) == "" {
		return swarmWorker{}, fmt.Errorf("workers[%d].model must be a non-empty string", index)
	}
	w.model = model
	if v, present := m["effort"]; present && v != nil {
		s, ok := v.(string)
		if !ok {
			return swarmWorker{}, fmt.Errorf("workers[%d].effort must be a string", index)
		}
		w.effort = s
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
		if n <= 0 {
			return swarmWorker{}, fmt.Errorf("workers[%d].timeout_seconds must be positive", index)
		}
		w.timeoutSeconds = n
		if w.timeoutSeconds > groupTimeout {
			w.timeoutSeconds = groupTimeout
		}
	}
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
		p["allowed_tools"] = w.allowedTools
	}
	return p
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
}

func swarmResult(records []swarmRecord, groupErr string) *Result {
	summary := groupErr
	if groupErr == "" {
		summary = fmt.Sprintf("swarm completed (%d workers)", len(records))
	}
	return &Result{
		Success:     groupErr == "",
		Error:       groupErr,
		Data:        map[string]any{"workers": records},
		DisplayData: map[string]any{"summary": summary},
	}
}

func (t *SubagentTool) swarm(ctx context.Context, coordinator agentcoord.Coordinator, params map[string]any, userInitiated bool) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	groupTimeout := defaultSwarmTimeoutSeconds
	if v, present := params["timeout_seconds"]; present {
		n, _, err := swarmIntValue(v, "timeout_seconds")
		if err != nil {
			return swarmResult(nil, err.Error()), nil
		}
		if n <= 0 || n > maxSwarmTimeoutSeconds {
			return swarmResult(nil, fmt.Sprintf("timeout_seconds must be between 1 and %d", maxSwarmTimeoutSeconds)), nil
		}
		groupTimeout = n
	}
	rawWorkers, ok := params["workers"].([]any)
	if !ok || len(rawWorkers) == 0 || len(rawWorkers) > maxSwarmWorkers {
		return swarmResult(nil, fmt.Sprintf("workers must be an array of 1 to %d workers", maxSwarmWorkers)), nil
	}
	workers := make([]swarmWorker, len(rawWorkers))
	for i, raw := range rawWorkers {
		w, err := parseSwarmWorker(raw, i, groupTimeout)
		if err != nil {
			return swarmResult(nil, err.Error()), nil
		}
		workers[i] = w
	}
	if err := GetDelegationGuard().CheckAndRecordBatch("spawn_subagent", len(workers), DelegationCheckOptions{SkipSameToolCooldown: userInitiated}); err != nil {
		return swarmResult(nil, err.Error()), nil
	}
	waitCtx, cancel := context.WithTimeout(ctx, time.Duration(groupTimeout)*time.Second)
	defer cancel()
	records := make([]swarmRecord, len(workers))
	launched := make([]bool, len(workers))
	done := make([]bool, len(workers))
	for i, w := range workers {
		records[i] = swarmRecord{Index: w.index, Model: w.model}
		if waitCtx.Err() != nil {
			records[i].Error = fmt.Sprintf("worker not started: %s", waitCtx.Err())
			continue
		}
		res, err := t.spawnAdmitted(waitCtx, coordinator, w.params(), userInitiated, true)
		if err != nil {
			records[i].Error = err.Error()
			continue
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
			continue
		}
		if !launched[i] {
			records[i].Error = "spawn did not return a run"
			continue
		}
	}
	var wg sync.WaitGroup
	for i := range workers {
		if !launched[i] {
			continue
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			run, err := coordinator.Wait(waitCtx, records[i].RunID)
			records[i].applyRun(run)
			if run.State.Terminal() {
				done[i] = true
			}
			if err != nil && records[i].Error == "" {
				records[i].Error = err.Error()
			}
		}(i)
	}
	wg.Wait()
	groupErr := ""
	if waitCtx.Err() != nil {
		groupErr = waitCtx.Err().Error()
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
	return swarmResult(records, groupErr), nil
}
