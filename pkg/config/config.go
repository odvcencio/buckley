package config

import (
	"fmt"
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/giturl"
	"m31labs.dev/buckley/pkg/personality"
	"m31labs.dev/buckley/pkg/policy"
	"m31labs.dev/buckley/pkg/sandbox"
)

const (
	defaultOpenRouterModel        = defaultOpenRouterChatModel
	defaultOpenRouterChatModel    = "z-ai/glm-5.4"
	defaultOpenRouterUtilityModel = "qwen/qwen3.8-flash"
	defaultOpenRouterCommitModel  = defaultOpenRouterUtilityModel
	defaultBuckbotModel           = "deepseek/deepseek-v4-pro-0813"
	defaultBuckbotCriticModel     = "qwen/qwen4-max"
	// defaultDecisionsModel pins the OpenRouter Decisions API model. Only
	// exact matches, or a dated served variant such as
	// "typesafe/jev-1.13-20260917", are accepted from a response.
	defaultDecisionsModel          = "typesafe/jev-1.13"
	defaultDecisionsEndpoint       = "https://openrouter.ai/api/alpha/decisions"
	defaultOpenRouterKimi          = "moonshotai/kimi-k3.1-pro"
	defaultOpenRouterQwenMax       = "qwen/qwen4-max"
	defaultOpenAIPlanningModel     = "openai/gpt-6.2-astra"
	defaultOpenAIExecutionModel    = "openai/gpt-6.2-sol"
	defaultOpenAIReviewModel       = "openai/gpt-6.2-astra"
	defaultOpenAIUtilityModel      = "openai/gpt-6-luna"
	defaultOpenAIReasoning         = "xhigh"
	defaultAnthropicPlanningModel  = "anthropic/claude-opus-5-5"
	defaultAnthropicExecutionModel = "anthropic/claude-sonnet-5-5"
	defaultAnthropicUtilityModel   = "anthropic/claude-haiku-5-5"
	defaultGoogleModel             = "google/gemini-4-neon"
	defaultGoogleUtilityModel      = "google/gemini-4-hydrogen"
	defaultCodexPlanningModel      = "codex/gpt-6.2-astra"
	defaultCodexExecutionModel     = "codex/gpt-6.2-sol"
	defaultCodexReviewModel        = "codex/gpt-6.2-astra"
	defaultCodexModel              = "codex/gpt-6-luna"
	defaultAgyModel                = "agy/gemini-4-neon-high"
	defaultAgyReasoning            = "high"

	// MinTokenLength is the minimum recommended length for IPC authentication tokens
	MinTokenLength = 32
)

// Default configuration values exported for documentation and validation
const (
	DefaultPlanningModel  = defaultOpenRouterModel
	DefaultExecutionModel = defaultOpenRouterModel
	DefaultReviewModel    = defaultOpenRouterModel
	DefaultProvider       = "openrouter"
	DefaultExecutionMode  = ExecutionModeClassic // coordinated execution is experimental
	DefaultOneshotMode    = ExecutionModeClassic
	// DefaultOneshotDataPolicy leaves one-shot commit/PR requests to
	// OpenRouter's normal routing: no forced provider.zdr or
	// provider.data_collection field, and no goal-engine model-data-policy
	// contract enforced. Buckbot's independent openrouter_privacy_fallback
	// opt-in (see Buckbot.OpenRouterPrivacyFallback) is unaffected. Set
	// "zdr" or "deny" to opt back into the stricter, contract-enforced
	// behavior this used to apply unconditionally.
	DefaultOneshotDataPolicy = "none"
	DefaultTrustLevel        = "balanced"
	DefaultApprovalMode      = "safe"
	DefaultSessionBudget     = 10.00
	DefaultDailyBudget       = 20.00
	DefaultMonthlyBudget     = 200.00
	DefaultIPCBind           = "127.0.0.1:4488"
	DefaultCompactThreshold  = 0.75
	DefaultMaxSelfHeal       = 3
	DefaultMaxReviewCycles   = 3
	DefaultCodexModel        = defaultCodexModel
	DefaultAgyModel          = defaultAgyModel
)

type providerModelDefaults struct {
	Planning          string
	Execution         string
	Review            string
	UtilityCommit     string
	UtilityPR         string
	UtilityCompaction string
	UtilityTodoPlan   string
}

var providerDefaultModels = map[string]providerModelDefaults{
	"openrouter": {
		Planning:          defaultOpenRouterChatModel,
		Execution:         defaultOpenRouterChatModel,
		Review:            defaultOpenRouterChatModel,
		UtilityCommit:     defaultOpenRouterCommitModel,
		UtilityPR:         defaultOpenRouterUtilityModel,
		UtilityCompaction: defaultOpenRouterUtilityModel,
		UtilityTodoPlan:   defaultOpenRouterUtilityModel,
	},
	"openai": {
		Planning:          defaultOpenAIPlanningModel,
		Execution:         defaultOpenAIExecutionModel,
		Review:            defaultOpenAIReviewModel,
		UtilityCommit:     defaultOpenAIUtilityModel,
		UtilityPR:         defaultOpenAIUtilityModel,
		UtilityCompaction: defaultOpenAIUtilityModel,
		UtilityTodoPlan:   defaultOpenAIUtilityModel,
	},
	"anthropic": tieredDefaults(defaultAnthropicPlanningModel, defaultAnthropicExecutionModel, defaultAnthropicUtilityModel),
	"google":    tieredDefaults(defaultGoogleModel, defaultGoogleModel, defaultGoogleUtilityModel),
	"codex": {
		Planning:          defaultCodexPlanningModel,
		Execution:         defaultCodexExecutionModel,
		Review:            defaultCodexReviewModel,
		UtilityCommit:     defaultCodexModel,
		UtilityPR:         defaultCodexModel,
		UtilityCompaction: defaultCodexModel,
		UtilityTodoPlan:   defaultCodexModel,
	},
	"agy": providerDefaults(defaultAgyModel),
}

var providerDefaultReasoning = map[string]string{
	"openai": defaultOpenAIReasoning,
	"codex":  defaultOpenAIReasoning,
	"agy":    defaultAgyReasoning,
}

func providerDefaults(modelID string) providerModelDefaults {
	return providerModelDefaults{
		Planning:          modelID,
		Execution:         modelID,
		Review:            modelID,
		UtilityCommit:     modelID,
		UtilityPR:         modelID,
		UtilityCompaction: modelID,
		UtilityTodoPlan:   modelID,
	}
}

// tieredDefaults uses planning for planning and review, execution for
// execution, and utility for the utility roles.
func tieredDefaults(planning, execution, utility string) providerModelDefaults {
	return providerModelDefaults{
		Planning:          planning,
		Execution:         execution,
		Review:            planning,
		UtilityCommit:     utility,
		UtilityPR:         utility,
		UtilityCompaction: utility,
		UtilityTodoPlan:   utility,
	}
}

// Config represents the complete Buckley configuration
type Config struct {
	Models         ModelConfig          `yaml:"models"`
	Providers      ProviderConfig       `yaml:"providers"`
	PromptCache    PromptCacheConfig    `yaml:"prompt_cache"`
	Encoding       EncodingConfig       `yaml:"encoding"`
	Personality    PersonalityConfig    `yaml:"personality"`
	Memory         MemoryConfig         `yaml:"memory"`
	Scratch        ScratchConfig        `yaml:"scratch"`
	Embeddings     EmbeddingsConfig     `yaml:"embeddings"`
	Orchestrator   OrchestratorConfig   `yaml:"orchestrator"`
	Execution      ExecutionModeConfig  `yaml:"execution"`
	Oneshot        OneshotModeConfig    `yaml:"oneshot"`
	RLM            RLMConfig            `yaml:"rlm"`
	Approval       ApprovalConfig       `yaml:"approval"`
	Sandbox        SandboxConfig        `yaml:"sandbox"`
	Permissions    PermissionsConfig    `yaml:"permissions"`
	Postures       PosturesConfig       `yaml:"postures"`
	ToolMiddleware ToolMiddlewareConfig `yaml:"tool_middleware"`
	Tools          ToolsConfig          `yaml:"tools"`
	Hooks          PluginHooksConfig    `yaml:"hooks"`
	MCP            MCPConfig            `yaml:"mcp"`
	ACP            ACPConfig            `yaml:"acp"`
	Worktrees      WorktreeConfig       `yaml:"worktrees"`
	Experiment     ExperimentConfig     `yaml:"experiment"`
	Batch          BatchConfig          `yaml:"batch"`
	// GitClone is pkg/giturl.ClonePolicy, outside pkg/config, so its
	// fields can't carry an env struct tag; envGitClone (config_env.go)
	// owns all seven of its env vars instead.
	GitClone       giturl.ClonePolicy `yaml:"git_clone"`
	IPC            IPCConfig          `yaml:"ipc"`
	CostManagement CostConfig         `yaml:"cost_management"`
	RetryPolicy    RetryPolicy        `yaml:"retry_policy"`
	Artifacts      ArtifactsConfig    `yaml:"artifacts"`
	Workflow       WorkflowConfig     `yaml:"workflow"`
	Compaction     CompactionConfig   `yaml:"compaction"`
	UI             UIConfig           `yaml:"ui"`
	WebUI          WebUIConfig        `yaml:"web_ui"`
	Commenting     CommentingConfig   `yaml:"commenting"`
	GitEvents      GitEventsConfig    `yaml:"git_events"`
	Buckbot        BuckbotConfig      `yaml:"buckbot"`
	Review         ReviewConfig       `yaml:"review"`
	Decisions      DecisionsConfig    `yaml:"decisions"`
	Input          InputConfig        `yaml:"input"`
	Diagnostics    DiagnosticsConfig  `yaml:"diagnostics"`
	Notify         NotifyConfig       `yaml:"notify"`
	Launch         LaunchConfig       `yaml:"launch"`
	Retention      RetentionConfig    `yaml:"retention"`
	Resources      ResourceConfig     `yaml:"resources"`

	// Context Fabric / durable agent runtime scaffolding. All flags default
	// off or to current (legacy) behavior; no runtime code reads these yet.
	ContextFabric    ContextFabricConfig    `yaml:"context_fabric"`
	AgentController  AgentControllerConfig  `yaml:"agent_controller"`
	AdaptiveProtocol AdaptiveProtocolConfig `yaml:"adaptive_protocol"`
	AgentOperations  AgentOperationsConfig  `yaml:"agent_operations"`
	Metrics          MetricsConfig          `yaml:"metrics"`
}

