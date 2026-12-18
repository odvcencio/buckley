package chatcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/transparency"
)

const (
	DefaultModel   = "xiaomi/mimo-v2.5-pro"
	defaultTimeout = 45 * time.Second
)

type Scenario struct {
	Description  string        `json:"description,omitempty" yaml:"description,omitempty"`
	Name         string        `json:"name,omitempty" yaml:"name,omitempty"`
	Tags         []string      `json:"tags,omitempty" yaml:"tags,omitempty"`
	Model        string        `json:"model,omitempty" yaml:"model,omitempty"`
	SystemPrompt string        `json:"system_prompt,omitempty" yaml:"system_prompt,omitempty"`
	Turns        []Turn        `json:"turns,omitempty" yaml:"turns,omitempty"`
	Timeout      time.Duration `json:"-"`
	MaxTokens    int           `json:"max_tokens,omitempty" yaml:"max_tokens,omitempty"`
	SessionID    string        `json:"session_id,omitempty" yaml:"session_id,omitempty"`
}

type Turn struct {
	User            string   `json:"user" yaml:"user"`
	WantContains    []string `json:"want_contains,omitempty" yaml:"want_contains,omitempty"`
	WantNotContains []string `json:"want_not_contains,omitempty" yaml:"want_not_contains,omitempty"`
	WantRegex       []string `json:"want_regex,omitempty" yaml:"want_regex,omitempty"`
	MinChars        int      `json:"min_chars,omitempty" yaml:"min_chars,omitempty"`
	MaxChars        int      `json:"max_chars,omitempty" yaml:"max_chars,omitempty"`
	MaxToolCalls    *int     `json:"max_tool_calls,omitempty" yaml:"max_tool_calls,omitempty"`

	compiledWantRegex []*regexp.Regexp
}

type Result struct {
	Name           string       `json:"name"`
	Model          string       `json:"model"`
	SessionID      string       `json:"session_id"`
	Passed         bool         `json:"passed"`
	Error          string       `json:"error,omitempty"`
	StartedAt      time.Time    `json:"started_at"`
	CompletedAt    time.Time    `json:"completed_at"`
	DurationMillis int64        `json:"duration_ms"`
	Usage          model.Usage  `json:"usage"`
	Turns          []TurnResult `json:"turns"`
}

type SuiteResult struct {
	Name            string      `json:"name"`
	Passed          bool        `json:"passed"`
	Error           string      `json:"error,omitempty"`
	StartedAt       time.Time   `json:"started_at"`
	CompletedAt     time.Time   `json:"completed_at"`
	DurationMillis  int64       `json:"duration_ms"`
	Usage           model.Usage `json:"usage"`
	ScenarioCount   int         `json:"scenario_count"`
	PassedScenarios int         `json:"passed_scenarios"`
	FailedScenarios int         `json:"failed_scenarios"`
	Results         []Result    `json:"results"`
}

type TurnResult struct {
	Index           int                                   `json:"index"`
	User            string                                `json:"user"`
	Text            string                                `json:"text"`
	Model           string                                `json:"model"`
	Latency         time.Duration                         `json:"-"`
	LatencyMillis   int64                                 `json:"latency_ms"`
	Usage           model.Usage                           `json:"usage"`
	Finish          string                                `json:"finish,omitempty"`
	Err             string                                `json:"error,omitempty"`
	ToolCalls       int                                   `json:"tool_calls"`
	Reasoning       bool                                  `json:"reasoning"`
	CharLength      int                                   `json:"char_length"`
	ModelExecutions []transparency.ExecutionIdentityTrace `json:"model_executions,omitempty"`
	Passed          bool                                  `json:"passed"`
	Checks          []CheckResult                         `json:"checks,omitempty"`
}

type CheckResult struct {
	Name    string `json:"name"`
	Passed  bool   `json:"passed"`
	Message string `json:"message,omitempty"`
}

type Runner struct {
	Client model.CompletionClient
}

type ScenarioSelector struct {
	IDs          []string
	NameContains []string
	Tags         []string
}

