package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/oneshot"
	"m31labs.dev/buckley/pkg/rules"
	"m31labs.dev/buckley/pkg/storage"
	"m31labs.dev/buckley/pkg/transparency"
)

const (
	oneshotBackendAPI = "api"

	envOneshotBackend     = "BUCKLEY_ONESHOT_BACKEND"
	envCommitBackend      = "BUCKLEY_COMMIT_BACKEND"
	envPRBackend          = "BUCKLEY_PR_BACKEND"
	envReviewBackend      = "BUCKLEY_REVIEW_BACKEND"
	envCodexCommand       = "BUCKLEY_CODEX_COMMAND"
	envClaudeCommand      = "BUCKLEY_CLAUDE_COMMAND"
	envAgyCommand         = "BUCKLEY_AGY_COMMAND"
	envAntigravityCommand = "BUCKLEY_ANTIGRAVITY_COMMAND"
)

func resolveOneshotBackend(commandName, flagValue string) (string, error) {
	value := strings.TrimSpace(flagValue)
	if value == "" {
		switch commandName {
		case "commit":
			value = strings.TrimSpace(os.Getenv(envCommitBackend))
		case "pr":
			value = strings.TrimSpace(os.Getenv(envPRBackend))
		case "review", "review-pr", "buckbot":
			value = strings.TrimSpace(os.Getenv(envReviewBackend))
		}
	}
	if value == "" {
		value = strings.TrimSpace(os.Getenv(envOneshotBackend))
	}
	if value == "" {
		value = oneshotBackendAPI
	}

	value = strings.ToLower(value)
	if value == oneshotBackendAPI {
		return oneshotBackendAPI, nil
	}
	value = oneshot.NormalizeCLIBackend(value)
	switch value {
	case oneshot.CLIBackendCodex, oneshot.CLIBackendClaude, oneshot.CLIBackendAntigravity:
		return value, nil
	default:
		return "", fmt.Errorf("unsupported backend %q (use api, codex, claude, or antigravity/agy)", value)
	}
}

func resolveReviewBackend(flagValue string) (string, error) {
	backend, err := resolveOneshotBackend("review", flagValue)
	if err != nil {
		return "", err
	}
	switch backend {
	case oneshotBackendAPI, oneshot.CLIBackendCodex, oneshot.CLIBackendAntigravity:
		return backend, nil
	default:
		return "", fmt.Errorf("unsupported review backend %q (use api, codex, or antigravity/agy)", backend)
	}
}

func initOneshotDependencies(backend string) (*config.Config, *model.Manager, *storage.Store, error) {
	if backend == oneshotBackendAPI {
		return initDependenciesFn()
	}

	ensureBuckleyRuntimeIgnored()
	cfg, err := loadConfiguredConfig()
	if err != nil {
		return nil, nil, nil, withExitCode(fmt.Errorf("failed to load config: %w", err), 2)
	}
	configureToolEncoding(cfg)

	cwd, err := os.Getwd()
	if err != nil {
		return nil, nil, nil, err
	}
	if _, _, err := ensureProjectTrust(cfg, cwd); err != nil {
		return nil, nil, nil, fmt.Errorf("applying project trust: %w", err)
	}

	return cfg, nil, nil, nil
}

func resolveCommitModelID(flagValue string, cfg *config.Config, backend string) string {
	if modelID := explicitModelID(flagValue, "BUCKLEY_MODEL_COMMIT"); modelID != "" {
		return normalizeCLIModelID(normalizeModelIDWithReasoning(cfg, modelID), backend)
	}
	if backend != oneshotBackendAPI {
		return ""
	}
	if cfg != nil {
		return cfg.GetUtilityCommitModel()
	}
	return ""
}

func resolvePRModelID(flagValue string, cfg *config.Config, backend string) string {
	if modelID := explicitModelID(flagValue, "BUCKLEY_MODEL_PR"); modelID != "" {
		return normalizeCLIModelID(normalizeModelIDWithReasoning(cfg, modelID), backend)
	}
	if backend != oneshotBackendAPI {
		return ""
	}
	if cfg != nil {
		return cfg.GetUtilityPRModel()
	}
	return ""
}

func explicitModelID(flagValue, envName string) string {
	if value := strings.TrimSpace(flagValue); value != "" {
		return value
	}
	return strings.TrimSpace(os.Getenv(envName))
}

