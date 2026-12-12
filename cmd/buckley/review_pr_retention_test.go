package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/diffsignal"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/oneshot"
	"m31labs.dev/buckley/pkg/oneshot/commands"
	"m31labs.dev/buckley/pkg/reviewpolicy"
	"m31labs.dev/buckley/pkg/rules"
	"m31labs.dev/buckley/pkg/transparency"
)

type retentionShardRunner struct {
	responses map[string]retentionShardResponse
	calls     atomic.Int32
}

type budgetShardRunner struct {
	*retentionShardRunner
	budgets chan float64
}

func (r *budgetShardRunner) Run(ctx context.Context, system, prompt string, tools []string, opts oneshot.AgentExecutionOpts) (*oneshot.AgentResult, error) {
	r.budgets <- opts.MaxCostUSD
	return r.retentionShardRunner.Run(ctx, system, prompt, tools, opts)
}

type scopedShardCapture struct {
	opts   oneshot.AgentExecutionOpts
	prompt string
}

// shardScopedRunner records the execution opts and prompt delivered to each
// shard (keyed by the shard number parsed from the prompt) before delegating
// to the canned retentionShardRunner responses.
type shardScopedRunner struct {
	*retentionShardRunner
	mu    sync.Mutex
	calls map[string]scopedShardCapture
}

func (r *shardScopedRunner) Run(ctx context.Context, system, prompt string, tools []string, opts oneshot.AgentExecutionOpts) (*oneshot.AgentResult, error) {
	r.mu.Lock()
	if r.calls == nil {
		r.calls = make(map[string]scopedShardCapture)
	}
	r.calls[retentionPromptShard(prompt)] = scopedShardCapture{opts: opts, prompt: prompt}
	r.mu.Unlock()
	return r.retentionShardRunner.Run(ctx, system, prompt, tools, opts)
}

// TestRunPRReviewSharded_ScopesImageAndPlanPerShard is the Carbon Workstream 2
// regression: a user-supplied image is PR-level evidence attached only to the
// primary shard, and each shard's execution plan is resolved from that
// shard's local facts (has_feedback is reflected on the primary shard only,
// where feedback disposition is required) instead of inheriting the PR-wide
// plan. rules.NewEngine() supplies the default review_plan strategies:
// focused (4 iterations / 1024 reasoning tokens) for a small shard without
// feedback, standard (5 / 1536) once has_feedback is true.
func TestRunPRReviewSharded_ScopesImageAndPlanPerShard(t *testing.T) {
	head := retentionTempGitHead(t)

	engine, err := rules.NewEngine()
	if err != nil {
		t.Fatalf("rules.NewEngine() error = %v, want default strategies", err)
	}
	const imageURL = "data:image/png;base64,U0VOVElORUw="

	prCtx := retentionPRContext(head, "a.go", "b.go")
	prCtx.Comments = []commands.PRComment{{
		ID: "comment-1", Author: "reviewer", Body: "please handle the boundary case",
	}}
	withFakeGH(t, head, prCtx.Comments...)
	feedbackIDs := prCtx.RequiredFeedbackIDs()
	if len(feedbackIDs) != 1 {
		t.Fatalf("RequiredFeedbackIDs() = %v, want the single supplied comment", feedbackIDs)
	}
	// The primary shard must disposition the supplied feedback exactly;
	// retentionReview's NONE_SUPPLIED ledger is valid only for shard 2.
	primaryReview := strings.Replace(retentionReview("a.go", "B", false),
		"`NONE_SUPPLIED` - no prior feedback was supplied.",
		"`DISPOSITIONED` - prior feedback is dispositioned below.\n- **Feedback**: `"+feedbackIDs[0]+"` \u2014 `ADDRESSED` \u2014 the supplied comment was checked against shard 1.",
		1)

	runner := &shardScopedRunner{retentionShardRunner: &retentionShardRunner{responses: map[string]retentionShardResponse{
		"1": {review: primaryReview, trace: retentionTrace("s1-primary", 10, 2)},
		"2": {review: retentionReview("b.go", "B", false), trace: retentionTrace("s2-primary", 10, 2)},
	}}}
	framework := oneshot.NewFramework(nil, nil).WithAgentRunner(runner)

	opts := retentionOptions()
	opts.concurrency = 1
	opts.engine = engine
	opts.imageParts = []model.ContentPart{{Type: "image_url", ImageURL: &model.ImageURL{URL: imageURL, Detail: "high"}}}

	result, _, err := runPRReviewSharded(context.Background(), framework, opts, prCtx, nil, retentionShards("a.go", "b.go"), silentReviewProgress{})
	if err != nil {
		t.Fatalf("runPRReviewSharded() error = %v", err)
	}
	if result == nil || result.parsed == nil || result.incomplete {
		t.Fatalf("result = %#v, want complete parsed result", result)
	}
	if len(runner.calls) != 2 {
		t.Fatalf("captured %d shard calls, want primary and secondary", len(runner.calls))
	}
	primary, secondary := runner.calls["1"], runner.calls["2"]

	// The supplied image rides only on the primary shard; the secondary is
	// told so in its prompt instead of silently lacking the attachment.
	if len(primary.opts.ImageParts) != 1 || primary.opts.ImageParts[0].ImageURL == nil || primary.opts.ImageParts[0].ImageURL.URL != imageURL {
		t.Fatalf("primary shard images = %#v, want the single supplied image", primary.opts.ImageParts)
	}
	if len(secondary.opts.ImageParts) != 0 {
		t.Fatalf("secondary shard images = %#v, want none", secondary.opts.ImageParts)
	}
	const primaryImageNote = "The primary shard reviews the user-supplied screenshots."
	if strings.Contains(primary.prompt, primaryImageNote) || !strings.Contains(secondary.prompt, primaryImageNote) {
		t.Fatalf("primary-only image note misplaced: primary has note=%v, secondary has note=%v",
			strings.Contains(primary.prompt, primaryImageNote), strings.Contains(secondary.prompt, primaryImageNote))
	}

	// Feedback escalates only the primary shard's local plan to the standard
	// strategy; the equally small secondary shard stays on the focused plan
	// rather than inheriting the PR-wide feedback escalation.
	if primary.opts.MaxIterations != 5 || primary.opts.ReasoningMaxTokens != 1536 {
		t.Fatalf("primary plan = %d iterations / %d reasoning tokens, want standard 5/1536 (has_feedback)",
			primary.opts.MaxIterations, primary.opts.ReasoningMaxTokens)
	}
	if secondary.opts.MaxIterations != 4 || secondary.opts.ReasoningMaxTokens != 1024 {
		t.Fatalf("secondary plan = %d iterations / %d reasoning tokens, want focused 4/1024 (no local feedback)",
			secondary.opts.MaxIterations, secondary.opts.ReasoningMaxTokens)
	}
}