type scenarioFile struct {
	Description   string   `json:"description" yaml:"description"`
	Name          string   `json:"name" yaml:"name"`
	Tags          []string `json:"tags" yaml:"tags"`
	Model         string   `json:"model" yaml:"model"`
	SystemPrompt  string   `json:"system_prompt" yaml:"system_prompt"`
	Turns         []Turn   `json:"turns" yaml:"turns"`
	Timeout       string   `json:"timeout" yaml:"timeout"`
	TimeoutMillis int64    `json:"timeout_ms" yaml:"timeout_ms"`
	MaxTokens     int      `json:"max_tokens" yaml:"max_tokens"`
	SessionID     string   `json:"session_id" yaml:"session_id"`
}

func DefaultScenario(modelID string) Scenario {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		modelID = DefaultModel
	}
	return Scenario{
		Description: "Built-in Buckley multi-turn chat continuity check.",
		Name:        "multi-turn-chat",
		Tags:        []string{"chat", "smoke"},
		Model:       modelID,
		Timeout:     defaultTimeout,
		MaxTokens:   256,
		SessionID:   "buckley-chat-check",
		SystemPrompt: strings.Join([]string{
			"You are participating in a Buckley chat health check.",
			"Answer plainly and include requested sentinel tokens exactly.",
		}, " "),
		Turns: []Turn{
			{
				User:         "Reply with the exact token BUCKLEY_CHAT_CHECK_ONE and no markdown.",
				WantContains: []string{"BUCKLEY_CHAT_CHECK_ONE"},
				MinChars:     8,
			},
			{
				User:         "Name the exact token requested in the previous user message, then include BUCKLEY_CHAT_CHECK_TWO.",
				WantContains: []string{"BUCKLEY_CHAT_CHECK_ONE", "BUCKLEY_CHAT_CHECK_TWO"},
				MinChars:     16,
			},
		},
	}
}

func LoadScenarioFile(path string) (Scenario, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return Scenario{}, fmt.Errorf("chat check scenario path is required")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Scenario{}, fmt.Errorf("read chat check scenario: %w", err)
	}

	file, err := parseScenarioFile(path, data)
	if err != nil {
		return Scenario{}, err
	}
	if file.TimeoutMillis < 0 {
		return Scenario{}, fmt.Errorf("chat check scenario timeout_ms cannot be negative")
	}
	if file.MaxTokens < 0 {
		return Scenario{}, fmt.Errorf("chat check scenario max_tokens cannot be negative")
	}
	for i := range file.Turns {
		if err := validateTurn(&file.Turns[i], i+1); err != nil {
			return Scenario{}, err
		}
	}
	timeout, err := parseScenarioTimeout(file.Timeout, file.TimeoutMillis)
	if err != nil {
		return Scenario{}, err
	}
	if len(file.Turns) == 0 {
		return Scenario{}, fmt.Errorf("chat check scenario must define at least one turn")
	}
	return Scenario{
		Description:  file.Description,
		Name:         file.Name,
		Tags:         file.Tags,
		Model:        file.Model,
		SystemPrompt: file.SystemPrompt,
		Turns:        file.Turns,
		Timeout:      timeout,
		MaxTokens:    file.MaxTokens,
		SessionID:    file.SessionID,
	}, nil
}

func LoadScenarios(path string) ([]Scenario, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("chat check scenario path is required")
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat chat check scenario path: %w", err)
	}
	if !info.IsDir() {
		scenario, err := LoadScenarioFile(path)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(scenario.Name) == "" {
			scenario.Name = scenarioNameFromPath(filepath.Dir(path), path)
		}
		return []Scenario{scenario}, nil
	}

	files := []string{}
	if err := filepath.WalkDir(path, func(file string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if file != path && strings.EqualFold(entry.Name(), "runs") {
				return filepath.SkipDir
			}
			return nil
		}
		if !isScenarioFileName(entry.Name()) {
			return nil
		}
		files = append(files, file)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read chat check scenario directory: %w", err)
	}
	sort.Strings(files)
	if len(files) == 0 {
		return nil, fmt.Errorf("chat check scenario directory contains no JSON or YAML scenarios: %s", path)
	}

	scenarios := make([]Scenario, 0, len(files))
	for _, file := range files {
		scenario, err := LoadScenarioFile(file)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if strings.TrimSpace(scenario.Name) == "" {
			scenario.Name = scenarioNameFromPath(path, file)
		}
		scenarios = append(scenarios, scenario)
	}
	return scenarios, nil
}