func newOneshotToolInvoker(backend, commandName, modelID string, cfg *config.Config, mgr *model.Manager, ledger *transparency.CostLedger) (oneshot.ToolInvoker, error) {
	if backend != oneshotBackendAPI {
		backend = oneshot.NormalizeCLIBackend(backend)
	}
	switch backend {
	case oneshotBackendAPI:
		if mgr == nil {
			return nil, fmt.Errorf("oneshot API backend requires model manager")
		}
		route, err := mgr.ResolveModelRoute(modelID)
		if err != nil {
			return nil, fmt.Errorf("resolve oneshot model route: %w", err)
		}
		if route.ProviderID == "codex" {
			return newCodexRouteToolInvoker(route, modelID, cfg)
		}
		if route.ProviderID == "agy" {
			return newAgyRouteToolInvoker(route, modelID, cfg)
		}
		providerID := route.ProviderID
		pricing, pricingUnknown := resolveOneshotToolPricing(route, mgr)
		requestProfile, diagnostic := resolveOneshotRequestProfileWithDiagnostic(commandName, cfg, routeReasoningChecker{manager: mgr, route: route}, route.SelectedModel)
		if diagnostic != "" {
			fmt.Fprintln(os.Stderr, diagnostic)
		}
		client, err := oneshotClientForProvider(mgr, modelID, providerID, cfg.OneshotDataPolicy())
		if err != nil {
			return nil, err
		}
		return oneshot.NewInvoker(oneshot.InvokerConfig{
			Client:         client,
			Model:          modelID,
			Provider:       providerID,
			Route:          route,
			RequestProfile: requestProfile,
			Pricing:        pricing,
			PricingUnknown: pricingUnknown,
			Ledger:         ledger,
		}), nil
	case oneshot.CLIBackendCodex, oneshot.CLIBackendClaude, oneshot.CLIBackendAntigravity:
		return oneshot.NewCLIInvoker(oneshot.CLIInvokerConfig{
			Backend:         backend,
			Command:         cliCommandForBackend(backend),
			Model:           modelID,
			ReasoningEffort: cliReasoningEffort(cfg, backend),
		})
	default:
		return nil, fmt.Errorf("unsupported backend %q", backend)
	}
}

// newCodexRouteToolInvoker serves a codex-provider route with the Codex CLI
// invoker. The provider answers chat turns with free text and never returns
// tool calls, so a DefaultInvoker over it can only end in "model did not call
// the tool". The CLI invoker constrains the reply with --output-schema, the
// same path the explicit codex backend uses, and keeps the route's model, the
// provider's configured command, and the configured reasoning effort.
func newCodexRouteToolInvoker(route model.ModelRoute, requestedModel string, cfg *config.Config) (oneshot.ToolInvoker, error) {
	selected := route.SelectedModel
	if strings.TrimSpace(selected) == "" {
		selected = requestedModel
	}
	cliModel := normalizeCLIModelID(selected, oneshot.CLIBackendCodex)
	if cliModel == "default" {
		cliModel = ""
	}

	command := ""
	if cfg != nil {
		command = strings.TrimSpace(cfg.Providers.Codex.Command)
	}
	if command == "" {
		command = cliCommandForBackend(oneshot.CLIBackendCodex)
	}

	return oneshot.NewCLIInvoker(oneshot.CLIInvokerConfig{
		Backend:         oneshot.CLIBackendCodex,
		Command:         command,
		Model:           cliModel,
		ReasoningEffort: cliReasoningEffort(cfg, oneshot.CLIBackendCodex),
		ExtraArgs:       []string{"--sandbox", "read-only", "--ephemeral", "-c", `approval_policy="never"`},
	})
}

// newAgyRouteToolInvoker serves an agy-provider route with the Antigravity CLI
// invoker in plan mode, mirroring newCodexRouteToolInvoker for codex routes.
func newAgyRouteToolInvoker(route model.ModelRoute, requestedModel string, cfg *config.Config) (oneshot.ToolInvoker, error) {
	selected := route.SelectedModel
	if strings.TrimSpace(selected) == "" {
		selected = requestedModel
	}
	cliModel := normalizeCLIModelID(selected, oneshot.CLIBackendAntigravity)
	if cliModel == "default" {
		cliModel = ""
	}

	command := ""
	if cfg != nil {
		command = strings.TrimSpace(cfg.Providers.Agy.Command)
	}
	if command == "" {
		command = cliCommandForBackend(oneshot.CLIBackendAntigravity)
	}

	return oneshot.NewCLIInvoker(oneshot.CLIInvokerConfig{
		Backend:         oneshot.CLIBackendAntigravity,
		Command:         command,
		Model:           cliModel,
		ReasoningEffort: cliReasoningEffort(cfg, oneshot.CLIBackendAntigravity),
		ExtraArgs:       []string{"--mode", "plan"},
	})
}