// LaunchConfig contains operator-owned admission contracts for unattended
// launches. Workspace project configuration is never consulted by the launch
// operator loader.
type LaunchConfig struct {
	WorkerImage LaunchWorkerImageConfig `yaml:"worker_image"`
}

// LaunchWorkerImageConfig pins the exact locally installed worker image that
// launch admission may create. Reference must be a canonical repo@sha256
// value; ImageID, OS, and Architecture are compared with Docker's inspection
// result before the workspace is mounted.
type LaunchWorkerImageConfig struct {
	Reference           string `yaml:"reference"`
	ImageID             string `yaml:"image_id"`
	OS                  string `yaml:"os"`
	Architecture        string `yaml:"architecture"`
	ModuleLockSHA256    string `yaml:"module_lock_sha256"`
	ToolchainLockSHA256 string `yaml:"toolchain_lock_sha256"`
	ArtifactDir         string `yaml:"artifact_dir"`
}

// LaunchOperatorConfig is the bounded projection consumed by launch
// preflight. It deliberately excludes credentials and ordinary project
// settings.
type LaunchOperatorConfig struct {
	WorkerImage LaunchWorkerImageConfig
	Diagnostics DiagnosticsConfig
}

// NotifyConfig controls async notifications for human-in-the-loop workflows
type NotifyConfig struct {
	Enabled  bool           `yaml:"enabled" env:"BUCKLEY_NOTIFY_ENABLED"`
	Telegram TelegramConfig `yaml:"telegram"`
	Slack    SlackConfig    `yaml:"slack"`
}

// TelegramConfig configures Telegram notifications. BotToken implicitly
// enables Telegram when set (see the envTelegram hook in config_env.go),
// so this whole struct is hook-owned rather than tag-dispatched.
type TelegramConfig struct {
	Enabled  bool   `yaml:"enabled"`   // BUCKLEY_TELEGRAM_ENABLED
	BotToken string `yaml:"bot_token"` // BUCKLEY_TELEGRAM_BOT_TOKEN, from @BotFather
	ChatID   string `yaml:"chat_id"`   // BUCKLEY_TELEGRAM_CHAT_ID, user or group chat ID
}

// SlackConfig configures Slack notifications. WebhookURL implicitly
// enables Slack when set (see the envSlack hook in config_env.go), so
// this whole struct is hook-owned rather than tag-dispatched.
type SlackConfig struct {
	Enabled    bool   `yaml:"enabled"`     // BUCKLEY_SLACK_ENABLED
	WebhookURL string `yaml:"webhook_url"` // BUCKLEY_SLACK_WEBHOOK_URL, incoming webhook URL
	Channel    string `yaml:"channel"`     // BUCKLEY_SLACK_CHANNEL, optional channel override
}

// ModelConfig defines model preferences
type ModelConfig struct {
	Planning        string              `yaml:"planning" env:"BUCKLEY_MODEL_PLANNING"`
	Execution       string              `yaml:"execution" env:"BUCKLEY_MODEL_EXECUTION"`
	Light           string              `yaml:"light" env:"BUCKLEY_MODEL_LIGHT"`
	Review          string              `yaml:"review" env:"BUCKLEY_MODEL_REVIEW"`
	Curated         []string            `yaml:"curated"`
	VisionFallback  []string            `yaml:"vision_fallback"` // Ordered list of vision models to try
	FallbackChains  map[string][]string `yaml:"fallback_chains"`
	DefaultProvider string              `yaml:"default_provider"` // Default provider (openrouter, openai, anthropic, google, codex, agy)
	// Reasoning level: "off", "minimal", "low", "medium", "high", "xhigh", "max",
	// or "" for auto-detect. BUCKLEY_MODEL_REASONING and its legacy
	// fallback BUCKLEY_REASONING are handled by the envReasoning hook
	// (config_env.go), not the generic env-tag dispatcher, because a
	// fallback var name needs hook logic.
	Reasoning string `yaml:"reasoning"`

	// ProviderContinuation opts into provider-native continuation state
	// (decision 0001) for models/providers that support it. Off by default.
	ProviderContinuation bool `yaml:"provider_continuation"`

	// Utility models for utility tasks.
	Utility UtilityModelConfig `yaml:"utility"`
}

// UtilityModelConfig defines models for utility tasks.
type UtilityModelConfig struct {
	Commit     string `yaml:"commit"`     // Model for generating commit messages
	PR         string `yaml:"pr"`         // Model for generating PR descriptions
	Compaction string `yaml:"compaction"` // Model for conversation compaction/summarization
	TodoPlan   string `yaml:"todo_plan"`  // Model for TODO planning
}

// DefaultUtilityModel is the default model for utility tasks.
const DefaultUtilityModel = defaultOpenRouterUtilityModel

// DefaultCommitModel is the default model for commit message generation.
const DefaultCommitModel = defaultOpenRouterCommitModel

// GetUtilityCommitModel returns the model for commit message generation
func (c *Config) GetUtilityCommitModel() string {
	if c.Models.Utility.Commit != "" {
		return c.Models.Utility.Commit
	}
	return DefaultCommitModel
}

// GetUtilityPRModel returns the model for PR description generation
func (c *Config) GetUtilityPRModel() string {
	if c.Models.Utility.PR != "" {
		return c.Models.Utility.PR
	}
	return DefaultUtilityModel
}

// GetUtilityCompactionModel returns the model for conversation compaction
func (c *Config) GetUtilityCompactionModel() string {
	if c.Models.Utility.Compaction != "" {
		return c.Models.Utility.Compaction
	}
	return DefaultUtilityModel
}

// GetUtilityTodoPlanModel returns the model for TODO planning
func (c *Config) GetUtilityTodoPlanModel() string {
	if c.Models.Utility.TodoPlan != "" {
		return c.Models.Utility.TodoPlan
	}
	return DefaultUtilityModel
}

// ProviderConfig defines provider settings and API keys. Every section
// below is hook-owned in config_env.go (envOpenRouterProvider,
// envOpenAIProvider, envAnthropicProvider, envGoogleProvider,
// envOllamaProvider, envOpenAICompatibleProvider, envLegacyLiteLLMProvider,
// envCodexProvider, envAgyProvider) instead of
// tag-dispatched: ProviderSettings is reused across five providers with
// different env var names and different implicit-enable rules per
// provider, so a struct tag on the shared type can't express it.
type ProviderConfig struct {
	OpenRouter       ProviderSettings       `yaml:"openrouter"`
	OpenAI           ProviderSettings       `yaml:"openai"`
	Anthropic        ProviderSettings       `yaml:"anthropic"`
	Google           ProviderSettings       `yaml:"google"`
	Ollama           ProviderSettings       `yaml:"ollama"`
	OpenAICompatible OpenAICompatibleConfig `yaml:"openai_compatible"`
	LiteLLM          LiteLLMConfig          `yaml:"litellm"`
	Codex            CodexConfig            `yaml:"codex"`
	Agy              AgyConfig              `yaml:"agy"`
	ModelRouting     map[string]string      `yaml:"model_routing"` // Maps model prefix to provider
}

// ProviderSettings contains settings for a specific provider
type ProviderSettings struct {
	Enabled bool   `yaml:"enabled"`
	APIKey  string `yaml:"api_key"`  // Can be set here or via env var
	BaseURL string `yaml:"base_url"` // Optional custom base URL
	// BYOKProviders pins OpenRouter requests to the upstream provider that
	// holds the operator's own key (OpenRouter "bring your own key").
	// Keys are model-ID prefixes or exact model IDs (for example "openai/");
	// values are OpenRouter provider slugs (for example "openai"). A matching
	// request is sent with provider.only set to that slug, so OpenRouter
	// cannot route it to an endpoint that bills OpenRouter credits instead of
	// the operator's key. Only providers.openrouter reads this field.
	BYOKProviders map[string]string `yaml:"byok_providers,omitempty"`
	// Models names models the provider's built-in catalog does not list yet,
	// bare ("claude-fable-5-2") or qualified ("anthropic/claude-fable-5-2").
	// Pricing asserts per-million-token USD prices by the same names; a
	// configured price is authoritative, so --budget and other cost-bounded
	// requests admit the model. Only providers.openai and providers.anthropic
	// read these fields.
	Models  []string                        `yaml:"models,omitempty"`
	Pricing map[string]ModelPricingOverride `yaml:"pricing,omitempty"`
}