func scenarioNameFromPath(root, path string) string {
	root = strings.TrimSpace(root)
	path = strings.TrimSpace(path)
	if path == "" {
		return "chat-check"
	}
	rel := filepath.Base(path)
	if root != "" {
		if candidate, err := filepath.Rel(root, path); err == nil && !strings.HasPrefix(candidate, "..") {
			rel = candidate
		}
	}
	rel = filepath.ToSlash(rel)
	rel = stripScenarioFileSuffix(rel)
	rel = strings.Trim(rel, "/")
	if rel == "" || rel == "." {
		return "chat-check"
	}
	return rel
}

func parseScenarioFile(path string, data []byte) (scenarioFile, error) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".yaml", ".yml":
		return parseYAMLScenarioFile(data)
	default:
		return parseJSONScenarioFile(data)
	}
}

func parseJSONScenarioFile(data []byte) (scenarioFile, error) {
	var file scenarioFile
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		return scenarioFile{}, fmt.Errorf("parse chat check scenario: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			err = fmt.Errorf("multiple JSON values are not supported")
		}
		return scenarioFile{}, fmt.Errorf("parse chat check scenario: %w", err)
	}
	return file, nil
}

func parseYAMLScenarioFile(data []byte) (scenarioFile, error) {
	var file scenarioFile
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&file); err != nil {
		return scenarioFile{}, fmt.Errorf("parse chat check scenario: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			err = fmt.Errorf("multiple YAML documents are not supported")
		}
		return scenarioFile{}, fmt.Errorf("parse chat check scenario: %w", err)
	}
	return file, nil
}

func isScenarioFileName(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".json", ".yaml", ".yml":
		return true
	default:
		return false
	}
}

func stripScenarioFileSuffix(path string) string {
	path = strings.TrimSuffix(path, filepath.Ext(path))
	return strings.TrimSuffix(path, ".eval")
}

func validateTurn(turn *Turn, index int) error {
	if strings.TrimSpace(turn.User) == "" {
		return fmt.Errorf("chat check scenario turn %d user prompt is required", index)
	}
	if turn.MinChars < 0 {
		return fmt.Errorf("chat check scenario turn %d min_chars cannot be negative", index)
	}
	if turn.MaxChars < 0 {
		return fmt.Errorf("chat check scenario turn %d max_chars cannot be negative", index)
	}
	if turn.MaxToolCalls != nil && *turn.MaxToolCalls < 0 {
		return fmt.Errorf("chat check scenario turn %d max_tool_calls cannot be negative", index)
	}
	if len(turn.WantRegex) == 0 {
		return nil
	}
	turn.compiledWantRegex = make([]*regexp.Regexp, len(turn.WantRegex))
	for i, pattern := range turn.WantRegex {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		compiled, err := regexp.Compile(pattern)
		if err != nil {
			return fmt.Errorf("chat check scenario turn %d invalid want_regex %q: %w", index, pattern, err)
		}
		turn.compiledWantRegex[i] = compiled
	}
	return nil
}

func FilterScenarios(scenarios []Scenario, selector ScenarioSelector) []Scenario {
	selector = normalizeScenarioSelector(selector)
	if len(selector.IDs) == 0 && len(selector.NameContains) == 0 && len(selector.Tags) == 0 {
		return append([]Scenario(nil), scenarios...)
	}

	filtered := make([]Scenario, 0, len(scenarios))
	for _, scenario := range scenarios {
		if len(selector.IDs) > 0 && !scenarioIDMatches(scenario, selector.IDs) {
			continue
		}
		if len(selector.NameContains) > 0 && !scenarioNameMatches(scenario, selector.NameContains) {
			continue
		}
		if len(selector.Tags) > 0 && !scenarioTagsMatch(scenario, selector.Tags) {
			continue
		}
		filtered = append(filtered, scenario)
	}
	return filtered
}

