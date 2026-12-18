package config

import "time"

// ContextFabricConfig controls the Canopy-selected, LX-rendered context
// compilation pipeline described by the M31 Context Fabric spec. Every field
// defaults to the spec's initial baseline (feature disabled) and no runtime
// code reads this struct yet; it is scaffolding only.
type ContextFabricConfig struct {
	Enabled         bool                          `yaml:"enabled" env:"BUCKLEY_CONTEXT_FABRIC_ENABLED"`
	Shadow          bool                          `yaml:"shadow" env:"BUCKLEY_CONTEXT_FABRIC_SHADOW"`
	PolicyVersion   string                        `yaml:"policy_version"`
	Renderer        string                        `yaml:"renderer"`
	OutputFormat    string                        `yaml:"output_format"`
	BudgetTolerance float64                       `yaml:"budget_tolerance"`
	ReceiptReuse    bool                          `yaml:"receipt_reuse"`
	AutoExpand      bool                          `yaml:"auto_expand"`
	RemoteInputs    bool                          `yaml:"remote_inputs"`
	Pressure        ContextFabricPressureConfig   `yaml:"pressure"`
	Evidence        ContextFabricEvidenceConfig   `yaml:"evidence"`
	Checkpoint      ContextFabricCheckpointConfig `yaml:"checkpoint"`
}

// ContextFabricPressureConfig sets the context-window pressure thresholds
// that gate dedupe, checkpoint, compaction, and emergency behavior.
type ContextFabricPressureConfig struct {
	Dedupe     float64 `yaml:"dedupe"`
	Checkpoint float64 `yaml:"checkpoint"`
	Compact    float64 `yaml:"compact"`
	Emergency  float64 `yaml:"emergency"`
}

// ContextFabricEvidenceConfig controls the durable evidence store backing
// context receipts.
type ContextFabricEvidenceConfig struct {
	StoreEnabled  bool `yaml:"store_enabled"`
	InlineBytes   int  `yaml:"inline_bytes"`
	RetentionDays int  `yaml:"retention_days"`
	Compress      bool `yaml:"compress"`
}

// ContextFabricCheckpointConfig controls automatic task checkpointing under
// context pressure.
type ContextFabricCheckpointConfig struct {
	Enabled     bool `yaml:"enabled"`
	ModelPolish bool `yaml:"model_polish"`
}

// AgentControllerConfig selects the next-action policy that drives the
// durable agent runtime.
type AgentControllerConfig struct {
	Mode          string                             `yaml:"mode" env:"BUCKLEY_AGENT_CONTROLLER_MODE"` // legacy | shadow | dynamic
	PolicyVersion string                             `yaml:"policy_version"`
	Critic        AgentControllerCriticConfig        `yaml:"critic"`
	EmergencyFuse AgentControllerEmergencyFuseConfig `yaml:"emergency_fuse"`
}

// AgentControllerCriticConfig configures the optional cheap-model critic used
// on ambiguity or a failed strategy.
type AgentControllerCriticConfig struct {
	Enabled             bool    `yaml:"enabled"`
	Model               string  `yaml:"model"`
	ConfidenceThreshold float64 `yaml:"confidence_threshold"`
}

// AgentControllerEmergencyFuseConfig sets the distant emergency fuses that
// bound a run regardless of the active controller policy.
type AgentControllerEmergencyFuseConfig struct {
	ModelRequests  int           `yaml:"model_requests"`
	ToolExecutions int           `yaml:"tool_executions"`
	WallTime       time.Duration `yaml:"wall_time"`
}

// AdaptiveProtocolConfig gates empirical model-profile protocol compilation.
// Legacy keeps current behavior, shadow may compile the latest candidate into
// an inert receipt, and dynamic applies only explicitly configured profiles or
// a durable promoted-profile pointer. This makes rollout and rollback an
// operator action rather than a model-name special case in the runtime.
type AdaptiveProtocolConfig struct {
	Mode          string                                `yaml:"mode" env:"BUCKLEY_ADAPTIVE_PROTOCOL_MODE"` // legacy | shadow | dynamic
	PolicyVersion string                                `yaml:"policy_version"`
	AutoCodeMode  bool                                  `yaml:"auto_code_mode"`
	MaxFanout     int                                   `yaml:"max_fanout"`
	Profiles      map[string]ModelBehaviorProfileConfig `yaml:"profiles"`
}