// OpenAICompatibleConfig configures an OpenAI-compatible API provider.
type OpenAICompatibleConfig struct {
	Enabled                              bool                          `yaml:"enabled"`
	BaseURL                              string                        `yaml:"base_url"`
	APIKey                               string                        `yaml:"api_key"`
	Models                               []string                      `yaml:"models"`
	SupportedParameters                  map[string][]string           `yaml:"supported_parameters"`
	ContextLengths                       map[string]int                `yaml:"context_lengths"`
	StreamIdleTimeout                    time.Duration                 `yaml:"stream_idle_timeout"`
	StreamFirstContentTimeout            time.Duration                 `yaml:"stream_first_content_timeout"`
	StreamFirstContentMaxReasoningChunks int                           `yaml:"stream_first_content_max_reasoning_chunks"`
	Fallbacks                            map[string][]string           `yaml:"fallbacks"`
	Router                               *OpenAICompatibleRouterConfig `yaml:"router"`
	// Pricing declares operator-asserted per-million-token USD pricing for
	// models on this endpoint, keyed by the same bare model name used in
	// Models. It exists for endpoints (self-hosted, free-tier, design
	// partner) that do not publish authoritative catalog pricing. Buckley
	// treats a configured entry as authoritative, including an explicit
	// $0 entry: without it, cost-bounded requests and --budget/repair logic
	// refuse to admit a model whose catalog pricing is zero or missing,
	// because zero pricing is normally indistinguishable from "unknown".
	Pricing map[string]ModelPricingOverride `yaml:"pricing"`
	// SamplingDefaults declares per-model default sampling parameters applied
	// only when the outgoing ChatRequest leaves the field at zero.
	SamplingDefaults map[string]ModelSamplingDefaults `yaml:"sampling_defaults"`
}

// ModelSamplingDefaults declares optional per-model sampling defaults for
// OpenAI-compatible endpoints.
type ModelSamplingDefaults struct {
	Temperature       *float64 `yaml:"temperature,omitempty"`
	TopP              *float64 `yaml:"top_p,omitempty"`
	PresencePenalty   *float64 `yaml:"presence_penalty,omitempty"`
	FrequencyPenalty  *float64 `yaml:"frequency_penalty,omitempty"`
	RepetitionPenalty *float64 `yaml:"repetition_penalty,omitempty"`
}

// ModelPricingOverride is one operator-declared per-million-token USD price
// pair. See OpenAICompatibleConfig.Pricing.
type ModelPricingOverride struct {
	InputPerMillion  float64 `yaml:"input_per_million"`
	OutputPerMillion float64 `yaml:"output_per_million"`
	// Cache prices, optional. With a read and a write price set, --budget
	// admits requests that use prompt caching and prices cache reads and
	// writes instead of refusing them. cache_write_1h_per_million is the
	// Anthropic 1-hour write price, needed only with prompt_cache.retention 1h.
	CacheReadPerMillion    float64 `yaml:"cache_read_per_million,omitempty"`
	CacheWritePerMillion   float64 `yaml:"cache_write_per_million,omitempty"`
	CacheWrite1hPerMillion float64 `yaml:"cache_write_1h_per_million,omitempty"`
}

// LiteLLMConfig is the deprecated name for OpenAICompatibleConfig.
type LiteLLMConfig = OpenAICompatibleConfig

// CodexConfig configures Codex CLI as a chat provider.
type CodexConfig struct {
	Enabled bool     `yaml:"enabled"`
	Command string   `yaml:"command"`
	Models  []string `yaml:"models"`
}

// AgyConfig configures Google Antigravity CLI as a chat provider.
type AgyConfig struct {
	Enabled bool     `yaml:"enabled"`
	Command string   `yaml:"command"`
	Models  []string `yaml:"models"`
	Mode    string   `yaml:"mode"`
	Sandbox bool     `yaml:"sandbox"`
}

// OpenAICompatibleRouterConfig defines routing behavior for compatible proxies.
type OpenAICompatibleRouterConfig struct {
	Strategy       string   `yaml:"strategy"`
	NumRetries     int      `yaml:"num_retries"`
	TimeoutSeconds int      `yaml:"timeout_seconds"`
	FallbackModels []string `yaml:"fallback_models"`
}

// LiteLLMRouterConfig is the deprecated name for OpenAICompatibleRouterConfig.
type LiteLLMRouterConfig = OpenAICompatibleRouterConfig

// PromptCacheConfig controls provider prompt caching options.
type PromptCacheConfig struct {
	Enabled        bool     `yaml:"enabled"`
	Providers      []string `yaml:"providers"`
	SystemMessages int      `yaml:"system_messages"`
	TailMessages   int      `yaml:"tail_messages"`
	Key            string   `yaml:"key"`
	Retention      string   `yaml:"retention"`
}

// EncodingConfig controls serialization preferences. UseToon has two env
// vars -- BUCKLEY_USE_TOON (symmetric) and BUCKLEY_DISABLE_TOON
// (one-directional: only ever turns it off) -- so it's handled by the
// envUseToon hook (config_env.go), not the generic dispatcher.
type EncodingConfig struct {
	UseToon bool `yaml:"use_toon"`
}

// PersonalityConfig controls personality behavior
type PersonalityConfig struct {
	Enabled          bool                                     `yaml:"enabled"`
	QuirkProbability float64                                  `yaml:"quirk_probability"`
	Tone             string                                   `yaml:"tone"` // professional, friendly, quirky
	Categories       map[string]bool                          `yaml:"categories,omitempty"`
	DefaultPersona   string                                   `yaml:"default_persona"`
	PhaseOverrides   map[string]string                        `yaml:"phase_overrides"`
	Personas         map[string]personality.PersonaDefinition `yaml:"personas"`
}

// MemoryConfig controls conversation memory
type MemoryConfig struct {
	AutoCompactThreshold float64 `yaml:"auto_compact_threshold"`
	MaxCompactions       int     `yaml:"max_compactions"`
	SummaryTimeoutSecs   int     `yaml:"summary_timeout_secs"` // Timeout for compaction summarization (default: 30)
	RetrievalEnabled     bool    `yaml:"retrieval_enabled"`
	RetrievalLimit       int     `yaml:"retrieval_limit"`
	RetrievalMaxTokens   int     `yaml:"retrieval_max_tokens"`

	// M31 memory adapter scaffolding (Context Fabric spec section 27). Every
	// external adapter is optional; a missing binary or service MUST NOT
	// prevent local Buckley operation.
	RalphCompatibility bool `yaml:"ralph_compatibility"`
	HyphaeRecall       bool `yaml:"hyphae_recall"`
	// HyphaeSpace optionally pins an installed Hyphae space for this project.
	// When empty, Buckley matches the active workspace directory name.
	HyphaeSpace       string `yaml:"hyphae_space"`
	HyphaePromotion   bool   `yaml:"hyphae_promotion"`
	TillerInterchange bool   `yaml:"tiller_interchange"`
	GraftVCS          bool   `yaml:"graft_vcs"`
}

// OrchestratorConfig controls feature orchestration
type OrchestratorConfig struct {
	MaxSelfHealAttempts int    `yaml:"max_self_heal_attempts"`
	MaxReviewCycles     int    `yaml:"max_review_cycles"`
	TrustLevel          string `yaml:"trust_level" env:"BUCKLEY_TRUST_LEVEL"` // conservative, balanced, autonomous
	AutoWorkflow        bool   `yaml:"auto_workflow"`

	// Planning mode configuration
	Planning PlanningConfig `yaml:"planning"`
}

const (
	ExecutionModeClassic = "classic"
	// ExecutionModeRLM is the legacy mode key that selects coordinated
	// execution. Keep the literal stable for existing configuration.
	ExecutionModeRLM = "rlm"
)

// Durable backend names for goal execution (spec.durable-execution-dapr).
const (
	DurableBackendLocal = "local"
	DurableBackendDapr  = "dapr"

	DefaultDurableBackend = DurableBackendLocal
)

// ExecutionModeConfig controls the default execution strategy.
type ExecutionModeConfig struct {
	Mode string `yaml:"mode" env:"BUCKLEY_EXECUTION_MODE"`
	// DurableBackend selects who schedules goal turns: local (default)
	// drives them in-process; dapr schedules them as durable workflow
	// activities through a sidecar.
	DurableBackend string `yaml:"durable_backend" env:"BUCKLEY_DURABLE_BACKEND"`
	// DaprGRPCEndpoint overrides the sidecar endpoint; empty falls back
	// to DAPR_GRPC_ENDPOINT, DAPR_GRPC_PORT, then localhost:50001.
	DaprGRPCEndpoint string `yaml:"dapr_grpc_endpoint" env:"BUCKLEY_DAPR_GRPC_ENDPOINT"`
}

const DefaultUnattendedMaxContinuations = 200