func (r Runner) Run(ctx context.Context, scenario Scenario) (*Result, error) {
	if r.Client == nil {
		return nil, fmt.Errorf("chat check client is required")
	}
	scenario = NormalizeScenario(scenario)
	started := time.Now()
	result := &Result{
		Name:      scenario.Name,
		Model:     scenario.Model,
		SessionID: scenario.SessionID,
		StartedAt: started,
		Turns:     make([]TurnResult, 0, len(scenario.Turns)),
	}
	defer finalizeResult(result, started)

	messages := make([]model.Message, 0, len(scenario.Turns)*2+1)
	if strings.TrimSpace(scenario.SystemPrompt) != "" {
		messages = append(messages, model.Message{Role: "system", Content: strings.TrimSpace(scenario.SystemPrompt)})
	}

	for i, turn := range scenario.Turns {
		turn.User = strings.TrimSpace(turn.User)
		if turn.User == "" {
			err := fmt.Errorf("turn %d user prompt is required", i+1)
			return failTurn(result, TurnResult{Index: i + 1}, err)
		}

		messages = append(messages, model.Message{Role: "user", Content: turn.User})
		req := model.ChatRequest{
			Model:     scenario.Model,
			Messages:  append([]model.Message(nil), messages...),
			MaxTokens: scenario.MaxTokens,
			SessionID: scenario.SessionID,
		}

		start := time.Now()
		turnCtx := ctx
		cancel := func() {}
		if scenario.Timeout > 0 {
			turnCtx, cancel = context.WithTimeout(ctx, scenario.Timeout)
		}
		resp, ctrlResult, err := r.runTurn(turnCtx, req)
		cancel()

		turnResult := TurnResult{
			Index:   i + 1,
			User:    turn.User,
			Model:   scenario.Model,
			Latency: time.Since(start),
		}
		turnResult.LatencyMillis = turnResult.Latency.Milliseconds()
		var extractErr error
		if resp != nil {
			extractErr = populateTurnResultFromResponse(&turnResult, resp, ctrlResult)
			result.Usage = model.AddUsage(result.Usage, turnResult.Usage)
		}
		if err != nil {
			return failTurn(result, turnResult, fmt.Errorf("turn %d chat completion: %w", i+1, err))
		}
		if ctrlResult.FinishReason == agentloop.FinishReasonEmptyChoices {
			err := fmt.Errorf("turn %d chat completion: %w", i+1, model.NoResponseChoicesError(req, resp))
			return failTurn(result, turnResult, err)
		}
		if extractErr != nil {
			err := fmt.Errorf("turn %d extract response text: %w", i+1, extractErr)
			return failTurn(result, turnResult, err)
		}
		choice := resp.Choices[0]
		msg := choice.Message
		text := turnResult.Text

		for _, check := range turnChecks {
			if err := check(i+1, turn, msg, text, &turnResult.Checks); err != nil {
				return failTurn(result, turnResult, err)
			}
		}

		turnResult.Passed = true
		result.Turns = append(result.Turns, turnResult)
		messages = append(messages, model.Message{
			Role:             "assistant",
			Content:          text,
			Reasoning:        msg.Reasoning,
			ReasoningDetails: msg.ReasoningDetails,
		})
	}

	return result, nil
}

// runTurn drives one scenario turn through the shared turn engine
// (pkg/agentloop.Controller), which owns request projection and the
// empty-choices distinction. A chatcheck turn is a single model round: the
// request offers no tools, and a response that carries tool calls anyway
// is observed by the turn's checks (max_tool_calls), never dispatched --
// so CallModel captures the raw response for the checks, then hands the
// engine a copy with the tool calls stripped, ending the round without a
// ToolDispatcher. The raw response is non-nil whenever the provider returned
// a response, including terminal partial response+error cases.
func (r Runner) runTurn(ctx context.Context, req model.ChatRequest) (*model.ChatResponse, *agentloop.Result, error) {
	var raw *model.ChatResponse
	ctrl, err := agentloop.NewController(agentloop.ControllerConfig{
		BuildRequest: func(context.Context, int) (model.ChatRequest, error) {
			return req, nil
		},
		CallModel: agentloop.ModelCallerFunc(func(ctx context.Context, req model.ChatRequest, _ bool) (*model.ChatResponse, error) {
			resp, err := r.Client.ChatCompletion(ctx, req)
			if resp == nil {
				if err != nil {
					return nil, err
				}
				return nil, model.NilChatResponseError(req)
			}
			raw = resp
			if len(resp.Choices) == 0 {
				return resp, err
			}
			engineCopy := *resp
			engineCopy.Choices = append([]model.Choice(nil), resp.Choices...)
			engineCopy.Choices[0].Message.ToolCalls = nil
			return &engineCopy, err
		}),
	})
	if err != nil {
		return nil, nil, err
	}
	ctrlResult, err := ctrl.Run(ctx)
	if err != nil {
		return raw, ctrlResult, err
	}
	if ctrlResult != nil && ctrlResult.FinishReason == agentloop.FinishReasonEmptyChoices {
		return raw, ctrlResult, nil
	}
	if conclusiveErr := ctrlResult.RequireConclusive(); conclusiveErr != nil {
		return raw, ctrlResult, conclusiveErr
	}
	return raw, ctrlResult, err
}