func TestRunPRReviewSharded_SharesOneSpendCeiling(t *testing.T) {
	for _, tc := range []struct {
		name          string
		concurrency   int
		firstCost     float64
		secondCost    float64
		wantSecondCap float64
	}{
		{"concurrent reservations", 2, 0.25, 0.25, 0.25},
		{"reclaims unused spend", 1, 0.10, 0.35, 0.40},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := retentionTempGitHead(t)
			withFakeGH(t, head)
			first, second := retentionTrace("first", 900, 100), retentionTrace("second", 900, 100)
			first.Cost, second.Cost = tc.firstCost, tc.secondCost
			runner := &budgetShardRunner{
				retentionShardRunner: &retentionShardRunner{responses: map[string]retentionShardResponse{
					"1": {review: retentionReview("a.go", "B", false), trace: first},
					"2": {review: retentionReview("b.go", "B", false), trace: second},
				}},
				budgets: make(chan float64, 4),
			}
			framework := oneshot.NewFramework(nil, nil).WithAgentRunner(runner)
			opts := retentionOptions()
			opts.concurrency, opts.maxCostUSD = tc.concurrency, 0.50
			result, _, err := runPRReviewSharded(t.Context(), framework, opts, retentionPRContext(head, "a.go", "b.go"), nil, retentionShards("a.go", "b.go"), silentReviewProgress{})
			if err != nil || result == nil || result.incomplete || result.trace == nil || result.trace.Cost > opts.maxCostUSD {
				t.Fatalf("review = %+v, error = %v, want complete review within $%.2f", result, err, opts.maxCostUSD)
			}
			if len(runner.budgets) != 2 {
				t.Fatalf("observed %d allocations, want two", len(runner.budgets))
			}
			firstCap, secondCap := <-runner.budgets, <-runner.budgets
			if math.Abs(firstCap-0.25) > 1e-9 || math.Abs(secondCap-tc.wantSecondCap) > 1e-9 {
				t.Fatalf("allocations = %.2f/%.2f, want 0.25/%.2f", firstCap, secondCap, tc.wantSecondCap)
			}
		})
	}
}