// OneshotModeConfig controls the strategy for one-shot commands.
type OneshotModeConfig struct {
	// Nil selects 200 for unattended mutation sessions and zero otherwise.
	MaxContinuations *int   `yaml:"max_continuations"`
	Mode             string `yaml:"mode" env:"BUCKLEY_ONESHOT_MODE"`

	// DataPolicy controls whether the one-shot OpenRouter backend (commit,
	// PR) attaches provider privacy fields and enforces the goal-engine
	// model-data-policy contract. Valid values: "none" (default — no
	// provider.zdr/data_collection field, no contract check), "zdr" (force
	// zero data retention, relaxing only for a recognized OSS-licensed
	// workspace, matching the durable goal engine's own rule), or "deny"
	// (force non-ZDR retention with provider.data_collection=deny). See
	// DefaultOneshotDataPolicy.
	DataPolicy string `yaml:"data_policy" env:"BUCKLEY_ONESHOT_DATA_POLICY"`

	// AllowShell offers run_shell to a one-shot mutation run in a trusted
	// project even when --tools does not name it. Sandbox, approval rules and
	// approval.denied_tools still apply. Off by default.
	AllowShell bool `yaml:"allow_shell"`

	// Optional caps for one-shot runs. Zero (the default) means no cap. The
	// matching flags --max-tool-calls, --max-elapsed, --max-output-tokens and
	// --budget override them for one run.
	MaxToolCalls    int           `yaml:"max_tool_calls"`
	MaxElapsed      time.Duration `yaml:"max_elapsed"`
	MaxOutputTokens int           `yaml:"max_output_tokens"`
	BudgetUSD       float64       `yaml:"budget_usd"`
	// BudgetTokens caps spend as a token allowance priced for the run's
	// model; --budget-tokens overrides it. With BudgetUSD the smaller
	// dollar amount applies.
	BudgetTokens TokenBudget `yaml:"budget_tokens,omitempty"`
}

// RLMConfig controls Buckley's coordinator–worker runtime. The historical
// "rlm" configuration key remains for compatibility.
type RLMConfig struct {
	Coordinator RLMCoordinatorConfig     `yaml:"coordinator"`
	SubAgent    RLMSubAgentConfig        `yaml:"sub_agent"`
	Scratchpad  RLMScratchpadConfig      `yaml:"scratchpad"`
	Tiers       map[string]RLMTierConfig `yaml:"tiers"`
}

// RLMCoordinatorConfig controls coordinator behavior.
type RLMCoordinatorConfig struct {
	Model               string        `yaml:"model"`
	MaxIterations       int           `yaml:"max_iterations"`
	MaxTokensBudget     int           `yaml:"max_tokens_budget"`
	MaxWallTime         time.Duration `yaml:"max_wall_time"`
	ConfidenceThreshold float64       `yaml:"confidence_threshold"`
	// StreamPartials controls coordinator progress publication to iteration
	// hooks and rlm iteration telemetry. It does not enable text-token
	// streaming. The historical rlm configuration namespace is retained for
	// compatibility.
	StreamPartials bool `yaml:"stream_partials"`
}

// RLMSubAgentConfig controls sub-agent behavior for the coordinator–worker
// runtime.
type RLMSubAgentConfig struct {
	Model         string        `yaml:"model"`          // Model for all sub-agents (default: execution model)
	MaxConcurrent int           `yaml:"max_concurrent"` // Parallel execution limit
	Timeout       time.Duration `yaml:"timeout"`        // Per-active-task cooperative deadline; queued concurrency/rate wait is excluded and parent contexts still win.
}

// RLMScratchpadConfig controls scratchpad retention.
type RLMScratchpadConfig struct {
	MaxEntriesMemory  int           `yaml:"max_entries_memory"`
	MaxRawBytesMemory int64         `yaml:"max_raw_bytes_memory"`
	EvictionPolicy    string        `yaml:"eviction_policy"`
	DefaultTTL        time.Duration `yaml:"default_ttl"`
	PersistArtifacts  bool          `yaml:"persist_artifacts"`
	PersistDecisions  bool          `yaml:"persist_decisions"`
}

// RLMTierConfig mirrors the public, compatibility-safe subset of runtime
// tier-routing controls under the historical rlm namespace.
type RLMTierConfig struct {
	Model             string   `yaml:"model"`
	Provider          string   `yaml:"provider"`
	Models            []string `yaml:"models"`
	MaxCostPerMillion float64  `yaml:"max_cost_per_million"`
	MinContextWindow  int      `yaml:"min_context_window"`
	Prefer            []string `yaml:"prefer"`
	Requires          []string `yaml:"requires"`
}

// IsZero reports whether the RLM config is entirely unset.
func (c RLMConfig) IsZero() bool {
	return c.Coordinator.Model == "" &&
		c.Coordinator.MaxIterations == 0 &&
		c.Coordinator.MaxTokensBudget == 0 &&
		c.Coordinator.MaxWallTime == 0 &&
		c.Coordinator.ConfidenceThreshold == 0 &&
		!c.Coordinator.StreamPartials &&
		c.SubAgent.Model == "" &&
		c.SubAgent.MaxConcurrent == 0 &&
		c.SubAgent.Timeout == 0 &&
		c.Scratchpad.MaxEntriesMemory == 0 &&
		c.Scratchpad.MaxRawBytesMemory == 0 &&
		c.Scratchpad.EvictionPolicy == "" &&
		c.Scratchpad.DefaultTTL == 0 &&
		!c.Scratchpad.PersistArtifacts &&
		!c.Scratchpad.PersistDecisions &&
		len(c.Tiers) == 0
}

// PlanningConfig controls intelligent planning behavior
type PlanningConfig struct {
	Enabled             bool    `yaml:"enabled"`              // Enable automatic planning mode detection
	ComplexityThreshold float64 `yaml:"complexity_threshold"` // Score above this triggers planning (default: 0.6)
	PlanningModel       string  `yaml:"planning_model"`       // Model for brainstorming (default: execution model)

	// Long-run mode settings
	LongRunEnabled      bool `yaml:"long_run_enabled"`       // Enable autonomous decision-making
	LongRunMaxMinutes   int  `yaml:"long_run_max_minutes"`   // Auto-pause for check-in (default: 30)
	LongRunLogDecisions bool `yaml:"long_run_log_decisions"` // Persist decision trail
	LongRunPauseOnRisk  bool `yaml:"long_run_pause_on_risk"` // Pause for high-risk operations
}

// InputConfig controls multimodal input processing
type InputConfig struct {
	Transcription TranscriptionConfig `yaml:"transcription"`
	Video         VideoConfig         `yaml:"video"`
}

// DiagnosticsConfig controls diagnostic logging and debugging behavior.
type DiagnosticsConfig struct {
	// NetworkLogsEnabled has two env vars -- BUCKLEY_NETWORK_LOGS_ENABLED
	// (symmetric) and BUCKLEY_DISABLE_NETWORK_LOGS (one-directional: only
	// ever turns it off) -- so it's handled by the envNetworkLogs hook
	// (config_env.go), not the generic dispatcher.
	NetworkLogsEnabled bool `yaml:"network_logs_enabled"`
	// TelemetryPayloadsOverNetwork controls whether full tool call arguments
	// and results are included in telemetry events sent over network
	// transports (IPC WebSocket, ACP). Tool output can contain file
	// contents and other sensitive data that key-name redaction can't
	// protect, so this defaults to false; the in-process TUI always
	// receives full payloads regardless of this setting.
	TelemetryPayloadsOverNetwork bool `yaml:"telemetry_payloads_over_network"`
}

// TranscriptionConfig controls audio-to-text conversion
type TranscriptionConfig struct {
	Provider     string `yaml:"provider"`      // api, system, hybrid (default: api)
	WhisperModel string `yaml:"whisper_model"` // Model for API transcription (default: whisper-1)
	APIEndpoint  string `yaml:"api_endpoint"`  // Custom API endpoint (optional)
	Timeout      int    `yaml:"timeout"`       // Timeout in seconds (default: 60)
}

// VideoConfig controls video processing
type VideoConfig struct {
	Enabled      bool   `yaml:"enabled"`       // Enable video frame extraction
	MaxFrames    int    `yaml:"max_frames"`    // Maximum frames to extract (default: 5)
	ExtractAudio bool   `yaml:"extract_audio"` // Extract and transcribe audio track
	FFmpegPath   string `yaml:"ffmpeg_path"`   // Path to ffmpeg binary (optional)
}

// ApprovalConfig controls agent permission levels and safety boundaries.
type ApprovalConfig struct {
	// Mode determines the default approval level: ask, safe, auto, yolo
	// - ask: Explicit approval for all writes and commands
	// - safe: Read anything, write to workspace only, no shell/network without approval
	// - auto: Full workspace access, approval for external operations
	// - yolo: Full autonomy (dangerous, use with caution)
	Mode string `yaml:"mode" env:"BUCKLEY_APPROVAL_MODE"`

	// TrustedPaths are additional paths with write access (beyond workspace)
	TrustedPaths []string `yaml:"trusted_paths"`

	// DeniedPaths are paths that are never writable (even in yolo mode)
	DeniedPaths []string `yaml:"denied_paths"`

	// AllowNetwork permits network access in auto mode without prompting
	AllowNetwork bool `yaml:"allow_network"`

	// AllowedTools lists tools that can run without approval (in ask mode)
	AllowedTools []string `yaml:"allowed_tools"`

	// DeniedTools lists tools that always require approval (even in yolo mode)
	DeniedTools []string `yaml:"denied_tools"`

	// AutoApprovePatterns are shell command patterns that auto-approve
	AutoApprovePatterns []string `yaml:"auto_approve_patterns"`
}

