package gosxui

import (
	"context"
	"net/http"
)

const (
	ViewSwarms   = "swarms"
	ViewEusocia  = "eusocia"
	ViewAgents   = "agents"
	ViewArbiter  = "arbiter"
	ViewNew      = "new"
	ViewTerminal = "terminal"

	swarmControlActionPath      = "/__actions/swarm-control"
	swarmLaunchActionPath       = "/__actions/swarm-launch"
	swarmFaultResolveActionPath = "/__actions/swarm-fault-resolve"
	eusociaCheckActionPath      = "/__actions/eusocia-check"
	arbiterEvalActionPath       = "/__actions/arbiter-eval"
	arbiterOverrideActionPath   = "/__actions/arbiter-override"
	ptyTokenActionPath          = "/__actions/pty-token"
)

// SwarmControlRequest describes a live swarm control action submitted from Mission Control.
type SwarmControlRequest struct {
	SwarmID string
	Action  string // "pause", "resume", or "abort"
	Reason  string
}

// SwarmLaunchRequest describes a declarative .eus swarm launch submitted from Mission Control.
type SwarmLaunchRequest struct {
	Target     string
	Source     string
	ParamsJSON string
}

// SwarmFaultResolveRequest approves requested resources and resumes a fault-paused subgraph.
type SwarmFaultResolveRequest struct {
	SwarmID          string
	WorkerID         string
	ApproveResources []string
}

// SwarmController is an optional narrow port for live swarm control actions.
type SwarmController interface {
	ControlSwarm(context.Context, *http.Request, SwarmControlRequest) (string, error)
}

// SwarmLauncher is an optional narrow port for launching .eus swarms from Mission Control.
type SwarmLauncher interface {
	LaunchSwarm(context.Context, *http.Request, SwarmLaunchRequest) (string, error)
}

// SwarmFaultResolver is an optional narrow port for resolving escalated scope faults.
type SwarmFaultResolver interface {
	ResolveSwarmFault(context.Context, *http.Request, SwarmFaultResolveRequest) (string, error)
}

// PTYTokenIssuer is an optional narrow port for minting short-lived /ws/pty auth tokens.
type PTYTokenIssuer interface {
	IssuePTYToken(context.Context, *http.Request, string) (string, error)
}

// ArbiterOverrider is an optional narrow port for validating and saving ~/.buckley/rules overrides.
type ArbiterOverrider interface {
	SaveArbiterOverride(context.Context, *http.Request, string, string) (string, error)
}

// EusociaChecker is an optional narrow port for live .eus compilation and explain checks.
type EusociaChecker interface {
	CheckEusocia(context.Context, *http.Request, string) (EusociaCheckResultView, error)
}

// ArbiterEvaluator is an optional narrow port for live Arbiter policy evaluation.
type ArbiterEvaluator interface {
	EvalArbiter(context.Context, *http.Request, string, string) (ArbiterEvalResultView, error)
}

type SwarmSummaryView struct {
	SwarmID   string
	WorkDir   string
	RepoLabel string
	State     string
	Paused    bool
	PID       int
	Workers   int
	StartedAt string
	UpdatedAt string
}

type SwarmWorkerView struct {
	Index            int
	ID               string
	RunID            string
	Model            string
	Profile          string
	Role             string
	ExecutionMode    string
	State            string
	Attempts         int
	Promoted         bool
	DependsOn        []string
	Answer           string
	Error            string
	EvidenceCount    int
	InputTokens      int
	OutputTokens     int
	CacheReadTokens  int
	CacheWriteTokens int
	ModelRequests    int
	ToolCalls        int
	CostUSD          float64
	CacheHitRate     float64
}

type SwarmFaultView struct {
	WorkerID           string
	Kind               string
	Reason             string
	RequestedResources []string
	PausedDependents   []string
	Timestamp          string
}

type SwarmCommitView struct {
	WorkerIndex int
	WorkerID    string
	Model       string
	CommitSHA   string
	Paths       []string
	Error       string
}