type retentionShardResponse struct {
	review     string
	err        error
	incomplete bool
	trace      *transparency.Trace
	tools      []oneshot.AgentToolCall
	commands   []model.CommandExecutionEvidence
	delay      time.Duration
	waitFor    <-chan struct{}
	notifyDone chan<- struct{}
}

func (r *retentionShardRunner) Run(ctx context.Context, _, task string, _ []string, _ oneshot.AgentExecutionOpts) (*oneshot.AgentResult, error) {
	r.calls.Add(1)
	shard := retentionPromptShard(task)
	response := r.responses[shard]
	if response.notifyDone != nil {
		defer close(response.notifyDone)
	}
	if response.waitFor != nil {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-response.waitFor:
		}
	}
	if response.delay > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(response.delay):
		}
	}
	return &oneshot.AgentResult{
		Response:          response.review,
		Incomplete:        response.incomplete,
		Trace:             response.trace,
		ToolCalls:         response.tools,
		ExecutionEvidence: response.commands,
	}, response.err
}

func (r *retentionShardRunner) CollectAgentEvidence(context.Context, []oneshot.AgentEvidenceRequest, oneshot.AgentExecutionOpts) ([]oneshot.AgentToolCall, error) {
	return nil, nil
}

func retentionPromptShard(prompt string) string {
	for _, line := range strings.Split(prompt, "\n") {
		if strings.HasPrefix(line, "## Pull Request (shard ") {
			parts := strings.Fields(line)
			if len(parts) >= 5 {
				return parts[4]
			}
		}
	}
	return ""
}

func TestRunPRReviewShardedRetainsOutOfOrderShardTraceAndEvidence(t *testing.T) {
	head := retentionTempGitHead(t)
	withFakeGH(t, head)

	exit := 0
	shard2Done := make(chan struct{})
	runner := &retentionShardRunner{responses: map[string]retentionShardResponse{
		"1": {
			review: retentionReview("a.go", "B", false),
			trace:  retentionTrace("s1-primary", 10, 2),
			tools:  []oneshot.AgentToolCall{{ID: "tool-s1", Name: "read_file", Success: true}},
			commands: []model.CommandExecutionEvidence{{
				Command: "go test ./a", Status: "completed", ExitCode: &exit,
			}},
			waitFor: shard2Done,
		},
		"2": {
			review:     retentionReview("b.go", "B", false),
			trace:      retentionTrace("s2-primary", 40, 5),
			tools:      []oneshot.AgentToolCall{{ID: "tool-s2", Name: "search_text", Success: true}},
			notifyDone: shard2Done,
		},
	}}
	framework := oneshot.NewFramework(nil, nil).WithAgentRunner(runner).WithApprovalCriticRunner(runner)

	result, _, err := runPRReviewSharded(context.Background(), framework, retentionOptions(), retentionPRContext(head, "a.go", "b.go"), nil, retentionShards("a.go", "b.go"), silentReviewProgress{})
	if err != nil {
		t.Fatalf("runPRReviewSharded() error = %v", err)
	}
	if result == nil || result.parsed == nil || result.incomplete {
		t.Fatalf("result = %#v, want complete parsed result", result)
	}
	if result.attempts != 2 || result.primary != 2 || result.criticAttempts != 0 {
		t.Fatalf("attempt counts = %d/%d/%d, want total 2 primary 2 critic 0", result.attempts, result.primary, result.criticAttempts)
	}
	if got := result.trace.Attempts; len(got) != 2 ||
		got[0].Phase != "shard 1/primary" ||
		got[1].Phase != "shard 2/primary" {
		t.Fatalf("trace attempts = %#v, want deterministic flattened shard order", got)
	}
	if result.trace.Tokens.Input != 50 || result.trace.Tokens.Output != 7 {
		t.Fatalf("tokens = %#v, want aggregate input/output 50/7", result.trace.Tokens)
	}
	if len(result.toolEvidence) != 2 || len(result.commandEvidence) != 1 {
		t.Fatalf("evidence counts = tools:%d commands:%d, want 2/1", len(result.toolEvidence), len(result.commandEvidence))
	}
}