func populateTurnResultFromResponse(turn *TurnResult, resp *model.ChatResponse, ctrlResult *agentloop.Result) error {
	if turn == nil || resp == nil {
		return nil
	}
	if strings.TrimSpace(resp.Model) != "" {
		turn.Model = resp.Model
	}
	turn.Usage = model.AddUsage(model.Usage{}, resp.Usage)
	turn.ModelExecutions = chatcheckModelExecutionsForTrace(ctrlResult, resp)
	if len(resp.Choices) == 0 {
		return nil
	}
	choice := resp.Choices[0]
	msg := choice.Message
	text, err := model.ExtractTextContent(msg.Content)
	text = strings.TrimSpace(text)
	turn.Text = text
	turn.Finish = choice.FinishReason
	turn.ToolCalls = len(msg.ToolCalls)
	turn.Reasoning = strings.TrimSpace(msg.Reasoning) != "" || len(msg.ReasoningDetails) > 0
	turn.CharLength = len(text)
	return err
}

func chatcheckModelExecutionsForTrace(ctrlResult *agentloop.Result, resp *model.ChatResponse) []transparency.ExecutionIdentityTrace {
	if ctrlResult != nil && ctrlResult.ModelExecutions != nil {
		return chatcheckExecutionIdentitiesForTrace(ctrlResult.ModelExecutions)
	}
	if resp == nil || resp.ExecutionIdentity == nil {
		return nil
	}
	return chatcheckExecutionIdentitiesForTrace([]model.ExecutionIdentity{*resp.ExecutionIdentity})
}

func chatcheckExecutionIdentitiesForTrace(input []model.ExecutionIdentity) []transparency.ExecutionIdentityTrace {
	if input == nil {
		return nil
	}
	out := make([]transparency.ExecutionIdentityTrace, len(input))
	for i, identity := range input {
		out[i] = transparency.ExecutionIdentityTrace{
			RequestedModel: identity.RequestedModel,
			SelectedModel:  identity.SelectedModel,
			ProviderID:     identity.ProviderID,
			ResponseModel:  identity.ResponseModel,
			ResponseID:     identity.ResponseID,
			Conflicted:     identity.Conflicted,
		}
	}
	return out
}

// turnCheckFunc validates one aspect of a turn's response against turn's
// criteria, appending its CheckResult(s) to *checks. It returns the first
// failure it finds, or nil if the check passed (or didn't apply).
type turnCheckFunc func(index int, turn Turn, msg model.Message, text string, checks *[]CheckResult) error

// turnChecks runs in this exact order for every turn. Run stops at the
// first failure and aborts the whole scenario (see failTurn), so this
// ordering is an observable part of chatcheck's contract, not just an
// implementation detail.
var turnChecks = []turnCheckFunc{
	nonEmptyTextCheck,
	minCharsCheck,
	maxCharsCheck,
	containsCheck,
	notContainsCheck,
	regexCheck,
	maxToolCallsCheck,
}

func nonEmptyTextCheck(index int, _ Turn, _ model.Message, text string, checks *[]CheckResult) error {
	if text != "" {
		*checks = append(*checks, CheckResult{Name: "non_empty_text", Passed: true})
		return nil
	}
	*checks = append(*checks, CheckResult{Name: "non_empty_text", Passed: false, Message: "assistant text was empty"})
	return fmt.Errorf("turn %d returned empty assistant text", index)
}