// ModelBehaviorProfileConfig is the operator-supplied, content-free profile
// used as input to pkg/protocol. Fields are intentionally facts rather than
// provider-name policy; evaluators can replace a profile version atomically.
type ModelBehaviorProfileConfig struct {
	Version                     string                      `yaml:"version"`
	Class                       string                      `yaml:"class"`
	SampleSize                  int                         `yaml:"sample_size"`
	Confidence                  float64                     `yaml:"confidence"`
	MeasuredAt                  string                      `yaml:"measured_at"`
	ToolCalls                   bool                        `yaml:"tool_calls"`
	NativeJSONSchema            bool                        `yaml:"native_json_schema"`
	ParallelToolCalls           bool                        `yaml:"parallel_tool_calls"`
	Continuation                bool                        `yaml:"continuation"`
	Reasoning                   bool                        `yaml:"reasoning"`
	ReasoningEfforts            []string                    `yaml:"reasoning_efforts"`
	CodeMode                    bool                        `yaml:"code_mode"`
	EditFormat                  string                      `yaml:"edit_format,omitempty"`
	ContextWindowTokens         int                         `yaml:"context_window_tokens"`
	SafeVisibleToolCount        int                         `yaml:"safe_visible_tool_count"`
	ToolReliability             float64                     `yaml:"tool_reliability"`
	ArgumentRepairReliability   float64                     `yaml:"argument_repair_reliability"`
	StructuredOutputReliability float64                     `yaml:"structured_output_reliability"`
	ParallelCallReliability     float64                     `yaml:"parallel_call_reliability"`
	EditFidelity                float64                     `yaml:"edit_fidelity"`
	VerificationPassRate        float64                     `yaml:"verification_pass_rate"`
	EffectiveContextTokens      int                         `yaml:"effective_context_tokens"`
	ContinuationReliability     float64                     `yaml:"continuation_reliability"`
	LatencyP50MS                int64                       `yaml:"latency_p50_ms"`
	LatencyP95MS                int64                       `yaml:"latency_p95_ms"`
	CostUSDPerMTokens           float64                     `yaml:"cost_usd_per_m_tokens"`
	Review                      ReviewBehaviorProfileConfig `yaml:"review"`
}

// ReviewBehaviorProfileConfig carries review-command behavior for calibrated
// and custom model profiles.
type ReviewBehaviorProfileConfig struct {
	Profile                            string         `yaml:"profile"`
	WorkflowRiskSignals                bool           `yaml:"workflow_risk_signals"`
	SupportingContextTokens            int            `yaml:"supporting_context_tokens"`
	ReasoningMaxTokensBySize           map[string]int `yaml:"reasoning_max_tokens_by_size"`
	ReasoningMaxTokensByEffort         map[string]int `yaml:"reasoning_max_tokens_by_effort"`
	MinExplorationTimeoutSeconds       int            `yaml:"min_exploration_timeout_seconds"`
	MinCriticExplorationTimeoutSeconds int            `yaml:"min_critic_exploration_timeout_seconds"`
}

// AgentOperationsConfig gates high-impact side effects the interactive agent
// may take, per the no-implicit-side-effect design decision.
type AgentOperationsConfig struct {
	ReviewChanges     bool `yaml:"review_changes"`
	ReviewPullRequest bool `yaml:"review_pull_request"`
	PostReview        bool `yaml:"post_review"`
	PrepareCommit     bool `yaml:"prepare_commit"`
	CommitChanges     bool `yaml:"commit_changes"`
	PushChanges       bool `yaml:"push_changes"`
}

// MetricsConfig controls local-first measurement and optional aggregate
// export. Raw source and transcripts stay local by default.
type MetricsConfig struct {
	Enabled           bool `yaml:"enabled" env:"BUCKLEY_METRICS_ENABLED"`
	Export            bool `yaml:"export" env:"BUCKLEY_METRICS_EXPORT"`
	IncludeRawContent bool `yaml:"include_raw_content"`
}