func TestRunPRReviewShardedFailureRetainsPriorAndFailedShardWork(t *testing.T) {
	head := retentionTempGitHead(t)
	exit := 1
	runner := &retentionShardRunner{responses: map[string]retentionShardResponse{
		"1": {
			review: retentionReview("a.go", "B", false),
			trace:  retentionTrace("s1-primary", 5, 1),
			tools:  []oneshot.AgentToolCall{{ID: "tool-s1", Name: "read_file", Success: true}},
		},
		"2": {
			review:     retentionReview("b.go", "B", false),
			err:        errors.New("provider stopped mid-run"),
			incomplete: true,
			trace:      retentionTrace("s2-primary", 7, 1),
			commands:   []model.CommandExecutionEvidence{{Command: "go test ./b", Status: "failed", ExitCode: &exit}},
		},
		"3": {review: retentionReview("c.go", "B", false), delay: 100 * time.Millisecond},
	}}
	framework := oneshot.NewFramework(nil, nil).WithAgentRunner(runner)
	opts := retentionOptions()
	opts.concurrency = 1

	result, _, err := runPRReviewSharded(context.Background(), framework, opts, retentionPRContext(head, "a.go", "b.go", "c.go"), nil, retentionShards("a.go", "b.go", "c.go"), silentReviewProgress{})
	if err == nil {
		t.Fatal("runPRReviewSharded() error = nil, want shard failure")
	}
	if result == nil || !result.incomplete || result.parsed != nil {
		t.Fatalf("result = %#v, want incomplete unparsed result", result)
	}
	for _, want := range []string{"Incomplete review", "Shard 1 draft", "Shard 2 draft", "tool-s1", "go test ./b", "provider stopped mid-run"} {
		if !strings.Contains(result.reviewText, want) {
			t.Fatalf("salvaged review missing %q:\n%s", want, result.reviewText)
		}
	}
	if strings.Contains(result.reviewText, "Shard 3 draft") {
		t.Fatalf("not-started shard was rendered:\n%s", result.reviewText)
	}
	if got := result.trace.Attempts; len(got) != 2 || got[0].Phase != "shard 1/primary" || got[1].Phase != "shard 2/primary" {
		t.Fatalf("trace attempts = %#v, want completed shards only", got)
	}
}

func TestRunPRReviewShardedRetainsEvidenceOnRevalidationFailure(t *testing.T) {
	head := retentionTempGitHead(t)
	runner := &retentionShardRunner{responses: map[string]retentionShardResponse{
		"1": {
			review: retentionReview("a.go", "B", false),
			trace:  retentionTrace("s1-primary", 11, 2),
			tools:  []oneshot.AgentToolCall{{ID: "tool-s1", Name: "read_file", Success: true}},
		},
	}}
	framework := oneshot.NewFramework(nil, nil).WithAgentRunner(runner)
	ctx := retentionPRContext(head, "a.go")
	ctx.CIAdmission = reviewpolicy.CIAdmissionReceipt{}

	result, _, err := runPRReviewSharded(context.Background(), framework, retentionOptions(), ctx, nil, retentionShards("a.go"), silentReviewProgress{})
	if err == nil {
		t.Fatal("runPRReviewSharded() error = nil, want revalidation failure")
	}
	if result == nil || !result.incomplete || result.parsed != nil {
		t.Fatalf("result = %#v, want incomplete unparsed result", result)
	}
	if result.trace == nil || len(result.trace.Attempts) != 1 || result.trace.Attempts[0].Phase != "shard 1/primary" {
		t.Fatalf("trace = %#v, want retained shard trace", result.trace)
	}
	if !strings.Contains(result.reviewText, "captured CI admission receipt") || !strings.Contains(result.reviewText, "tool-s1") {
		t.Fatalf("incomplete revalidation review missing retained diagnostics:\n%s", result.reviewText)
	}
}

func TestRunPRReviewSharded_ContinuesAfterTruncation(t *testing.T) {
	head := retentionTempGitHead(t)
	withFakeGH(t, head)
	prefix := "visible prefix from first shard " + strings.Repeat("retained text ", 350) + "end of truncated draft"
	partialTrace := retentionTrace("first", 10, 4)
	partialTrace.Content = ""
	runner := &shardScopedRunner{retentionShardRunner: &retentionShardRunner{responses: map[string]retentionShardResponse{
		"1": {review: prefix, trace: partialTrace, incomplete: true, err: errors.New("model response was truncated at its output limit")},
		"2": {review: retentionReview("b.go", "B", false), trace: retentionTrace("second", 10, 4)},
	}}}
	framework := oneshot.NewFramework(nil, nil).WithAgentRunner(runner)
	opts := retentionOptions()
	opts.concurrency = 1
	opts.outputTokenLimit = 4000
	result, _, err := runPRReviewSharded(t.Context(), framework, opts, retentionPRContext(head, "a.go", "b.go"), nil, retentionShards("a.go", "b.go"), silentReviewProgress{})
	if err == nil || result == nil || !result.incomplete || result.parsed != nil {
		t.Fatalf("result = %#v, err = %v, want an incomplete review", result, err)
	}
	for _, text := range []string{prefix, "Shard 2 draft"} {
		if !strings.Contains(result.reviewText, text) {
			t.Errorf("salvaged review omitted %.40q", text)
		}
	}
	if len(runner.calls) != 2 || runner.calls["2"].opts.MaxOutputTokens != 4000 || !runner.calls["2"].opts.FixedOutputLimit {
		t.Fatalf("shard requests = %#v, want both shards under the 4,000-token limit", runner.calls)
	}
}