func minCharsCheck(index int, turn Turn, _ model.Message, text string, checks *[]CheckResult) error {
	if turn.MinChars <= 0 {
		return nil
	}
	message := fmt.Sprintf("got %d chars, want at least %d", len(text), turn.MinChars)
	if len(text) < turn.MinChars {
		*checks = append(*checks, CheckResult{Name: "min_chars", Passed: false, Message: message})
		return fmt.Errorf("turn %d response too short: %s", index, message)
	}
	*checks = append(*checks, CheckResult{Name: "min_chars", Passed: true, Message: message})
	return nil
}

func maxCharsCheck(index int, turn Turn, _ model.Message, text string, checks *[]CheckResult) error {
	if turn.MaxChars <= 0 {
		return nil
	}
	message := fmt.Sprintf("got %d chars, want at most %d", len(text), turn.MaxChars)
	if len(text) > turn.MaxChars {
		*checks = append(*checks, CheckResult{Name: "max_chars", Passed: false, Message: message})
		return fmt.Errorf("turn %d response too long: %s", index, message)
	}
	*checks = append(*checks, CheckResult{Name: "max_chars", Passed: true, Message: message})
	return nil
}

func containsCheck(index int, turn Turn, _ model.Message, text string, checks *[]CheckResult) error {
	for _, want := range turn.WantContains {
		want = strings.TrimSpace(want)
		if want == "" {
			continue
		}
		if !strings.Contains(text, want) {
			*checks = append(*checks, CheckResult{Name: "contains", Passed: false, Message: fmt.Sprintf("missing %q", want)})
			return fmt.Errorf("turn %d response missing %q", index, want)
		}
		*checks = append(*checks, CheckResult{Name: "contains", Passed: true, Message: fmt.Sprintf("found %q", want)})
	}
	return nil
}

func notContainsCheck(index int, turn Turn, _ model.Message, text string, checks *[]CheckResult) error {
	for _, forbidden := range turn.WantNotContains {
		forbidden = strings.TrimSpace(forbidden)
		if forbidden == "" {
			continue
		}
		if strings.Contains(text, forbidden) {
			*checks = append(*checks, CheckResult{Name: "not_contains", Passed: false, Message: fmt.Sprintf("found forbidden text %q", forbidden)})
			return fmt.Errorf("turn %d response included forbidden text %q", index, forbidden)
		}
		*checks = append(*checks, CheckResult{Name: "not_contains", Passed: true, Message: fmt.Sprintf("did not find %q", forbidden)})
	}
	return nil
}

func regexCheck(index int, turn Turn, _ model.Message, text string, checks *[]CheckResult) error {
	for i, pattern := range turn.WantRegex {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		var re *regexp.Regexp
		if i < len(turn.compiledWantRegex) {
			re = turn.compiledWantRegex[i]
		}
		if re == nil || re.String() != pattern {
			var err error
			re, err = regexp.Compile(pattern)
			if err != nil {
				wrapped := fmt.Errorf("turn %d invalid response regex %q: %w", index, pattern, err)
				*checks = append(*checks, CheckResult{Name: "regex", Passed: false, Message: wrapped.Error()})
				return wrapped
			}
		}
		if !re.MatchString(text) {
			*checks = append(*checks, CheckResult{Name: "regex", Passed: false, Message: fmt.Sprintf("did not match %q", pattern)})
			return fmt.Errorf("turn %d response did not match regex %q", index, pattern)
		}
		*checks = append(*checks, CheckResult{Name: "regex", Passed: true, Message: fmt.Sprintf("matched %q", pattern)})
	}
	return nil
}

func maxToolCallsCheck(index int, turn Turn, msg model.Message, _ string, checks *[]CheckResult) error {
	if turn.MaxToolCalls == nil {
		return nil
	}
	toolCalls := len(msg.ToolCalls)
	message := fmt.Sprintf("got %d tool calls, want at most %d", toolCalls, *turn.MaxToolCalls)
	if toolCalls > *turn.MaxToolCalls {
		*checks = append(*checks, CheckResult{Name: "max_tool_calls", Passed: false, Message: message})
		return fmt.Errorf("turn %d used too many tool calls: got %d, want at most %d", index, toolCalls, *turn.MaxToolCalls)
	}
	*checks = append(*checks, CheckResult{Name: "max_tool_calls", Passed: true, Message: message})
	return nil
}