func resolveOneshotToolPricing(route model.ModelRoute, mgr *model.Manager) (transparency.ModelPricing, bool) {
	if route.ProviderID == "codex" || route.ProviderID == "agy" {
		return transparency.ModelPricing{}, false
	}
	if mgr == nil {
		return transparency.ModelPricing{}, true
	}
	info, err := mgr.GetModelInfoForRoute(route)
	if err != nil || info == nil || !info.PricingKnown {
		return transparency.ModelPricing{}, true
	}
	return transparency.ModelPricing{
		InputPerMillion:       info.Pricing.Prompt,
		OutputPerMillion:      info.Pricing.Completion,
		CachedInputPerMillion: info.Pricing.CacheRead,
		CacheWritePerMillion:  info.Pricing.CacheWrite,
	}, false
}

func resolveOneshotRequestProfile(commandName string, cfg *config.Config, checker model.ReasoningChecker, modelID string) oneshot.RequestProfile {
	profile, _ := resolveOneshotRequestProfileWithDiagnostic(commandName, cfg, checker, modelID)
	return profile
}

func resolveOneshotRequestProfileWithDiagnostic(commandName string, cfg *config.Config, checker model.ReasoningChecker, modelID string) (oneshot.RequestProfile, string) {
	commandName = strings.ToLower(strings.TrimSpace(commandName))
	engine, engineErr := rules.NewEngine()
	profile := fallbackOneshotRequestProfile()
	if engineErr == nil {
		if resolved, err := resolveOneshotTransportProfile(engine, commandName); err == nil {
			profile = resolved
		}
	}

	if modelID == "" || checker == nil {
		return profile, ""
	}

	resolver, hasCapability := checker.(interface {
		ResolveReasoningCapability(string) model.CapabilityResolution
	})
	var capability model.CapabilityResolution
	if hasCapability {
		capability = resolver.ResolveReasoningCapability(modelID)
	}
	profile, compatibilityDiagnostic := applyOneshotReasoningCompatibility(engine, profile, capability)
	if oneshotReasoningDisabled(cfg) {
		if checker.SupportsReasoning(modelID) {
			profile.Reasoning = &model.ReasoningConfig{Enabled: boolPointer(false)}
		}
		return profile, ""
	}

	if hasCapability {
		if capability.State == model.CapabilityUnknown {
			if effort := counterfactualOneshotReasoningEffort(cfg, engine, modelID, commandName); effort != "" {
				return profile, unknownReasoningDiagnostic(capability, modelID)
			}
			return profile, ""
		}
		if !capability.Supported() {
			return profile, ""
		}
	} else if !checker.SupportsReasoning(modelID) {
		return profile, ""
	}

	if effort := model.ResolveReasoningEffortForTask(cfg, checker, engine, modelID, "execution", commandName); effort != "" {
		profile.Reasoning = &model.ReasoningConfig{Effort: effort}
	}
	return profile, compatibilityDiagnostic
}

func fallbackOneshotRequestProfile() oneshot.RequestProfile {
	return oneshot.RequestProfile{
		MaxOutputTokens: 4096,
		RequireTool:     true,
		Temperature:     float64Pointer(0.2),
	}
}

func resolveOneshotTransportProfile(engine *rules.Engine, commandName string) (oneshot.RequestProfile, error) {
	if engine == nil {
		return oneshot.RequestProfile{}, fmt.Errorf("oneshot policy unavailable")
	}
	result, err := engine.EvalStrategy("oneshot", "oneshot_policy", map[string]any{
		"command": commandName,
	})
	if err != nil {
		return oneshot.RequestProfile{}, err
	}
	profile := oneshot.RequestProfile{
		MaxOutputTokens: policyInt(result.Params["max_output_tokens"]),
		RequireTool:     policyBool(result.Params["require_tool"]),
	}
	if temperature := policyFloat(result.Params["temperature"]); temperature > 0 {
		profile.Temperature = float64Pointer(temperature)
	}
	return profile, nil
}