func TestRunPRReviewSharded_DepletedRequestBudget(t *testing.T) {
	head := retentionTempGitHead(t)
	withFakeGH(t, head)
	runner := &retentionShardRunner{responses: map[string]retentionShardResponse{
		"1": {review: retentionReview("a.go", "A", false), trace: retentionTrace("first", 10, 4)},
		"2": {review: retentionReview("b.go", "B", false), trace: retentionTrace("second", 10, 4)},
	}}
	framework := oneshot.NewFramework(nil, nil).WithAgentRunner(runner)
	opts := retentionOptions()
	opts.concurrency = 1
	opts.requestBudget = &agentloop.RequestBudget{}
	result, _, err := runPRReviewSharded(t.Context(), framework, opts, retentionPRContext(head, "a.go", "b.go"), nil, retentionShards("a.go", "b.go"), silentReviewProgress{})
	if runner.calls.Load() != 0 {
		t.Fatalf("runner calls = %d, want 0", runner.calls.Load())
	}
	if err == nil || result == nil || !result.incomplete || result.parsed != nil {
		t.Fatalf("result = %#v, err = %v, want an incomplete review with nil parsed", result, err)
	}
	if result.attempts != 0 {
		t.Fatalf("attempts = %d, want 0", result.attempts)
	}
	for _, text := range []string{"shard 1: review model request budget exhausted before shard preparation", "shard 2: review model request budget exhausted before shard preparation"} {
		if !strings.Contains(err.Error(), text) {
			t.Errorf("error %q does not name %q", err.Error(), text)
		}
	}
	if strings.Contains(strings.ToLower(result.reviewText), "approve") {
		t.Errorf("reviewText contains an approval: %q", result.reviewText)
	}
}

func TestRunPRReviewSharded_RequestBudgetDispatchTable(t *testing.T) {
	paths := []string{"a.go", "b.go", "c.go", "d.go", "e.go", "f.go", "g.go", "h.go"}
	for _, tt := range []struct {
		requests int
	}{
		{requests: 1},
		{requests: 2},
		{requests: 8},
	} {
		t.Run(fmt.Sprintf("requests_%d_of_8", tt.requests), func(t *testing.T) {
			head := retentionTempGitHead(t)
			withFakeGH(t, head)
			responses := make(map[string]retentionShardResponse, len(paths))
			for i, path := range paths {
				resp := retentionShardResponse{review: retentionReview(path, "B", false), trace: retentionTrace(fmt.Sprintf("shard-%d", i+1), 10, 4)}
				if i == 0 {
					resp.delay = 5 * time.Millisecond
				}
				responses[fmt.Sprintf("%d", i+1)] = resp
			}
			runner := &retentionShardRunner{responses: responses}
			framework := oneshot.NewFramework(nil, nil).WithAgentRunner(runner)
			opts := retentionOptions()
			opts.tokenBudget = agentloop.NewTokenBudget(100000, 4096)
			opts.requestBudget = agentloop.NewRequestBudget(tt.requests)
			result, _, err := runPRReviewSharded(t.Context(), framework, opts, retentionPRContext(head, paths...), nil, retentionShards(paths...), silentReviewProgress{})
			if runner.calls.Load() != int32(tt.requests) {
				t.Fatalf("runner calls = %d, want %d dispatched requests", runner.calls.Load(), tt.requests)
			}
			if tt.requests == len(paths) {
				return
			}
			if err == nil || result == nil || !result.incomplete || result.parsed != nil {
				t.Fatalf("result = %#v, err = %v, want incomplete review with nil parsed (ineligible for approval)", result, err)
			}
			for i := tt.requests; i < len(paths); i++ {
				for _, text := range []string{fmt.Sprintf("shard %d:", i+1), paths[i]} {
					if !strings.Contains(err.Error(), text) {
						t.Errorf("error %q does not contain %q for skipped shard %d", err.Error(), text, i+1)
					}
				}
			}
			if strings.Contains(err.Error(), "shard 1: skipped") || strings.Contains(err.Error(), "shard 1: review model request budget exhausted") || strings.Contains(err.Error(), "shard 1: review model request budget exhausted before shard preparation") {
				t.Errorf("error %q must not report the reviewed primary shard as skipped", err.Error())
			}
		})
	}
}