// SandboxConfig controls command sandboxing for tool execution.
type SandboxConfig struct {
	// Mode sets the sandbox level: disabled, readonly, workspace, strict
	Mode string `yaml:"mode" env:"BUCKLEY_TOOL_SANDBOX_MODE"`

	// AllowUnsafe must be true to allow mode=disabled. BUCKLEY_UNSAFE is
	// handled by the envSandboxAllowUnsafe hook (config_env.go), not the
	// generic dispatcher, because it only ever sets true (an unset or
	// false env var must not clear an operator's explicit yaml opt-in).
	AllowUnsafe bool `yaml:"allow_unsafe"`

	// WorkspacePath is the default working directory for sandbox checks.
	WorkspacePath string `yaml:"workspace_path"`

	// AllowedPaths are additional allowed paths (overrides default when set).
	AllowedPaths []string `yaml:"allowed_paths"`

	// DeniedPaths are paths that are never allowed.
	DeniedPaths []string `yaml:"denied_paths"`

	// AllowedCommands are explicit allowlist entries for strict mode.
	AllowedCommands []string `yaml:"allowed_commands"`

	// DeniedCommands are explicit denylist entries.
	DeniedCommands []string `yaml:"denied_commands"`

	// AllowNetwork permits network access when true.
	AllowNetwork bool `yaml:"allow_network" env:"BUCKLEY_TOOL_SANDBOX_ALLOW_NETWORK"`

	// Timeout caps command runtime (0 = no timeout).
	Timeout time.Duration `yaml:"timeout" env:"BUCKLEY_TOOL_SANDBOX_TIMEOUT"`

	// MaxOutputBytes caps command output (0 = unlimited).
	MaxOutputBytes int64 `yaml:"max_output_bytes" env:"BUCKLEY_TOOL_SANDBOX_MAX_OUTPUT_BYTES"`

	// DockerSandbox configures OS-level Docker container isolation.
	DockerSandbox DockerSandboxConfig `yaml:"docker"`
}

// DockerSandboxConfig controls Docker-based OS-level sandboxing for tool execution.
type DockerSandboxConfig struct {
	Enabled        bool   `yaml:"enabled" env:"BUCKLEY_DOCKER_SANDBOX_ENABLED"`
	Image          string `yaml:"image" env:"BUCKLEY_DOCKER_SANDBOX_IMAGE"`
	Binary         string `yaml:"binary"`
	WorkspaceMount string `yaml:"workspace_mount"`
	// ContainerUser pins the numeric UID:GID used by a trusted adapter. It is
	// never loaded from project or operator configuration.
	ContainerUser string `yaml:"-"`
	ReadOnlyRoot  bool   `yaml:"read_only_root"`
	// EphemeralHome mounts a private tmpfs home and points HOME/TMP variables
	// at container-private storage. It is opt-in to preserve interactive
	// sandbox behavior; strict launch profiles require it.
	EphemeralHome bool `yaml:"ephemeral_home"`
	// HideGitMetadata overlays the workspace .git entry inside the container.
	// Strict launch profiles require it; generic sandboxes preserve their
	// existing behavior unless explicitly enabled.
	HideGitMetadata bool `yaml:"hide_git_metadata"`
	// StrictCleanup propagates container removal failures and removes the
	// container on command timeout. Strict launch profiles require it.
	StrictCleanup bool `yaml:"strict_cleanup"`
	// NeverPull requires Docker to use an already-present image. It is opt-in
	// so generic interactive sandboxes retain their existing image behavior.
	NeverPull bool `yaml:"never_pull"`
	// Entrypoint optionally overrides the image entrypoint. Strict launch
	// profiles use /bin/sleep so worker-image defaults cannot run on creation.
	Entrypoint string `yaml:"entrypoint"`
	// IsolatedClientEnv prevents ambient Docker context, credential, and socket
	// variables from changing the daemon used by a strict launch profile.
	IsolatedClientEnv bool `yaml:"isolated_client_env"`
	// MaxOutputBytes bounds captured stdout and stderr together. Zero preserves
	// the legacy unbounded behavior; strict launch profiles require a bound.
	MaxOutputBytes int64 `yaml:"max_output_bytes"`
	// NetworkEnabled (BUCKLEY_DOCKER_SANDBOX_NETWORK) is a *bool so a
	// project config can distinguish "not set" from "set to false"; the
	// generic dispatcher only supports value types, so this is handled by
	// the envDockerNetwork hook (config_env.go).
	NetworkEnabled   *bool                `yaml:"network_enabled,omitempty"`
	Resources        ResourceLimitsConfig `yaml:"resources"`
	Security         SecurityConfig       `yaml:"security"`
	KeepAlive        bool                 `yaml:"keep_alive"`
	KeepAliveTimeout time.Duration        `yaml:"keep_alive_timeout"`
}

// ResourceLimitsConfig defines container resource constraints.
type ResourceLimitsConfig struct {
	CPUs      string `yaml:"cpus"`
	Memory    string `yaml:"memory"`
	PidsLimit int    `yaml:"pids_limit"`
	TmpfsSize string `yaml:"tmpfs_size"`
}

// SecurityConfig defines container security settings.
type SecurityConfig struct {
	NoNewPrivileges  bool     `yaml:"no_new_privileges"`
	DropCapabilities []string `yaml:"drop_capabilities"`
	AddCapabilities  []string `yaml:"add_capabilities"`
	SeccompProfile   string   `yaml:"seccomp_profile"`
	AppArmorProfile  string   `yaml:"apparmor_profile"`
}

// ToSandboxConfig converts the config into a runtime sandbox configuration.
func (c SandboxConfig) ToSandboxConfig(workDir string) sandbox.Config {
	mode, err := parseSandboxMode(c.Mode)
	if err != nil {
		mode = sandbox.ModeWorkspace
	}

	cfg := sandbox.Config{
		Mode:            mode,
		WorkspacePath:   strings.TrimSpace(c.WorkspacePath),
		AllowedPaths:    append([]string{}, c.AllowedPaths...),
		DeniedPaths:     append([]string{}, c.DeniedPaths...),
		AllowedCommands: append([]string{}, c.AllowedCommands...),
		DeniedCommands:  append([]string{}, c.DeniedCommands...),
		AllowNetwork:    c.AllowNetwork,
		Timeout:         c.Timeout,
		MaxOutputSize:   c.MaxOutputBytes,
	}

	if cfg.WorkspacePath == "" && strings.TrimSpace(workDir) != "" {
		cfg.WorkspacePath = strings.TrimSpace(workDir)
	}
	if cfg.WorkspacePath != "" {
		if len(cfg.AllowedPaths) == 0 {
			cfg.AllowedPaths = []string{cfg.WorkspacePath}
		} else if !containsString(cfg.AllowedPaths, cfg.WorkspacePath) {
			cfg.AllowedPaths = append(cfg.AllowedPaths, cfg.WorkspacePath)
		}
	}

	return cfg
}

// PermissionsConfig holds glob-granular allow/ask/deny rules for tool
// arguments (ADR 0006, pkg/policy). Project and User layers compose with
// the active posture's layer (see PosturesConfig) and the built-in
// defaults (policy.BuiltinDefaultRules); a deny in any layer wins
// regardless of layer order. Project rules load from ./.buckley/config.yaml
// and User rules from ~/.buckley/config.yaml, matching the existing config
// hierarchy (pkg/config/config_load.go).
//
// AllowAgentHarness lifts the built-in deny for agent CLI launches from
// run_shell. It is an operator switch: only user-scope config (and --config)
// may set it, so a repository's own config file cannot (see mergeStrategies).
type PermissionsConfig struct {
	Project           []policy.PermissionRule `yaml:"project"`
	User              []policy.PermissionRule `yaml:"user"`
	AllowAgentHarness bool                    `yaml:"allow_agent_harness"`
}

// PostureConfig is a named permission layer selectable via
// BUCKLEY_POSTURE or postures.default. Built-in defaults ship
// "interactive" (empty layer, today's behavior) and "unattended" (flags
// outward-facing bash as "ask" and parks those decisions instead of
// blocking on human approval).
type PostureConfig struct {
	Rules []policy.PermissionRule `yaml:"rules"`
	// ParkAskDecisions routes "ask" decisions to a ParkedDecision instead of
	// blocking on human approval, for postures with nobody present to answer.
	ParkAskDecisions bool `yaml:"park_ask_decisions"`
}

// PosturesConfig configures named posture layers and posture selection.
type PosturesConfig struct {
	// Default selects the active posture when BUCKLEY_POSTURE is unset.
	// BUCKLEY_POSTURE is trimmed before the empty check (unlike the
	// generic dispatcher's untrimmed string fields), so it's handled by
	// the envPosture hook (config_env.go).
	Default string                   `yaml:"default"`
	Layers  map[string]PostureConfig `yaml:"layers"`
}

// WorktreeConfig controls git worktree behavior
type WorktreeConfig struct {
	UseContainers    bool   `yaml:"use_containers"`
	RootPath         string `yaml:"root_path"`
	ContainerService string `yaml:"container_service"`
}