func oneshotReasoningDisabled(cfg *config.Config) bool {
	if cfg == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Models.Reasoning)) {
	case "off", "none":
		return true
	default:
		return false
	}
}

type supportedReasoningChecker struct{}

func (supportedReasoningChecker) SupportsReasoning(string) bool { return true }

// routeReasoningChecker projects reasoning metadata from one already-selected
// route. The input model ID is intentionally ignored: aliases must not cause
// request policy to consult a different catalog entry than dispatch will use.
type routeReasoningChecker struct {
	manager *model.Manager
	route   model.ModelRoute
}

func (c routeReasoningChecker) SupportsReasoning(string) bool {
	return c.manager != nil && c.manager.SupportsReasoningForRoute(c.route)
}

func (c routeReasoningChecker) ResolveReasoningCapability(string) model.CapabilityResolution {
	if c.manager == nil {
		return model.CapabilityResolution{}
	}
	return c.manager.ResolveReasoningCapabilityForRoute(c.route)
}

func counterfactualOneshotReasoningEffort(cfg *config.Config, engine *rules.Engine, modelID, commandName string) string {
	return model.ResolveReasoningEffortForTask(cfg, supportedReasoningChecker{}, engine, modelID, "execution", commandName)
}

func unknownReasoningDiagnostic(capability model.CapabilityResolution, requestedModel string) string {
	modelLabel := boundedDiagnosticLabel(capability.Model)
	if modelLabel == "" {
		modelLabel = boundedDiagnosticLabel(requestedModel)
	}
	providerLabel := boundedDiagnosticLabel(capability.ProviderID)
	switch {
	case modelLabel != "" && providerLabel != "":
		return fmt.Sprintf("buckley: reasoning disabled for %s on %s; capability metadata is unavailable", modelLabel, providerLabel)
	case modelLabel != "":
		return fmt.Sprintf("buckley: reasoning disabled for %s; capability metadata is unavailable", modelLabel)
	default:
		return "buckley: reasoning disabled; capability metadata is unavailable"
	}
}

func boundedDiagnosticLabel(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r)
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_' || r == '.' || r == '/':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
		if b.Len() >= 80 {
			break
		}
	}
	return b.String()
}

func float64Pointer(value float64) *float64 { return &value }

func boolPointer(value bool) *bool { return &value }

func policyInt(value any) int {
	switch v := value.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return 0
	}
}

func policyFloat(value any) float64 {
	switch v := value.(type) {
	case float64:
		return v
	case float32:
		return float64(v)
	case int:
		return float64(v)
	case int64:
		return float64(v)
	default:
		return 0
	}
}

func policyBool(value any) bool {
	v, _ := value.(bool)
	return v
}

// resolveOneshotEffort resolves operator overrides; an empty result retains config policy.
func resolveOneshotEffort(commandName, flagValue string) (string, error) {
	value := strings.TrimSpace(flagValue)
	if value == "" {
		value = strings.TrimSpace(os.Getenv("BUCKLEY_EFFORT_" + strings.ToUpper(commandName)))
	}
	if value == "" {
		value = strings.TrimSpace(os.Getenv("BUCKLEY_ONESHOT_EFFORT"))
	}
	value = strings.ToLower(value)
	switch value {
	case "", "low", "medium", "high", "xhigh", "max":
		return value, nil
	default:
		return "", fmt.Errorf("unsupported reasoning effort %q (use low, medium, high, xhigh, or max)", value)
	}
}

// defaultOneshotTimeout bounds the generation of one commit message or PR
// text. The limit covers every model attempt of the run (three, plus the
// attempts of each fallback model), and a PR prompt carries up to 300,000 bytes
// of diff. The earlier limit of two minutes cut runs that needed a retry, so
// callers wrapped the command in a longer timeout of their own.
const defaultOneshotTimeout = 5 * time.Minute

// resolveOneshotTimeout returns the time limit for one generation: the
// --timeout flag when it was given (flagValue above zero), then
// BUCKLEY_TIMEOUT_<COMMAND>, then BUCKLEY_ONESHOT_TIMEOUT, then
// defaultOneshotTimeout. The variables let a caller set the limit once instead
// of on every call.
func resolveOneshotTimeout(commandName string, flagValue time.Duration) (time.Duration, error) {
	if flagValue < 0 {
		return 0, fmt.Errorf("--timeout must be a positive duration, got %s", flagValue)
	}
	if flagValue > 0 {
		return flagValue, nil
	}
	for _, name := range []string{"BUCKLEY_TIMEOUT_" + strings.ToUpper(commandName), "BUCKLEY_ONESHOT_TIMEOUT"} {
		value := strings.TrimSpace(os.Getenv(name))
		if value == "" {
			continue
		}
		timeout, err := time.ParseDuration(value)
		if err != nil || timeout <= 0 {
			return 0, fmt.Errorf("%s=%q is not a positive duration such as 90s or 5m", name, value)
		}
		return timeout, nil
	}
	return defaultOneshotTimeout, nil
}