func TestRunPRReviewSharded_SkippedShardsReportUnreviewedPaths(t *testing.T) {
	head := retentionTempGitHead(t)
	withFakeGH(t, head)
	runner := &retentionShardRunner{responses: map[string]retentionShardResponse{
		"1": {review: retentionReview("a.go", "A", false), trace: retentionTrace("first", 10, 4)},
		"2": {review: retentionReview("b.go", "B", false), trace: retentionTrace("second", 10, 4)},
	}}
	framework := oneshot.NewFramework(nil, nil).WithAgentRunner(runner)
	opts := retentionOptions()
	opts.concurrency = 2
	opts.requestBudget = &agentloop.RequestBudget{}
	result, _, err := runPRReviewSharded(t.Context(), framework, opts, retentionPRContext(head, "a.go", "b.go"), nil, retentionShards("a.go", "b.go"), silentReviewProgress{})
	if runner.calls.Load() != 0 {
		t.Fatalf("runner calls = %d, want 0", runner.calls.Load())
	}
	if err == nil || result == nil || !result.incomplete || result.parsed != nil {
		t.Fatalf("result = %#v, err = %v, want an incomplete review with nil parsed", result, err)
	}
	for _, text := range []string{"shard 1:", "a.go", "shard 2:", "b.go", "unreviewed"} {
		if !strings.Contains(err.Error(), text) {
			t.Errorf("error %q does not contain %q (skipped shard paths must be reported)", err.Error(), text)
		}
	}
}

func TestAggregatePRShardTracesFlattensNestedPrimaryAndCriticAttempts(t *testing.T) {
	primary1 := retentionTrace("s1-primary-1", 10, 2)
	primary1.ModelExecutions = []transparency.ExecutionIdentityTrace{retentionExecutionIdentity("req-1", "sel-1", "provider-1", "resp-model-1", "resp-1", false)}
	primary2 := retentionTrace("s1-primary-2", 20, 3)
	primary2.ModelExecutions = []transparency.ExecutionIdentityTrace{retentionExecutionIdentity("req-2", "sel-2", "provider-2", "resp-model-2", "resp-2", false)}
	critic := retentionTrace("s1-critic-1", 30, 4)
	critic.ModelExecutions = []transparency.ExecutionIdentityTrace{retentionExecutionIdentity("req-3", "sel-3", "provider-3", "resp-model-3", "resp-3", true)}
	primary3 := retentionTrace("s2-primary-1", 40, 5)
	primary3.ModelExecutions = []transparency.ExecutionIdentityTrace{retentionExecutionIdentity("req-4", "sel-4", "provider-4", "resp-model-4", "resp-4", false)}

	shardResults := []*reviewCommandResult{
		{
			attempts:       3,
			primary:        2,
			criticAttempts: 1,
			trace: &transparency.Trace{Attempts: []transparency.TraceAttempt{
				{Phase: "primary", Attempt: 1, ValidationError: "repair", Trace: primary1},
				{Phase: "primary", Attempt: 2, Trace: primary2},
				{Phase: "approval critic", Attempt: 1, Trace: critic},
			}},
		},
		{
			attempts: 1,
			primary:  1,
			trace: &transparency.Trace{Attempts: []transparency.TraceAttempt{
				{Phase: "primary", Attempt: 1, Trace: primary3},
			}},
		},
	}
	result := (&reviewCommandResult{trace: aggregatePRShardTraces(shardResults)}).withShardedReviewEvidence(shardResults)

	if result.attempts != 4 || result.primary != 3 || result.criticAttempts != 1 {
		t.Fatalf("counts = %d/%d/%d, want total 4 primary 3 critic 1", result.attempts, result.primary, result.criticAttempts)
	}
	if got := result.trace.Attempts; len(got) != 4 ||
		got[0].Phase != "shard 1/primary" ||
		got[1].Phase != "shard 1/primary" ||
		got[2].Phase != "shard 1/approval critic" ||
		got[3].Phase != "shard 2/primary" {
		t.Fatalf("trace attempts = %#v, want flattened primary/critic attempts", got)
	}
	if result.trace.Tokens.Input != 100 || result.trace.Tokens.Output != 14 {
		t.Fatalf("tokens = %#v, want aggregate input/output 100/14", result.trace.Tokens)
	}
	for _, attempt := range result.trace.Attempts {
		if len(attempt.Trace.Attempts) != 0 {
			t.Fatalf("nested attempts leaked into aggregate: %#v", attempt)
		}
	}
	want := []transparency.ExecutionIdentityTrace{
		retentionExecutionIdentity("req-1", "sel-1", "provider-1", "resp-model-1", "resp-1", false),
		retentionExecutionIdentity("req-2", "sel-2", "provider-2", "resp-model-2", "resp-2", false),
		retentionExecutionIdentity("req-3", "sel-3", "provider-3", "resp-model-3", "resp-3", true),
		retentionExecutionIdentity("req-4", "sel-4", "provider-4", "resp-model-4", "resp-4", false),
	}
	if got := result.trace.ModelExecutions; len(got) != len(want) {
		t.Fatalf("model executions = %#v, want %d identities", got, len(want))
	} else {
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("model execution %d = %#v, want %#v", i, got[i], want[i])
			}
		}
	}
	primary1.ModelExecutions[0].ResponseID = "mutated"
	if result.trace.ModelExecutions[0].ResponseID != "resp-1" ||
		result.trace.Attempts[0].Trace.ModelExecutions[0].ResponseID != "resp-1" {
		t.Fatalf("aggregate retained aliased identities: top=%#v attempt=%#v",
			result.trace.ModelExecutions, result.trace.Attempts[0].Trace.ModelExecutions)
	}
}