// ExperimentConfig controls experiment execution defaults. MaxConcurrent,
// DefaultTimeout, MaxCostPerRun, and MaxTokensPerRun only apply their env
// var when the parsed value is positive (an explicit 0 or a negative
// value is treated as unset, not as "disable"), so those four are
// handled by the envExperimentPositive* hooks (config_env.go) rather than
// the generic dispatcher.
type ExperimentConfig struct {
	Enabled         bool          `yaml:"enabled" env:"BUCKLEY_EXPERIMENT_ENABLED"`
	MaxConcurrent   int           `yaml:"max_concurrent"`  // BUCKLEY_EXPERIMENT_MAX_CONCURRENT (positive only)
	DefaultTimeout  time.Duration `yaml:"default_timeout"` // BUCKLEY_EXPERIMENT_DEFAULT_TIMEOUT (positive only)
	WorktreeRoot    string        `yaml:"worktree_root" env:"BUCKLEY_EXPERIMENT_WORKTREE_ROOT"`
	CleanupOnDone   bool          `yaml:"cleanup_on_done" env:"BUCKLEY_EXPERIMENT_CLEANUP_ON_DONE"`
	MaxCostPerRun   float64       `yaml:"max_cost_per_run"`   // BUCKLEY_EXPERIMENT_MAX_COST_PER_RUN (positive only)
	MaxTokensPerRun int           `yaml:"max_tokens_per_run"` // BUCKLEY_EXPERIMENT_MAX_TOKENS_PER_RUN (positive only)
}

// ACPConfig controls ACP services and event storage.
type ACPConfig struct {
	EventStore         string     `yaml:"event_store"` // sqlite | nats
	Listen             string     `yaml:"listen"`
	AllowInsecureLocal bool       `yaml:"allow_insecure_local"`
	TLSCertFile        string     `yaml:"tls_cert_file"`
	TLSKeyFile         string     `yaml:"tls_key_file"`
	TLSClientCAFile    string     `yaml:"tls_client_ca_file"`
	NATS               NATSConfig `yaml:"nats"`
}

// NATSConfig contains JetStream connection settings.
type NATSConfig struct {
	URL            string        `yaml:"url"`
	Username       string        `yaml:"username"`
	Password       string        `yaml:"password"`
	Token          string        `yaml:"token"`
	TLS            bool          `yaml:"tls"`
	StreamPrefix   string        `yaml:"stream_prefix"`
	SnapshotBucket string        `yaml:"snapshot_bucket"`
	ConnectTimeout time.Duration `yaml:"connect_timeout"`
	RequestTimeout time.Duration `yaml:"request_timeout"`
}

// IPCConfig controls Buckley's HTTP/WebSocket server. BasicAuthEnabled is
// also implicitly set to true, after every env var below applies, when
// BasicAuthUsername and BasicAuthPassword are both non-empty and it isn't
// already true -- regardless of whether those two values came from env
// vars or from a config.yaml file. See applyEnvOverrides's post-check
// (config_env.go); that one rule isn't tied to a single env var, so it
// isn't a per-field hook.
type IPCConfig struct {
	Enabled           bool     `yaml:"enabled"`
	Bind              string   `yaml:"bind"`
	EnableBrowser     bool     `yaml:"enable_browser"`
	AllowedOrigins    []string `yaml:"allowed_origins"`
	PublicMetrics     bool     `yaml:"public_metrics" env:"BUCKLEY_PUBLIC_METRICS"`
	RequireToken      bool     `yaml:"require_token"`
	BasicAuthEnabled  bool     `yaml:"basic_auth_enabled" env:"BUCKLEY_BASIC_AUTH_ENABLED"`
	BasicAuthUsername string   `yaml:"basic_auth_username" env:"BUCKLEY_BASIC_AUTH_USER"`
	BasicAuthPassword string   `yaml:"basic_auth_password" env:"BUCKLEY_BASIC_AUTH_PASSWORD"`
	PushSubject       string   `yaml:"push_subject" env:"BUCKLEY_PUSH_SUBJECT"` // mailto: or https: URL for VAPID (e.g., mailto:admin@example.com)
}

// CostConfig defines budget limits
type CostConfig struct {
	SessionBudget float64 `yaml:"session_budget"`
	DailyBudget   float64 `yaml:"daily_budget"`
	MonthlyBudget float64 `yaml:"monthly_budget"`
	AutoStopAt    float64 `yaml:"auto_stop_at"`
}

// RetryPolicy defines retry behavior for transient errors
type RetryPolicy struct {
	MaxRetries     int           `yaml:"max_retries"`
	InitialBackoff time.Duration `yaml:"initial_backoff"`
	MaxBackoff     time.Duration `yaml:"max_backoff"`
	Multiplier     float64       `yaml:"multiplier"`
}

// ToolRetryConfig defines retry behavior for tool execution.
type ToolRetryConfig struct {
	MaxAttempts  int           `yaml:"max_attempts"`
	InitialDelay time.Duration `yaml:"initial_delay"`
	MaxDelay     time.Duration `yaml:"max_delay"`
	Multiplier   float64       `yaml:"multiplier"`
	Jitter       float64       `yaml:"jitter"`
}

// ToolMiddlewareConfig defines middleware defaults for tool execution.
type ToolMiddlewareConfig struct {
	DefaultTimeout  time.Duration            `yaml:"default_timeout"`
	PerToolTimeouts map[string]time.Duration `yaml:"per_tool_timeouts"`
	MaxResultBytes  int                      `yaml:"max_result_bytes"`
	Retry           ToolRetryConfig          `yaml:"retry"`
}

// ToolsConfig defines defaults for the tool pool exposed to models.
type ToolsConfig struct {
	// DefaultPoolMode is the tool pool mode used when no policy evaluator
	// resolves one (evaluator is nil or its lookup fails). Valid values:
	// "full" (all tools, default), "standard", "read_only", "simple".
	DefaultPoolMode string `yaml:"default_pool_mode"`

	// ReadRoots lists extra paths, each a directory or a single file, that
	// read-only file tools (read_file, list_directory, find_files, search_text,
	// file_exists, code_outline) may read besides the working directory. User
	// and project config lists are combined. There are no default roots, a root
	// that does not exist is an error, and write and shell tools never use them.
	// "~" and environment variables are expanded.
	ReadRoots []string `yaml:"read_roots"`
}

// PluginHooksConfig gates the plugin hook contract (pkg/tool/external's
// hook_process.go and hook_runner.go): a long-lived "hook mode" process,
// spawned per session for any discovered plugin whose manifest declares a
// hooks: section, that receives telemetry events and can veto tool calls.
//
// This section is a global switch layered on top of each plugin's own
// opt-in: even when Enabled is true, a plugin only receives events or
// pre-tool veto requests if its own manifest's hooks: section asks for
// them (see external.ToolManifest.HasHooks).
type PluginHooksConfig struct {
	// Enabled gates whether Buckley spawns any plugin hook process at
	// all. Defaults to false: hook processes are extra long-lived
	// subprocesses with their own event/veto surface, so -- like MCP --
	// a project or user must opt in explicitly.
	Enabled bool `yaml:"enabled"`

	// DefaultTimeoutMs is used for a plugin's pre-tool veto requests when
	// its own manifest's hooks.pre_tool.timeout_ms is unset. Zero uses
	// external.DefaultPreToolTimeoutMs (3000ms); kept as a plain int here
	// rather than importing pkg/tool/external, matching this package's
	// existing dependency direction (config is cross-cutting and doesn't
	// import tool subpackages).
	DefaultTimeoutMs int `yaml:"default_timeout_ms"`
}

// Validate checks that hooks.default_timeout_ms, when set, is
// non-negative.
func (c PluginHooksConfig) Validate() error {
	if c.DefaultTimeoutMs < 0 {
		return fmt.Errorf("hooks.default_timeout_ms must be >= 0")
	}
	return nil
}

// MCPConfig defines MCP client settings: which external stdio tool servers
// Buckley connects to, and the schema budget applied when bridging their
// tools into the tool registry (see pkg/tool/mcp_tools.go).
type MCPConfig struct {
	Enabled bool              `yaml:"enabled"`
	Servers []MCPServerConfig `yaml:"servers"`
	// MaxTools caps how many tools a single server may contribute to the
	// registry. Servers offering more than MaxTools tools have the excess
	// dropped, with a log message naming the server and the drop count.
	// Zero uses DefaultMCPMaxTools.
	// Values above MaxMCPTools are rejected during validation.
	MaxTools int `yaml:"max_tools"`
}

// DefaultMCPMaxTools is the default per-server tool budget (see
// MCPConfig.MaxTools).
const DefaultMCPMaxTools = 20

// MaxToolsOrDefault returns MaxTools if set, otherwise DefaultMCPMaxTools.
func (c MCPConfig) MaxToolsOrDefault() int {
	if c.MaxTools > 0 {
		return c.MaxTools
	}
	return DefaultMCPMaxTools
}

// MCPServerConfig describes a single MCP stdio server. Command must be an
// absolute path or resolvable via PATH (see Validate). Env values support
// ${VAR} expansion against the ambient process environment.
type MCPServerConfig struct {
	Name    string            `yaml:"name"`
	Command string            `yaml:"command"`
	Args    []string          `yaml:"args"`
	Env     map[string]string `yaml:"env"`
	Timeout time.Duration     `yaml:"timeout"`
	// MaxMessageBytes bounds incoming JSON and retained catalog JSON (default 8 MiB, maximum 64 MiB).
	MaxMessageBytes int `yaml:"max_message_bytes"`
	// Enabled gates whether Buckley connects to this server. Defaults to
	// false (zero value) so a server config must opt in explicitly, matching
	// the conservative posture toward external, untrusted tool servers.
	Enabled bool `yaml:"enabled"`
}