type SwarmEventView struct {
	Timestamp string
	Type      string
	WorkerID  string
	Message   string
}

type SwarmDetailView struct {
	SwarmID                string
	WorkDir                string
	ExecutionMode          string
	ScratchBackend         string
	State                  string
	Paused                 bool
	PauseReason            string
	Stale                  bool
	PID                    int
	Error                  string
	StartedAt              string
	UpdatedAt              string
	FinishedAt             string
	ElasticScaling         bool
	MinConcurrency         int
	MaxConcurrency         int
	ActiveConcurrencyLimit int
	ScaleUpCount           int
	ScaleDownCount         int
	InputTokens            int
	OutputTokens           int
	CacheReadTokens        int
	CacheWriteTokens       int
	ModelRequests          int
	ToolCalls              int
	TotalCostUSD           float64
	CacheHitRate           float64
	PromotedFiles          []string
	MergedFiles            []string
	ConflictFiles          []string
	Workers                []SwarmWorkerView
	Commits                []SwarmCommitView
	Faults                 []SwarmFaultView
	Events                 []SwarmEventView
}

type EusociaWorkerSpecView struct {
	ID                  string
	Profile             string
	Model               string
	Isolation           string
	Resources           []string
	DependsOn           []string
	VerificationCommand string
}

type EusociaPipelineView struct {
	Name        string
	Path        string
	Description string
	IsTemplate  bool
	Source      string
	Valid       bool
	Diagnostics []string
	Advisories  []string
	Workers     []EusociaWorkerSpecView
}

type EusociaHistoryRunView struct {
	RunID      string
	Pipeline   string
	Status     string
	DurationMS int64
	RecordedAt string
}

type EusociaCheckResultView struct {
	Source      string
	Valid       bool
	Error       string
	Diagnostics []string
	Advisories  []string
	Workers     []EusociaWorkerSpecView
}

type ArbiterFactView struct {
	Key  string
	Type string
}

type ArbiterDomainView struct {
	Domain         string
	Purpose        string
	Source         string
	FactCount      int
	Facts          []ArbiterFactView
	HasRules       bool
	HasStrats      bool
	EmbeddedSource string
	OverrideSource string
	OverrideDiff   string
}

type ArbiterEventView struct {
	Timestamp  string
	Instance   string
	Domain     string
	Kind       string
	Strategy   string
	Rule       string
	Action     string
	Outcome    string
	Selected   string
	Priority   int
	MatchCount int
	Fallback   bool
	DurationUS int64
	Error      string
}

type ArbiterEvalMatchView struct {
	Rule     string
	Action   string
	Priority int
	Fallback bool
}

type ArbiterEvalResultView struct {
	Domain     string
	FactsJSON  string
	Kind       string
	Outcome    string
	Selected   string
	DurationUS int64
	Error      string
	Matches    []ArbiterEvalMatchView
}

type MCPServerView struct {
	Name    string
	Command string
	Enabled bool
}

type InstanceView struct {
	Name         string
	URL          string
	Kind         string // "local", "remote", or "peer"
	Status       string // "online", "offline", or "configured"
	Isolation    string
	LatencyMS    int64
	Workers      int
	ActiveSwarms int
	CacheHitRate float64
	TotalCostUSD float64
}

type WaterfallSpanView struct {
	Label    string
	Depth    int
	Status   string
	StartPct int
	WidthPct int
	Duration string
}

type SystemPulseView struct {
	Hostname          string
	Instances         []InstanceView
	IsolationBackend  string
	IsolationTier     uint8
	TrustBoundary     string
	Landlock          bool
	LandlockABI       int
	KVM               bool
	OverlayFS         bool
	ActiveSwarms      int
	TotalSwarms       int
	TotalWorkers      int
	MeanCacheHitRate  float64
	TotalSwarmCostUSD float64
	PipelineCount     int
	ArbiterDomains    int
	ArbiterFired      int
	MCPServers        []MCPServerView
}