func TestPRShardTraceRetentionHandlesNilAndTypedNilResults(t *testing.T) {
	var typedNil *commands.ReviewAgentResult
	shards := []*reviewCommandResult{
		nil,
		reviewResultFromAgent(&oneshot.RunResult{Value: typedNil}, nil),
		{trace: &transparency.Trace{ID: "plain", Tokens: transparency.TokenUsage{Input: 3, Output: 4}}},
	}

	trace := aggregatePRShardTraces(shards)
	if trace == nil || len(trace.Attempts) != 1 {
		t.Fatalf("aggregate trace = %#v, want only nonnil trace", trace)
	}
	if got := trace.Attempts[0].Phase; got != "shard 3" {
		t.Fatalf("phase = %q, want shard 3", got)
	}
	if shards[1].reviewText != "" || shards[1].parsed != nil {
		t.Fatalf("typed nil shard result = %#v, want empty result", shards[1])
	}
}

func retentionOptions() automatedReviewOptions {
	return automatedReviewOptions{
		concurrency:          2,
		maxRetries:           1,
		modelID:              "test-model",
		reasoningEffort:      "low",
		depth:                reviewDepthSpot,
		costPerMillionTokens: 0,
	}
}

func retentionShards(paths ...string) diffsignal.ShardResult {
	shards := make([]diffsignal.Shard, 0, len(paths))
	for _, path := range paths {
		shards = append(shards, diffsignal.Shard{Files: []string{path}, Context: "diff --git a/" + path + " b/" + path})
	}
	return diffsignal.ShardResult{Shards: shards}
}

func retentionPRContext(head string, paths ...string) *commands.PRContext {
	pr := &commands.PRInfo{
		Number:     1,
		Title:      "Retention",
		Author:     "octo",
		State:      "OPEN",
		URL:        "https://github.com/acme/repo/pull/1",
		Host:       "github.com",
		Repository: "acme/repo",
		BaseBranch: "main",
		BaseSHA:    "base-sha",
		HeadBranch: "feature",
		HeadSHA:    head,
		CIStatus:   "unknown",
	}
	ctx := &commands.PRContext{PR: pr, Files: paths, CIProvenance: "pull request head", CIRevision: head}
	admission, err := reviewpolicy.NewCIAdmissionReceipt(reviewpolicy.CIAdmissionInput{
		Expectation:               ctx.CIAdmissionExpectation(),
		RequiredContextsAvailable: true,
	})
	if err != nil {
		panic(err)
	}
	ctx.CIAdmission = admission
	return ctx
}