// ArtifactsConfig defines artifact storage locations
type ArtifactsConfig struct {
	PlanningDir          string `yaml:"planning_dir"`
	ExecutionDir         string `yaml:"execution_dir"`
	ReviewDir            string `yaml:"review_dir"`
	ArchiveDir           string `yaml:"archive_dir"`
	ArchiveByMonth       bool   `yaml:"archive_by_month"`
	AutoArchiveOnPRMerge bool   `yaml:"auto_archive_on_pr_merge"`
}

// WorkflowConfig defines workflow behavior
type WorkflowConfig struct {
	PlanningQuestionsMin              int               `yaml:"planning_questions_min"`
	PlanningQuestionsMax              int               `yaml:"planning_questions_max"`
	IncrementalApproval               bool              `yaml:"incremental_approval"`
	PauseOnBusinessAmbiguity          bool              `yaml:"pause_on_business_ambiguity"`
	PauseOnArchitecturalConflict      bool              `yaml:"pause_on_architectural_conflict"`
	PauseOnComplexityExplosion        bool              `yaml:"pause_on_complexity_explosion"`
	PauseOnEnvironmentMismatch        bool              `yaml:"pause_on_environment_mismatch"`
	ReviewIterationsMax               int               `yaml:"review_iterations_max"`
	AllowNitsInApproval               bool              `yaml:"allow_nits_in_approval"`
	GenerateOpportunisticImprovements bool              `yaml:"generate_opportunistic_improvements"`
	TaskPhaseLoop                     []string          `yaml:"task_phase_loop"`
	TaskPhases                        []TaskPhaseConfig `yaml:"task_phases"`
}

// TaskPhaseConfig describes a task-level phase in the execution loop.
type TaskPhaseConfig struct {
	Stage       string   `yaml:"stage"`       // builder|verify|review
	Name        string   `yaml:"name"`        // Display name
	Description string   `yaml:"description"` // Short description of purpose
	Targets     []string `yaml:"targets"`     // Bulleted focus areas
}

// CompactionConfig defines artifact compaction behavior
type CompactionConfig struct {
	ContextThreshold float64  `yaml:"context_threshold"`
	RLMAutoTrigger   float64  `yaml:"rlm_auto_trigger"`
	CompactionRatio  float64  `yaml:"compaction_ratio"`
	TaskInterval     int      `yaml:"task_interval"`
	TokenThreshold   int      `yaml:"token_threshold"`
	TargetReduction  float64  `yaml:"target_reduction"`
	PreserveCommands bool     `yaml:"preserve_commands"`
	Models           []string `yaml:"models"`
}

// UIAudioConfig defines audio settings for the TUI.
type UIAudioConfig struct {
	Enabled      bool   `yaml:"enabled"`
	AssetsPath   string `yaml:"assets_path"`
	MasterVolume int    `yaml:"master_volume"`
	SFXVolume    int    `yaml:"sfx_volume"`
	MusicVolume  int    `yaml:"music_volume"`
	Muted        bool   `yaml:"muted"`
}

// UIConfig defines UI behavior
type UIConfig struct {
	ActivityPanelDefault      string `yaml:"activity_panel_default"` // "collapsed" or "expanded"
	DiffViewerDefault         string `yaml:"diff_viewer_default"`    // "collapsed" or "expanded"
	ToolGroupingWindowSeconds int    `yaml:"tool_grouping_window_seconds"`
	ShowToolCosts             bool   `yaml:"show_tool_costs"`
	ShowIntentStatements      bool   `yaml:"show_intent_statements"`
	// Sidebar settings
	SidebarWidth    int `yaml:"sidebar_width"`     // Sidebar width in characters (16-60, default 24)
	SidebarMinWidth int `yaml:"sidebar_min_width"` // Minimum sidebar width (default 16)
	SidebarMaxWidth int `yaml:"sidebar_max_width"` // Maximum sidebar width (default 60)
	// Accessibility settings
	HighContrast    bool          `yaml:"high_contrast"`    // Use high-contrast color scheme
	UseTextLabels   bool          `yaml:"use_text_labels"`  // Add text labels to color-only indicators
	ReduceAnimation bool          `yaml:"reduce_animation"` // Reduce or disable animations
	MessageMetadata string        `yaml:"message_metadata"` // "always", "hover", or "never"
	Audio           UIAudioConfig `yaml:"audio"`
}

// WebUIConfig defines web UI integration settings.
type WebUIConfig struct {
	BaseURL string `yaml:"base_url" env:"BUCKLEY_WEB_URL"`
}

// CommentingConfig defines code commenting requirements
type CommentingConfig struct {
	RequireFunctionDocs           bool `yaml:"require_function_docs"`
	RequireBlockCommentsOverLines int  `yaml:"require_block_comments_over_lines"`
	CommentNonObviousOnly         bool `yaml:"comment_non_obvious_only"`
}

type GitEventsConfig struct {
	Enabled            bool   `yaml:"enabled"`
	Secret             string `yaml:"secret"`
	AutoRegressionPlan bool   `yaml:"auto_regression_plan"`
	WebhookBind        string `yaml:"webhook_bind"`
	RegressionCommand  string `yaml:"regression_command"`
	ReleaseCommand     string `yaml:"release_command"`
	FailureCommand     string `yaml:"failure_command"`
}

// BuckbotConfig controls Buckley's general-purpose review runtime. Enabled,
// Secret, and WebhookBind remain for configuration compatibility with the
// retired webhook daemon.
type BuckbotConfig struct {
	Enabled     bool   `yaml:"enabled"`
	Secret      string `yaml:"secret"`
	WebhookBind string `yaml:"webhook_bind"`
	Model       string `yaml:"model"`
	CriticModel string `yaml:"critic_model"`
	Reasoning   string `yaml:"reasoning"`
	// OpenRouterPrivacyFallback is opt-in because falling back from ZDR to
	// data_collection=deny deliberately relaxes a strict ZDR requirement.
	// Supported value: zdr_then_data_collection_deny.
	OpenRouterPrivacyFallback string `yaml:"openrouter_privacy_fallback"`
	// PerReviewBudgetUSD is an optional explicit cap. Zero lets a review run
	// without a dollar ceiling, subject to its normal time and safety controls.
	PerReviewBudgetUSD float64 `yaml:"per_review_budget_usd"`
	// PerReviewBudgetTokens is the same cap as a token allowance priced for
	// the review model. With PerReviewBudgetUSD the smaller dollar amount
	// applies, and size scaling treats the result as the base.
	PerReviewBudgetTokens TokenBudget `yaml:"per_review_budget_tokens,omitempty"`
	// Verification sets the evidence policy (see BuckbotVerificationConfig).
	Verification BuckbotVerificationConfig `yaml:"verification"`
	// BudgetPerKlocUSD adds this much to PerReviewBudgetUSD for every 1,000
	// changed lines in the prioritized diff (generated files excluded). It only
	// applies when a base cap exists; an uncapped review stays uncapped.
	BudgetPerKlocUSD float64 `yaml:"budget_per_kloc_usd"`
	// MaxReviewBudgetUSD is an optional ceiling on the scaled budget. Zero
	// means no ceiling. A base cap above the ceiling still stands.
	MaxReviewBudgetUSD float64 `yaml:"max_review_budget_usd"`
	// GeneratedGlobs lists repository-relative globs (for example
	// "client/js/bootstrap*.js" or "dist/**") for files that reviews treat as
	// generated: they appear as one-line summaries and take no diff budget.
	// Buckbot also honors .gitattributes (linguist-generated, -diff) for
	// branch reviews.
	GeneratedGlobs []string `yaml:"generated_globs"`
	// HostEvidenceTimeoutSeconds caps the host-run verification phase that
	// runs before the model. Zero uses half of the time left. The model always
	// keeps at least a quarter of the time left.
	HostEvidenceTimeoutSeconds int `yaml:"host_evidence_timeout_seconds"`
	// MonthlyBudgetUSD is optional. Zero means no configured monthly ceiling.
	MonthlyBudgetUSD    float64 `yaml:"monthly_budget_usd"`
	MaxReviewIterations int     `yaml:"max_review_iterations"`
	// MaxToolCalls is an optional per-pass inspection/verification cap. Zero
	// lets the review run until its normal timeout and governor safeguards.
	MaxToolCalls               int `yaml:"max_tool_calls"`
	MaxValidationAttempts      int `yaml:"max_validation_attempts"`
	MaxDiffBytes               int `yaml:"max_diff_bytes"`
	MaxSupportingContextTokens int `yaml:"max_supporting_context_tokens"`

	// PostingCoreAssociations lists the GitHub authorAssociation values
	// treated as core maintainer/owner for the posted-review size gate
	// (see pkg/oneshot/commands.PostingGateConfig). Empty uses the default
	// (OWNER, MEMBER, COLLABORATOR).
	PostingCoreAssociations []string `yaml:"posting_core_associations"`

	// PostingAllowlist names authors treated as core regardless of their
	// GitHub association, for maintainers whose fork PRs GitHub reports as
	// CONTRIBUTOR.
	PostingAllowlist []string `yaml:"posting_allowlist"`

	// PostingSizeThresholdBytes is the HighSignalBytes ceiling above which
	// a posted review requires a core author (see
	// pkg/oneshot/commands.PostingGateConfig.HighSignalByteThreshold). 0
	// uses diffsignal.ReviewShardBudget.
	PostingSizeThresholdBytes int `yaml:"posting_size_threshold_bytes"`
}