func (r Runner) RunSuite(ctx context.Context, name string, scenarios []Scenario) (*SuiteResult, error) {
	if r.Client == nil {
		return nil, fmt.Errorf("chat check client is required")
	}
	if len(scenarios) == 0 {
		return nil, fmt.Errorf("chat check suite requires at least one scenario")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "chat-check-suite"
	}
	started := time.Now()
	suite := &SuiteResult{
		Name:          name,
		StartedAt:     started,
		ScenarioCount: len(scenarios),
		Results:       make([]Result, 0, len(scenarios)),
	}
	defer finalizeSuiteResult(suite, started)

	failures := make([]string, 0)
	for _, scenario := range scenarios {
		normalized := NormalizeScenario(scenario)
		result, err := r.Run(ctx, normalized)
		if result == nil {
			result = &Result{
				Name:      normalized.Name,
				Model:     normalized.Model,
				SessionID: normalized.SessionID,
				Error:     errString(err),
				StartedAt: time.Now(),
			}
			finalizeResult(result, result.StartedAt)
		}
		suite.Results = append(suite.Results, *result)
		suite.Usage = model.AddUsage(suite.Usage, result.Usage)
		if err != nil || !result.Passed {
			failures = append(failures, normalized.Name)
		}
	}
	if len(failures) > 0 {
		return suite, fmt.Errorf("chat check suite failed: %d of %d scenarios failed: %s", len(failures), len(scenarios), strings.Join(failures, ", "))
	}
	return suite, nil
}

func failTurn(result *Result, turn TurnResult, err error) (*Result, error) {
	if err == nil {
		err = fmt.Errorf("chat check failed")
	}
	safeErr := chatcheckResultError(err)
	turn.Err = safeErr
	turn.Passed = false
	if result != nil {
		result.Error = safeErr
		result.Turns = append(result.Turns, turn)
	}
	return result, err
}

func chatcheckResultError(err error) string {
	if err == nil {
		return ""
	}
	var incomplete *agentloop.IncompleteTurnError
	if errors.As(err, &incomplete) && incomplete != nil {
		return agentloop.PresentIncompleteResult(err).Message
	}
	return err.Error()
}

func finalizeSuiteResult(result *SuiteResult, started time.Time) {
	if result == nil {
		return
	}
	completed := time.Now()
	result.CompletedAt = completed
	result.DurationMillis = completed.Sub(started).Milliseconds()
	result.PassedScenarios = 0
	result.FailedScenarios = 0
	for _, scenario := range result.Results {
		if scenario.Passed {
			result.PassedScenarios++
		} else {
			result.FailedScenarios++
		}
	}
	result.Passed = result.ScenarioCount > 0 && result.FailedScenarios == 0 && len(result.Results) == result.ScenarioCount
	if !result.Passed && result.Error == "" {
		result.Error = fmt.Sprintf("%d of %d scenarios failed", result.FailedScenarios, result.ScenarioCount)
	}
}