func retentionReview(path, grade string, approved bool) string {
	approvedLine := "NO"
	if approved {
		approvedLine = "YES"
	}
	return fmt.Sprintf(`## Grade: %s

## Summary
Shard coverage is complete.

## CI Status
- Build: UNAVAILABLE
- Tests: UNAVAILABLE

## Coverage
- **File**: %s%s%s - reviewed this shard.
- **Feedback disposition**: %sNONE_SUPPLIED%s - no prior feedback was supplied.
- **Verification**: Not supplied; source inspection only.
- **Completeness**: COMPLETE

## Invariant Audit
- Checked the shard contract.

## Falsification
- **Strongest plausible failure**: this shard was skipped.
- **Evidence**: the shard coverage ledger names the file.
- **Conclusion**: DISPROVED.

## Findings
None.

## Verdict
- **Approved**: %s
- **Blockers**: None
- **Suggestions**: None`, grade, "`", path, "`", "`", "`", approvedLine)
}

func retentionTrace(id string, input, output int) *transparency.Trace {
	return &transparency.Trace{
		ID:        id,
		Timestamp: time.Unix(1, 0),
		Duration:  time.Second,
		Tokens:    transparency.TokenUsage{Input: input, Output: output},
		Content:   id + " content",
	}
}

func retentionExecutionIdentity(requested, selected, provider, responseModel, responseID string, conflicted bool) transparency.ExecutionIdentityTrace {
	return transparency.ExecutionIdentityTrace{
		RequestedModel: requested,
		SelectedModel:  selected,
		ProviderID:     provider,
		ResponseModel:  responseModel,
		ResponseID:     responseID,
		Conflicted:     conflicted,
	}
}

func retentionTempGitHead(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	retentionRun(t, dir, "git", "init")
	retentionRun(t, dir, "git", "config", "user.email", "retention@example.test")
	retentionRun(t, dir, "git", "config", "user.name", "Retention Test")
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write a.go: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write b.go: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "c.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write c.go: %v", err)
	}
	retentionRun(t, dir, "git", "add", ".")
	retentionRun(t, dir, "git", "commit", "-m", "initial")
	output := retentionRun(t, dir, "git", "rev-parse", "HEAD")
	t.Chdir(dir)
	return strings.TrimSpace(string(output))
}

func retentionRun(t *testing.T, dir, name string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, output)
	}
	return output
}

func withFakeGH(t *testing.T, head string, comments ...commands.PRComment) {
	t.Helper()
	dir := t.TempDir()
	nodes := make([]map[string]any, 0, len(comments))
	for _, comment := range comments {
		nodes = append(nodes, map[string]any{
			"id": comment.ID, "body": comment.Body, "author": map[string]string{"login": comment.Author},
		})
	}
	encoded, err := json.Marshal(nodes)
	if err != nil {
		t.Fatal(err)
	}
	graphComments := fmt.Sprintf(`{"data":{"viewer":{"login":"buckbot"},"repository":{"pullRequest":{"comments":{"pageInfo":{"hasNextPage":false},"nodes":%s}}}}}`, encoded)
	commentsPath := filepath.Join(dir, "comments.json")
	if err := os.WriteFile(commentsPath, []byte(graphComments), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BUCKLEY_TEST_GH_COMMENTS", commentsPath)
	script := filepath.Join(dir, "gh")
	body := fmt.Sprintf(`#!/bin/sh
args="$*"
if echo "$args" | grep -q 'pr view'; then
  printf '%%s\n' '{"number":1,"url":"https://github.com/acme/repo/pull/1","baseRefName":"main","baseRefOid":"base-sha","headRefName":"feature","headRefOid":"%s","reviewDecision":""}'
  exit 0
fi
if echo "$args" | grep -q 'pr checks'; then
  printf '[]\n'
  exit 0
fi
if echo "$args" | grep -q 'issues/1/comments'; then
  printf '[]\n'
  exit 0
fi
if echo "$args" | grep -q 'pulls/1/reviews'; then
  printf '[]\n'
  exit 0
fi
if echo "$args" | grep -q 'pulls/1/comments'; then
  printf '[]\n'
  exit 0
fi
if echo "$args" | grep -q 'reviewThreads'; then
  printf '%%s\n' '{"data":{"viewer":{"login":"buckbot"},"repository":{"pullRequest":{"reviewThreads":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[]}}}}}'
  exit 0
fi
if echo "$args" | grep -q 'reviews'; then
  printf '%%s\n' '{"data":{"repository":{"pullRequest":{"reviews":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[]}}}}}'
  exit 0
fi
if echo "$args" | grep -q 'comments'; then
  cat "$BUCKLEY_TEST_GH_COMMENTS"
  exit 0
fi
printf 'unexpected gh args: %%s\n' "$args" >&2
exit 1
`, head)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}