// resolveOneshotModelWithEffort resolves the model before applying an explicit
// effort. Resolution can set cfg.Models.Reasoning from a model suffix such as
// "-low"; an explicit flag or environment effort must win over that suffix.
func resolveOneshotModelWithEffort(cfg *config.Config, effort string, resolve func(*config.Config) string) (string, *config.Config) {
	modelID := resolve(cfg)
	return modelID, configWithOneshotEffort(cfg, effort)
}

func configWithOneshotEffort(cfg *config.Config, effort string) *config.Config {
	if effort == "" {
		return cfg
	}
	resolved := *cfg
	resolved.Models.Reasoning = effort
	resolved.Buckbot.Reasoning = effort
	return &resolved
}

func cliReasoningEffort(cfg *config.Config, backend string) string {
	if cfg != nil {
		switch effort := strings.ToLower(strings.TrimSpace(cfg.Models.Reasoning)); effort {
		case "off", "none":
			return ""
		case "minimal", "low", "medium", "high", "xhigh", "max":
			return effort
		}
	}
	if backend == oneshot.CLIBackendCodex {
		return "xhigh"
	}
	return ""
}

func cliCommandForBackend(backend string) string {
	switch oneshot.NormalizeCLIBackend(backend) {
	case oneshot.CLIBackendCodex:
		if command := strings.TrimSpace(os.Getenv(envCodexCommand)); command != "" {
			return command
		}
		return oneshot.CLIBackendCodex
	case oneshot.CLIBackendClaude:
		if command := strings.TrimSpace(os.Getenv(envClaudeCommand)); command != "" {
			return command
		}
		return oneshot.CLIBackendClaude
	case oneshot.CLIBackendAntigravity:
		if command := strings.TrimSpace(os.Getenv(envAgyCommand)); command != "" {
			return command
		}
		if command := strings.TrimSpace(os.Getenv(envAntigravityCommand)); command != "" {
			return command
		}
		return oneshot.CLIBackendAgy
	}
	return backend
}

func normalizeCLIModelID(modelID, backend string) string {
	if normalized, _ := config.SplitReasoningSuffix(modelID); normalized != "" {
		modelID = normalized
	}
	switch oneshot.NormalizeCLIBackend(backend) {
	case oneshot.CLIBackendCodex:
		modelID = strings.TrimPrefix(modelID, "openai/")
		return strings.TrimPrefix(modelID, "codex/")
	case oneshot.CLIBackendClaude:
		return strings.TrimPrefix(modelID, "anthropic/")
	case oneshot.CLIBackendAntigravity:
		modelID = strings.TrimPrefix(modelID, "antigravity/")
		modelID = strings.TrimPrefix(modelID, "agy/")
		return strings.TrimPrefix(modelID, "google/")
	default:
		return modelID
	}
}

func describeOneshotBackend(backend, modelID string) string {
	if backend == oneshotBackendAPI {
		return fmt.Sprintf("model: %s", modelID)
	}
	if modelID != "" {
		return fmt.Sprintf("backend: %s (%s)", backend, modelID)
	}
	return fmt.Sprintf("backend: %s", backend)
}

// withUtilityValidationFallbacks retains the selected primary and resolves each
// configured fallback only when validation needs it, with its own route/pricing.
func withUtilityValidationFallbacks(framework *oneshot.Framework, backend, commandName, modelID string, cfg *config.Config, mgr *model.Manager, ledger *transparency.CostLedger) *oneshot.Framework {
	if backend != oneshotBackendAPI {
		return framework
	}
	var factories []func() (oneshot.ToolInvoker, error)
	for _, fallback := range cfg.Models.FallbackChains[modelID] {
		factories = append(factories, func() (oneshot.ToolInvoker, error) {
			return newOneshotToolInvoker(backend, commandName, fallback, cfg, mgr, ledger)
		})
	}
	return framework.WithValidationFallbacks(factories...)
}