func finalizeResult(result *Result, started time.Time) {
	if result == nil {
		return
	}
	completed := time.Now()
	result.CompletedAt = completed
	result.DurationMillis = completed.Sub(started).Milliseconds()
	if result.Error != "" || len(result.Turns) == 0 {
		result.Passed = false
		return
	}
	for _, turn := range result.Turns {
		if !turn.Passed || strings.TrimSpace(turn.Err) != "" {
			result.Passed = false
			return
		}
	}
	result.Passed = true
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func NormalizeScenario(scenario Scenario) Scenario {
	scenario.Description = strings.TrimSpace(scenario.Description)
	scenario.Name = strings.TrimSpace(scenario.Name)
	if scenario.Name == "" {
		scenario.Name = "chat-check"
	}
	scenario.Tags = normalizeTags(scenario.Tags)
	scenario.Model = strings.TrimSpace(scenario.Model)
	if scenario.Model == "" {
		scenario.Model = DefaultModel
	}
	scenario.SystemPrompt = strings.TrimSpace(scenario.SystemPrompt)
	if scenario.Timeout <= 0 {
		scenario.Timeout = defaultTimeout
	}
	if scenario.MaxTokens <= 0 {
		scenario.MaxTokens = 256
	}
	scenario.SessionID = strings.TrimSpace(scenario.SessionID)
	if scenario.SessionID == "" {
		scenario.SessionID = "buckley-chat-check"
	}
	if len(scenario.Turns) == 0 {
		defaults := DefaultScenario(scenario.Model)
		scenario.Turns = defaults.Turns
	}
	return scenario
}

func normalizeTags(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(tags))
	normalized := make([]string, 0, len(tags))
	for _, tag := range tags {
		tag = strings.ToLower(strings.TrimSpace(tag))
		if tag == "" {
			continue
		}
		if _, ok := seen[tag]; ok {
			continue
		}
		seen[tag] = struct{}{}
		normalized = append(normalized, tag)
	}
	sort.Strings(normalized)
	return normalized
}

func normalizeScenarioSelector(selector ScenarioSelector) ScenarioSelector {
	selector.IDs = normalizeSelectorIDs(selector.IDs)
	selector.Tags = normalizeTags(selector.Tags)
	selector.NameContains = normalizeSelectorTerms(selector.NameContains)
	return selector
}

func normalizeSelectorIDs(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(ids))
	normalized := make([]string, 0, len(ids))
	for _, id := range ids {
		id = filepath.ToSlash(strings.ToLower(strings.TrimSpace(id)))
		id = strings.Trim(id, "/")
		id = stripScenarioFileSuffix(id)
		if id == "" || id == "." {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		normalized = append(normalized, id)
	}
	sort.Strings(normalized)
	return normalized
}

func normalizeSelectorTerms(terms []string) []string {
	if len(terms) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(terms))
	normalized := make([]string, 0, len(terms))
	for _, term := range terms {
		term = strings.ToLower(strings.TrimSpace(term))
		if term == "" {
			continue
		}
		if _, ok := seen[term]; ok {
			continue
		}
		seen[term] = struct{}{}
		normalized = append(normalized, term)
	}
	sort.Strings(normalized)
	return normalized
}

func scenarioIDMatches(scenario Scenario, ids []string) bool {
	name := filepath.ToSlash(strings.ToLower(strings.TrimSpace(scenario.Name)))
	name = strings.Trim(name, "/")
	for _, id := range ids {
		if name == id || strings.HasPrefix(name, id+"/") {
			return true
		}
	}
	return false
}

func scenarioNameMatches(scenario Scenario, terms []string) bool {
	name := strings.ToLower(strings.TrimSpace(scenario.Name))
	description := strings.ToLower(strings.TrimSpace(scenario.Description))
	for _, term := range terms {
		if strings.Contains(name, term) || strings.Contains(description, term) {
			return true
		}
	}
	return false
}

func scenarioTagsMatch(scenario Scenario, tags []string) bool {
	if len(tags) == 0 {
		return true
	}
	scenarioTags := normalizeTags(scenario.Tags)
	if len(scenarioTags) == 0 {
		return false
	}
	tagSet := make(map[string]struct{}, len(scenarioTags))
	for _, tag := range scenarioTags {
		tagSet[tag] = struct{}{}
	}
	for _, tag := range tags {
		if _, ok := tagSet[tag]; !ok {
			return false
		}
	}
	return true
}

func parseScenarioTimeout(timeoutText string, timeoutMillis int64) (time.Duration, error) {
	timeoutText = strings.TrimSpace(timeoutText)
	if timeoutText != "" && timeoutMillis > 0 {
		return 0, fmt.Errorf("chat check scenario cannot set both timeout and timeout_ms")
	}
	if timeoutText != "" {
		timeout, err := time.ParseDuration(timeoutText)
		if err != nil {
			return 0, fmt.Errorf("parse chat check scenario timeout: %w", err)
		}
		return timeout, nil
	}
	if timeoutMillis > 0 {
		return time.Duration(timeoutMillis) * time.Millisecond, nil
	}
	return 0, nil
}