// ReviewConfig controls host-collected review verification evidence,
// independent of the Buckbot model/budget settings above.
type ReviewConfig struct {
	Verification ReviewVerificationConfig `yaml:"verification"`
	Ledger       ReviewLedgerConfig       `yaml:"ledger"`
}

type ReviewLedgerConfig struct {
	GCS ReviewLedgerGCSConfig `yaml:"gcs"`
}

type ReviewLedgerGCSConfig struct {
	Bucket string `yaml:"bucket"`
	Prefix string `yaml:"prefix"`
}

// ReviewVerificationConfig controls how the review harness runs build/test
// verification commands against an immutable review snapshot.
type ReviewVerificationConfig struct {
	Runner ReviewVerificationRunnerConfig `yaml:"runner"`
	// Declared maps path globs to the commands that verify them. Receipts
	// recorded with `buckley verify run` use these commands and globs, and
	// Buckbot uses them to decide which changed paths a receipt or CI check
	// covers. Nothing here makes a review execute a command.
	//
	//	review:
	//	  verification:
	//	    declared:
	//	      - name: js
	//	        paths: ["client/**"]
	//	        command: ["make", "test-js"]
	//	        ci_checks: ["js-tests"]
	Declared []DeclaredVerification `yaml:"declared"`
}

// DeclaredVerification is one repository-declared verification.
type DeclaredVerification struct {
	Name string `yaml:"name"`
	// Paths are repository-relative globs ("*", "?", "**") the verification
	// covers.
	Paths []string `yaml:"paths"`
	// Command is the argv `buckley verify run` executes.
	Command []string `yaml:"command"`
	// CIChecks names the CI check runs that cover Paths on a pull request.
	CIChecks []string `yaml:"ci_checks"`
}

// BuckbotVerificationConfig sets how Buckbot treats verification evidence.
type BuckbotVerificationConfig struct {
	// Require is none, receipt or receipt-or-ci. With receipt or
	// receipt-or-ci, a review stops before any model call when changed paths
	// have no covering evidence. Default none.
	Require string `yaml:"require"`
	// Execute makes the review run verification itself in its sandbox. Off by
	// default and not recommended: record receipts instead.
	Execute bool `yaml:"execute"`
}

// ReviewVerificationRunnerConfig configures the review verification harness:
// a crowded, shared local host can turn a `go test` that takes milliseconds
// in isolation into minutes of compile queueing, producing fixed timeouts
// and INCONCLUSIVE evidence instead of a real answer. Wrapper redirects
// verification to a remote host instead of fighting local contention.
//
//	review:
//	  verification:
//	    runner:
//	      wrapper: ["remote-run"]
//	      cleanup: ["remote-run", "--cleanup"]
//	      parallelism: 2
//	      timeout: 10m
type ReviewVerificationRunnerConfig struct {
	// Wrapper is a shell-style argv prefix. When non-empty, the harness runs
	// `<wrapper...> <snapshot-dir> <argv...>` in place of executing
	// <argv...> directly: the wrapper owns getting the immutable snapshot
	// directory to wherever it actually builds/tests (for example rsync to
	// a remote build host over ssh) and is trusted to relay the real
	// command's exit code. Empty keeps verification local.
	// BUCKLEY_VERIFY_WRAPPER (shell-split, for example
	// "remote-run --node-modules").
	Wrapper []string `yaml:"wrapper"`
	// Cleanup runs `<cleanup...> <snapshot-dir>` once after all verification
	// commands for that snapshot finish. Empty disables remote cleanup.
	Cleanup []string `yaml:"cleanup"`
	// Parallelism caps concurrent verification commands (batched remote
	// invocations when Wrapper is set, or individual local commands
	// otherwise). Zero uses the default: min(4, max(1, NumCPU/4)) locally,
	// or the same formula applied to the batching fan-out remotely.
	// BUCKLEY_VERIFY_PARALLELISM (positive only).
	Parallelism int `yaml:"parallelism"`
	// Timeout caps each verification command, or each batched wrapper
	// invocation covering several packages. Zero keeps the existing
	// per-call default locally, or scales up to 10 minutes when Wrapper is
	// set, since one remote invocation may cover many packages.
	// BUCKLEY_VERIFY_TIMEOUT (positive only).
	Timeout time.Duration `yaml:"timeout"`
}

// DecisionsConfig configures Buckley's general OpenRouter Decisions API
// client (pkg/model/decisions) and the optional gates built on it. The
// client itself answers typed noul/choice/score questions from
// typesafe/jev-1.13 (served as typesafe/jev-1.13-20260917); it is not a
// chat model and answers a Decisions call are used only to gate or route
// otherwise-expensive work, never as proof of correctness. Every gate
// below defaults off: setting decisions.enabled alone changes no
// behavior until a gate is also enabled.
type DecisionsConfig struct {
	// Enabled is the top-level switch for Decisions-gated behavior. Off by
	// default: nothing calls the Decisions API unless this is true and the
	// specific gate below is also true.
	Enabled bool `yaml:"enabled" env:"BUCKLEY_DECISIONS_ENABLED"`
	// Model pins the exact Decisions model. A gate refuses to use a
	// response reporting a different model family.
	Model string `yaml:"model" env:"BUCKLEY_DECISIONS_MODEL"`
	// Endpoint is the Decisions API URL. Empty uses
	// decisions.DefaultEndpoint; overriding it is for tests and
	// self-hosted proxies.
	Endpoint string `yaml:"endpoint" env:"BUCKLEY_DECISIONS_ENDPOINT"`
	// Timeout bounds one Decisions call. A gate falls back to its
	// non-gated default behavior when a call does not finish in time.
	Timeout time.Duration `yaml:"timeout" env:"BUCKLEY_DECISIONS_TIMEOUT"`
	// Pricing is the operator-asserted per-million-token USD cost used
	// only when a Decisions response omits its own usage.cost, so a
	// budget check never treats a Decisions call as having unknown
	// pricing (see pkg/model/cost_bounded.go's PricingKnown discipline).
	Pricing DecisionsPricingConfig `yaml:"pricing"`
	// LogPath is the JSONL file every gate decision is appended to, for
	// calibration review. Empty uses ~/.buckley/decisions.jsonl.
	LogPath string               `yaml:"log_path" env:"BUCKLEY_DECISIONS_LOG_PATH"`
	Gates   DecisionsGatesConfig `yaml:"gates"`
}

// DecisionsPricingConfig is operator-asserted per-million-token USD
// pricing for the Decisions model. See DecisionsConfig.Pricing.
type DecisionsPricingConfig struct {
	InputPerMillion  float64 `yaml:"input_per_million" env:"BUCKLEY_DECISIONS_PRICING_INPUT_PER_MILLION"`
	OutputPerMillion float64 `yaml:"output_per_million" env:"BUCKLEY_DECISIONS_PRICING_OUTPUT_PER_MILLION"`
}

// DecisionsGatesConfig lists the individual Decisions-gated behaviors.
// Each is independently off by default.
type DecisionsGatesConfig struct {
	// ReviewDepth asks a score question (trivial/light/standard/deep) for
	// the review depth a change needs, before buckbot/review-pr runs the
	// expensive reviewer model. On a "trivial" answer at or above
	// TrivialProbability, the reviewer runs with lower reasoning effort.
	// The reviewer remains the only judge of pass/fail: this gate never
	// skips a review verdict, only its reasoning effort.
	ReviewDepth DecisionsReviewDepthGateConfig `yaml:"review_depth"`
	// ReasoningChoice asks a choice question (low/medium/high) to pick a
	// role's reasoning effort whenever that role is configured with
	// reasoning: auto, instead of Buckley's fixed "medium" default.
	ReasoningChoice DecisionsReasoningChoiceGateConfig `yaml:"reasoning_choice"`
}

// DecisionsReviewDepthGateConfig configures the review-depth gate. See
// DecisionsGatesConfig.ReviewDepth.
type DecisionsReviewDepthGateConfig struct {
	Enabled bool `yaml:"enabled" env:"BUCKLEY_DECISIONS_GATE_REVIEW_DEPTH_ENABLED"`
	// TrivialProbability is the minimum trivial-label probability required
	// to lower reasoning effort. Zero uses 0.85.
	TrivialProbability float64 `yaml:"trivial_probability" env:"BUCKLEY_DECISIONS_GATE_REVIEW_DEPTH_TRIVIAL_PROBABILITY"`
}

// DecisionsReasoningChoiceGateConfig configures the reasoning-choice gate.
// See DecisionsGatesConfig.ReasoningChoice.
type DecisionsReasoningChoiceGateConfig struct {
	Enabled bool `yaml:"enabled" env:"BUCKLEY_DECISIONS_GATE_REASONING_CHOICE_ENABLED"`
}
