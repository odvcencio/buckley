package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"m31labs.dev/buckley/pkg/telemetry"
)

const (
	// DefaultServerName is reported during the MCP initialize handshake.
	DefaultServerName = "buckley"
	// DefaultServerVersion is reported during the MCP initialize handshake.
	DefaultServerVersion = "1.0.0"

	// DefaultListLimit is used when list tool callers omit or pass <= 0 limit.
	DefaultListLimit = 50
	// MaxListLimit caps list_reviews and list_findings page sizes.
	MaxListLimit = 200

	// DefaultDecisionLogLimit is used when get_decision_log omits limit.
	DefaultDecisionLogLimit = 50
	// MaxDecisionLogLimit caps the number of decision log entries returned.
	MaxDecisionLogLimit = 500

	// MaxEvidenceBytes caps evidence text returned by read_evidence (64 KiB).
	MaxEvidenceBytes = 64 * 1024

	// DefaultMaxHTTPBodyBytes caps incoming Streamable HTTP MCP requests (1 MiB).
	DefaultMaxHTTPBodyBytes int64 = 1 << 20

	// defaultSessionTimeout bounds idle HTTP MCP sessions.
	defaultSessionTimeout = 10 * time.Minute

	// maxDecisionLineBytes bounds a single JSONL line read from decisions.jsonl.
	maxDecisionLineBytes = 1 << 20
)

// ErrNotFound is returned by reader implementations when a requested review,
// run, or evidence record does not exist.
var ErrNotFound = errors.New("mcp: not found")

// authSchemeCredentialRE catches two-token Authorization headers (such as
// "Authorization: Bearer <token>") before telemetry.RedactCredentials's
// single-token assignment matcher can replace only the scheme name.
var authSchemeCredentialRE = regexp.MustCompile(`(?i)\b(authorization\s*[:=]\s*)(?:Bearer|Basic|Token)\s+[A-Za-z0-9._~+/=-]+`)

func redactText(text string) string {
	text = authSchemeCredentialRE.ReplaceAllString(text, `${1}[REDACTED]`)
	return telemetry.RedactCredentials(text)
}

// ReviewFilter constrains ReviewStoreReader.ListReviews.
type ReviewFilter struct {
	Repository string `json:"repository,omitempty"`
	PRNumber   int    `json:"pr_number,omitempty"`
	Verdict    string `json:"verdict,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

// ReviewSummary is the compact review record returned by list_reviews.
type ReviewSummary struct {
	ID                 string    `json:"id"`
	Repository         string    `json:"repository"`
	Forge              string    `json:"forge,omitempty"`
	PRNumber           int       `json:"pr_number,omitempty"`
	BaseSHA            string    `json:"base_sha,omitempty"`
	HeadSHA            string    `json:"head_sha,omitempty"`
	PreviousHeadSHA    string    `json:"previous_head_sha,omitempty"`
	Incremental        bool      `json:"incremental,omitempty"`
	Depth              string    `json:"depth,omitempty"`
	Model              string    `json:"model,omitempty"`
	Verdict            string    `json:"verdict"`
	Confidence         float64   `json:"confidence,omitempty"`
	Summary            string    `json:"summary,omitempty"`
	VerificationStatus string    `json:"verification_status,omitempty"`
	EvidenceDigest     string    `json:"evidence_digest,omitempty"`
	OpenFindings       int       `json:"open_findings,omitempty"`
	TotalFindings      int       `json:"total_findings,omitempty"`
	TokensUsed         int       `json:"tokens_used,omitempty"`
	CostUSD            float64   `json:"cost_usd,omitempty"`
	DurationMS         int64     `json:"duration_ms,omitempty"`
	CreatedAt          time.Time `json:"created_at,omitempty"`
}

// ReviewDetail is the full review payload returned by get_review.
type ReviewDetail struct {
	ID                 string          `json:"id"`
	Repository         string          `json:"repository"`
	Forge              string          `json:"forge,omitempty"`
	PRNumber           int             `json:"pr_number,omitempty"`
	BaseSHA            string          `json:"base_sha,omitempty"`
	HeadSHA            string          `json:"head_sha,omitempty"`
	PreviousHeadSHA    string          `json:"previous_head_sha,omitempty"`
	Incremental        bool            `json:"incremental,omitempty"`
	Depth              string          `json:"depth,omitempty"`
	Model              string          `json:"model,omitempty"`
	Verdict            string          `json:"verdict"`
	Confidence         float64         `json:"confidence,omitempty"`
	Summary            string          `json:"summary,omitempty"`
	VerificationStatus string          `json:"verification_status,omitempty"`
	EvidenceDigests    []string        `json:"evidence_digests,omitempty"`
	TokensUsed         int             `json:"tokens_used,omitempty"`
	CostUSD            float64         `json:"cost_usd,omitempty"`
	DurationMS         int64           `json:"duration_ms,omitempty"`
	CreatedAt          time.Time       `json:"created_at,omitempty"`
	Findings           []FindingRecord `json:"findings"`
}

// FindingFilter constrains ReviewStoreReader.ListFindings.
type FindingFilter struct {
	Repository string `json:"repository,omitempty"`
	PRNumber   int    `json:"pr_number,omitempty"`
	Severity   string `json:"severity,omitempty"`
	Path       string `json:"path,omitempty"`
	Status     string `json:"status,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

// FindingRecord represents one structured review finding.
type FindingRecord struct {
	ID            string    `json:"id"`
	ReviewID      string    `json:"review_id,omitempty"`
	Repository    string    `json:"repository,omitempty"`
	PRNumber      int       `json:"pr_number,omitempty"`
	Fingerprint   string    `json:"fingerprint,omitempty"`
	Path          string    `json:"path,omitempty"`
	Line          int       `json:"line,omitempty"`
	Severity      string    `json:"severity,omitempty"`
	Category      string    `json:"category,omitempty"`
	Title         string    `json:"title,omitempty"`
	Body          string    `json:"body,omitempty"`
	Status        string    `json:"status,omitempty"`
	ResolvedInSHA string    `json:"resolved_in_sha,omitempty"`
	CreatedAt     time.Time `json:"created_at,omitempty"`
	UpdatedAt     time.Time `json:"updated_at,omitempty"`
}

// RunAuditEvent summarizes a single durable event in a run's audit trail.
type RunAuditEvent struct {
	ID          string    `json:"id"`
	Sequence    int64     `json:"sequence"`
	Type        string    `json:"type"`
	Timestamp   time.Time `json:"timestamp,omitempty"`
	TaskID      string    `json:"task_id,omitempty"`
	AgentID     string    `json:"agent_id,omitempty"`
	EvidenceIDs []string  `json:"evidence_ids,omitempty"`
}

// RunAuditSummary captures durable run metadata, step/event counts, recent
// events, and referenced evidence IDs/digests.
type RunAuditSummary struct {
	RunID        string          `json:"run_id"`
	SessionID    string          `json:"session_id,omitempty"`
	ParentRunID  string          `json:"parent_run_id,omitempty"`
	TaskID       string          `json:"task_id,omitempty"`
	AgentID      string          `json:"agent_id,omitempty"`
	ModelID      string          `json:"model_id,omitempty"`
	ProviderID   string          `json:"provider_id,omitempty"`
	Backend      string          `json:"backend,omitempty"`
	Status       string          `json:"status"`
	StartedAt    time.Time       `json:"started_at,omitempty"`
	EndedAt      *time.Time      `json:"ended_at,omitempty"`
	StepCount    int             `json:"step_count"`
	EventCount   int             `json:"event_count"`
	RecentEvents []RunAuditEvent `json:"recent_events"`
	EvidenceRefs []string        `json:"evidence_refs"`
}

// EvidenceBlob is the raw payload returned by an EvidenceReader implementation.
// Server.readEvidence sanitizes and bounds Data before returning it to callers.
type EvidenceBlob struct {
	ID        string `json:"id,omitempty"`
	Digest    string `json:"digest"`
	Kind      string `json:"kind,omitempty"`
	MediaType string `json:"media_type,omitempty"`
	Data      []byte `json:"-"`
	ByteCount int64  `json:"byte_count,omitempty"`
}

// DecisionEntry models a single JSONL record from Buckley's Decisions
// calibration log (decisions.jsonl).
type DecisionEntry struct {
	At              time.Time          `json:"at,omitempty"`
	Gate            string             `json:"gate,omitempty"`
	Score           string             `json:"score,omitempty"`
	RawScore        float64            `json:"raw_score,omitempty"`
	Choice          string             `json:"choice,omitempty"`
	Probabilities   map[string]float64 `json:"probabilities,omitempty"`
	Threshold       float64            `json:"threshold,omitempty"`
	ReasoningBefore string             `json:"reasoning_before,omitempty"`
	ReasoningAfter  string             `json:"reasoning_after,omitempty"`
	ChangedFiles    int                `json:"changed_files,omitempty"`
	Additions       int                `json:"additions,omitempty"`
	Deletions       int                `json:"deletions,omitempty"`
	Cost            float64            `json:"cost,omitempty"`
	CostSource      string             `json:"cost_source,omitempty"`
	Error           string             `json:"error,omitempty"`
}

// DecisionLogStats aggregates calibration statistics over returned decision
// log entries.
type DecisionLogStats struct {
	TotalEntries   int            `json:"total_entries"`
	ErrorCount     int            `json:"error_count"`
	DowngradeCount int            `json:"downgrade_count"`
	TotalCostUSD   float64        `json:"total_cost_usd"`
	ByGate         map[string]int `json:"by_gate"`
	ScoreCounts    map[string]int `json:"score_counts"`
	ChoiceCounts   map[string]int `json:"choice_counts"`
}

// ReviewStoreReader is a narrow read-only port for Buckley review history and
// structured findings.
type ReviewStoreReader interface {
	ListReviews(ctx context.Context, filter ReviewFilter) ([]ReviewSummary, error)
	GetReview(ctx context.Context, reviewID string) (*ReviewDetail, error)
	ListFindings(ctx context.Context, filter FindingFilter) ([]FindingRecord, error)
}

// RunLedgerReader is a narrow read-only port for Buckley RunLedger audit data.
type RunLedgerReader interface {
	GetRunAudit(ctx context.Context, runID string) (*RunAuditSummary, error)
}

// EvidenceReader is a narrow read-only port for Buckley evidence blobs.
type EvidenceReader interface {
	ReadEvidence(ctx context.Context, digest string) (*EvidenceBlob, error)
}

// DecisionLogReader is a narrow read-only port for Decisions calibration logs.
type DecisionLogReader interface {
	ReadDecisions(ctx context.Context, limit int) ([]DecisionEntry, error)
}

// FileDecisionLogReader reads Decisions calibration entries from a JSONL file
// on disk. A missing file is treated as an empty log.
type FileDecisionLogReader struct {
	path string
}

// NewFileDecisionLogReader constructs a FileDecisionLogReader for path.
func NewFileDecisionLogReader(path string) *FileDecisionLogReader {
	return &FileDecisionLogReader{path: strings.TrimSpace(path)}
}

// ReadDecisions returns up to the last limit valid entries from decisions.jsonl.
// When the file does not exist, it returns an empty slice and nil error.
func (r *FileDecisionLogReader) ReadDecisions(ctx context.Context, limit int) ([]DecisionEntry, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if r == nil || r.path == "" {
		return []DecisionEntry{}, nil
	}

	f, err := os.Open(r.path)
	if err != nil {
		if os.IsNotExist(err) {
			return []DecisionEntry{}, nil
		}
		return nil, fmt.Errorf("mcp: open decision log %q: %w", r.path, err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), maxDecisionLineBytes)

	entries := make([]DecisionEntry, 0)
	for scanner.Scan() {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var entry DecisionEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			// Tolerate malformed or partially flushed lines in append-only logs.
			continue
		}
		if entry.Error != "" {
			entry.Error = redactText(entry.Error)
		}
		entries = append(entries, entry)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("mcp: scan decision log %q: %w", r.path, err)
	}

	if limit > 0 && len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	return entries, nil
}

// ServerOption configures a read-only MCP Server.
type ServerOption func(*Server)

// WithServerInfo overrides the MCP server implementation name and version.
func WithServerInfo(name, version string) ServerOption {
	return func(s *Server) {
		if strings.TrimSpace(name) != "" {
			s.name = strings.TrimSpace(name)
		}
		if strings.TrimSpace(version) != "" {
			s.version = strings.TrimSpace(version)
		}
	}
}

// WithReviewStore configures the read-only review store port.
func WithReviewStore(r ReviewStoreReader) ServerOption {
	return func(s *Server) { s.reviews = r }
}

// WithRunLedger configures the read-only RunLedger audit port.
func WithRunLedger(r RunLedgerReader) ServerOption {
	return func(s *Server) { s.runLedger = r }
}

// WithEvidenceReader configures the read-only evidence reader port.
func WithEvidenceReader(r EvidenceReader) ServerOption {
	return func(s *Server) { s.evidence = r }
}

// WithDecisionLog configures the read-only Decisions calibration log port.
func WithDecisionLog(r DecisionLogReader) ServerOption {
	return func(s *Server) { s.decisions = r }
}

// WithMaxHTTPBodyBytes overrides the maximum HTTP request body size accepted by
// HTTPHandler. Non-positive values retain DefaultMaxHTTPBodyBytes.
func WithMaxHTTPBodyBytes(limit int64) ServerOption {
	return func(s *Server) {
		if limit > 0 {
			s.maxHTTPBodyBytes = limit
		}
	}
}

// WithMaxEvidenceBytes overrides the maximum evidence payload size returned by
// read_evidence, clamped to MaxEvidenceBytes (64 KiB).
func WithMaxEvidenceBytes(limit int) ServerOption {
	return func(s *Server) {
		if limit > 0 && limit <= MaxEvidenceBytes {
			s.maxEvidenceBytes = limit
		}
	}
}

// WithDisableLocalhostProtection configures DNS rebinding Host-header checks
// on HTTPHandler for reverse-proxied deployments.
func WithDisableLocalhostProtection(disable bool) ServerOption {
	return func(s *Server) { s.disableLocalhostProtection = disable }
}

// Server exposes Buckley's read-only review, finding, RunLedger audit,
// evidence, and Decisions calibration tools over MCP stdio and Streamable HTTP.
type Server struct {
	name                       string
	version                    string
	reviews                    ReviewStoreReader
	runLedger                  RunLedgerReader
	evidence                   EvidenceReader
	decisions                  DecisionLogReader
	maxHTTPBodyBytes           int64
	maxEvidenceBytes           int
	disableLocalhostProtection bool

	sdk *sdkmcp.Server
}

// NewServer constructs a read-only Buckley MCP server with all 6 read-only
// tools registered. Any omitted reader degrades gracefully when queried.
func NewServer(opts ...ServerOption) *Server {
	s := &Server{
		name:             DefaultServerName,
		version:          DefaultServerVersion,
		maxHTTPBodyBytes: DefaultMaxHTTPBodyBytes,
		maxEvidenceBytes: MaxEvidenceBytes,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}

	s.sdk = sdkmcp.NewServer(&sdkmcp.Implementation{
		Name:    s.name,
		Version: s.version,
	}, nil)
	s.registerTools()
	return s
}

// ServeStdio serves MCP requests over stdin/stdout until ctx is canceled or the
// peer closes the stream.
func (s *Server) ServeStdio(ctx context.Context) error {
	if s == nil || s.sdk == nil {
		return fmt.Errorf("mcp: server is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := s.sdk.Run(ctx, &sdkmcp.StdioTransport{}); err != nil {
		return fmt.Errorf("mcp: serve stdio: %w", err)
	}
	return nil
}

// Connect attaches the server to a custom MCP transport (for example an
// in-memory transport in tests).
func (s *Server) Connect(ctx context.Context, transport sdkmcp.Transport) (*sdkmcp.ServerSession, error) {
	if s == nil || s.sdk == nil {
		return nil, fmt.Errorf("mcp: server is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	session, err := s.sdk.Connect(ctx, transport, nil)
	if err != nil {
		return nil, fmt.Errorf("mcp: connect transport: %w", err)
	}
	return session, nil
}

// HTTPHandler returns a strictly read-only Streamable HTTP MCP handler suitable
// for mounting on buckley serve (for example at /mcp). Non-POST/GET methods are
// rejected with 405 Method Not Allowed, and bodies exceeding maxHTTPBodyBytes
// are rejected with 413 Request Entity Too Large.
func (s *Server) HTTPHandler() http.Handler {
	if s == nil || s.sdk == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "mcp server unavailable", http.StatusServiceUnavailable)
		})
	}

	maxBody := s.maxHTTPBodyBytes
	if maxBody <= 0 {
		maxBody = DefaultMaxHTTPBodyBytes
	}

	streamable := sdkmcp.NewStreamableHTTPHandler(func(*http.Request) *sdkmcp.Server {
		return s.sdk
	}, &sdkmcp.StreamableHTTPOptions{
		SessionTimeout:             defaultSessionTimeout,
		MaxRequestBodyBytes:        maxBody,
		DisableLocalhostProtection: s.disableLocalhostProtection,
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost && r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET, POST")
			http.Error(w, "method not allowed: read-only MCP endpoint accepts GET and POST only", http.StatusMethodNotAllowed)
			return
		}
		if r.ContentLength > maxBody {
			http.Error(w, fmt.Sprintf("request body exceeds maximum of %d bytes", maxBody), http.StatusRequestEntityTooLarge)
			return
		}
		streamable.ServeHTTP(w, r)
	})
}

type listReviewsInput struct {
	Repository string `json:"repository,omitempty" jsonschema:"Filter by repository identifier (e.g. owner/repo)"`
	PRNumber   int    `json:"pr_number,omitempty" jsonschema:"Filter by pull request number"`
	Verdict    string `json:"verdict,omitempty" jsonschema:"Filter by review verdict (APPROVE, CHANGES_REQUESTED, COMMENT, INCOMPLETE)"`
	Limit      int    `json:"limit,omitempty" jsonschema:"Maximum number of reviews to return (default 50, max 200)"`
}

type listReviewsOutput struct {
	Available bool            `json:"available"`
	Message   string          `json:"message,omitempty"`
	Count     int             `json:"count"`
	Reviews   []ReviewSummary `json:"reviews"`
}

type getReviewInput struct {
	ReviewID string `json:"review_id" jsonschema:"Unique review identifier"`
}

type getReviewOutput struct {
	Available bool          `json:"available"`
	Found     bool          `json:"found"`
	Message   string        `json:"message,omitempty"`
	Review    *ReviewDetail `json:"review,omitempty"`
}

type listFindingsInput struct {
	Repository string `json:"repository,omitempty" jsonschema:"Filter by repository identifier"`
	PRNumber   int    `json:"pr_number,omitempty" jsonschema:"Filter by pull request number"`
	Severity   string `json:"severity,omitempty" jsonschema:"Filter by finding severity (critical, high, medium, low, info)"`
	Path       string `json:"path,omitempty" jsonschema:"Filter by file path or path prefix"`
	Status     string `json:"status,omitempty" jsonschema:"Filter by finding status (open, resolved, dismissed)"`
	Limit      int    `json:"limit,omitempty" jsonschema:"Maximum number of findings to return (default 50, max 200)"`
}

type listFindingsOutput struct {
	Available bool            `json:"available"`
	Message   string          `json:"message,omitempty"`
	Count     int             `json:"count"`
	Findings  []FindingRecord `json:"findings"`
}

type getRunAuditInput struct {
	RunID string `json:"run_id" jsonschema:"Unique RunLedger run identifier"`
}

type getRunAuditOutput struct {
	Available bool             `json:"available"`
	Found     bool             `json:"found"`
	Message   string           `json:"message,omitempty"`
	Audit     *RunAuditSummary `json:"audit,omitempty"`
}

type readEvidenceInput struct {
	Digest   string `json:"digest" jsonschema:"Evidence ID (ev_...) or SHA-256 hex content digest"`
	MaxBytes int    `json:"max_bytes,omitempty" jsonschema:"Maximum response bytes to return (default and cap: 65536)"`
}

type readEvidenceOutput struct {
	Available bool   `json:"available"`
	Found     bool   `json:"found"`
	Message   string `json:"message,omitempty"`
	ID        string `json:"id,omitempty"`
	Digest    string `json:"digest,omitempty"`
	Kind      string `json:"kind,omitempty"`
	MediaType string `json:"media_type,omitempty"`
	ByteCount int64  `json:"byte_count,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Content   string `json:"content,omitempty"`
}

type getDecisionLogInput struct {
	Limit int `json:"limit,omitempty" jsonschema:"Maximum number of recent decision entries to return (default 50, max 500)"`
}

type getDecisionLogOutput struct {
	Available bool             `json:"available"`
	Message   string           `json:"message,omitempty"`
	Stats     DecisionLogStats `json:"stats"`
	Entries   []DecisionEntry  `json:"entries"`
}

func (s *Server) registerTools() {
	readOnly := readOnlyToolAnnotations

	sdkmcp.AddTool(s.sdk, &sdkmcp.Tool{
		Name:        "list_reviews",
		Description: "List Buckley code review records with optional filters for repository, PR number, verdict, and limit.",
		Annotations: readOnly("List Reviews"),
	}, s.handleListReviews)

	sdkmcp.AddTool(s.sdk, &sdkmcp.Tool{
		Name:        "get_review",
		Description: "Get a single Buckley code review by review_id including summary, findings, verification status, evidence digests, tokens, and cost.",
		Annotations: readOnly("Get Review"),
	}, s.handleGetReview)

	sdkmcp.AddTool(s.sdk, &sdkmcp.Tool{
		Name:        "list_findings",
		Description: "List structured Buckley review findings filtered by repository, PR number, severity, file path, status, and limit.",
		Annotations: readOnly("List Findings"),
	}, s.handleListFindings)

	sdkmcp.AddTool(s.sdk, &sdkmcp.Tool{
		Name:        "get_run_audit",
		Description: "Get RunLedger audit metadata for a run_id including status, step count, recent events, and evidence references.",
		Annotations: readOnly("Get Run Audit"),
	}, s.handleGetRunAudit)

	sdkmcp.AddTool(s.sdk, &sdkmcp.Tool{
		Name:        "read_evidence",
		Description: "Read a Buckley evidence blob by digest or evidence ID, capped at 64 KiB and scrubbed for credentials.",
		Annotations: readOnly("Read Evidence"),
	}, s.handleReadEvidence)

	sdkmcp.AddTool(s.sdk, &sdkmcp.Tool{
		Name:        "get_decision_log",
		Description: "Read the last N entries from Buckley's Decisions calibration log (decisions.jsonl) along with summary statistics.",
		Annotations: readOnly("Get Decision Log"),
	}, s.handleGetDecisionLog)
}

func readOnlyToolAnnotations(title string) *sdkmcp.ToolAnnotations {
	notDestructive := false
	closedWorld := false
	return &sdkmcp.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    true,
		DestructiveHint: &notDestructive,
		IdempotentHint:  true,
		OpenWorldHint:   &closedWorld,
	}
}

func (s *Server) handleListReviews(ctx context.Context, _ *sdkmcp.CallToolRequest, in listReviewsInput) (*sdkmcp.CallToolResult, listReviewsOutput, error) {
	if s.reviews == nil {
		return nil, listReviewsOutput{
			Available: false,
			Message:   "review store is not configured",
			Reviews:   []ReviewSummary{},
		}, nil
	}

	limit := clampLimit(in.Limit, DefaultListLimit, MaxListLimit)
	reviews, err := s.reviews.ListReviews(ctx, ReviewFilter{
		Repository: strings.TrimSpace(in.Repository),
		PRNumber:   in.PRNumber,
		Verdict:    strings.TrimSpace(in.Verdict),
		Limit:      limit,
	})
	if err != nil {
		return nil, listReviewsOutput{}, fmt.Errorf("list reviews: %w", err)
	}
	if reviews == nil {
		reviews = []ReviewSummary{}
	}
	if len(reviews) > limit {
		reviews = reviews[:limit]
	}

	return nil, listReviewsOutput{
		Available: true,
		Count:     len(reviews),
		Reviews:   reviews,
	}, nil
}

func (s *Server) handleGetReview(ctx context.Context, _ *sdkmcp.CallToolRequest, in getReviewInput) (*sdkmcp.CallToolResult, getReviewOutput, error) {
	reviewID := strings.TrimSpace(in.ReviewID)
	if reviewID == "" {
		return nil, getReviewOutput{}, fmt.Errorf("review_id is required")
	}
	if s.reviews == nil {
		return nil, getReviewOutput{
			Available: false,
			Found:     false,
			Message:   "review store is not configured",
		}, nil
	}

	detail, err := s.reviews.GetReview(ctx, reviewID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, getReviewOutput{
				Available: true,
				Found:     false,
				Message:   fmt.Sprintf("review %q not found", reviewID),
			}, nil
		}
		return nil, getReviewOutput{}, fmt.Errorf("get review %q: %w", reviewID, err)
	}
	if detail == nil {
		return nil, getReviewOutput{
			Available: true,
			Found:     false,
			Message:   fmt.Sprintf("review %q not found", reviewID),
		}, nil
	}
	normalized := *detail
	if normalized.Findings == nil {
		normalized.Findings = []FindingRecord{}
	}

	return nil, getReviewOutput{
		Available: true,
		Found:     true,
		Review:    &normalized,
	}, nil
}

func (s *Server) handleListFindings(ctx context.Context, _ *sdkmcp.CallToolRequest, in listFindingsInput) (*sdkmcp.CallToolResult, listFindingsOutput, error) {
	if s.reviews == nil {
		return nil, listFindingsOutput{
			Available: false,
			Message:   "review store is not configured",
			Findings:  []FindingRecord{},
		}, nil
	}

	limit := clampLimit(in.Limit, DefaultListLimit, MaxListLimit)
	findings, err := s.reviews.ListFindings(ctx, FindingFilter{
		Repository: strings.TrimSpace(in.Repository),
		PRNumber:   in.PRNumber,
		Severity:   strings.TrimSpace(in.Severity),
		Path:       strings.TrimSpace(in.Path),
		Status:     strings.TrimSpace(in.Status),
		Limit:      limit,
	})
	if err != nil {
		return nil, listFindingsOutput{}, fmt.Errorf("list findings: %w", err)
	}
	if findings == nil {
		findings = []FindingRecord{}
	}
	if len(findings) > limit {
		findings = findings[:limit]
	}

	return nil, listFindingsOutput{
		Available: true,
		Count:     len(findings),
		Findings:  findings,
	}, nil
}

func (s *Server) handleGetRunAudit(ctx context.Context, _ *sdkmcp.CallToolRequest, in getRunAuditInput) (*sdkmcp.CallToolResult, getRunAuditOutput, error) {
	runID := strings.TrimSpace(in.RunID)
	if runID == "" {
		return nil, getRunAuditOutput{}, fmt.Errorf("run_id is required")
	}
	if s.runLedger == nil {
		return nil, getRunAuditOutput{
			Available: false,
			Found:     false,
			Message:   "run ledger store is not configured",
		}, nil
	}

	audit, err := s.runLedger.GetRunAudit(ctx, runID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, getRunAuditOutput{
				Available: true,
				Found:     false,
				Message:   fmt.Sprintf("run %q not found", runID),
			}, nil
		}
		return nil, getRunAuditOutput{}, fmt.Errorf("get run audit %q: %w", runID, err)
	}
	if audit == nil {
		return nil, getRunAuditOutput{
			Available: true,
			Found:     false,
			Message:   fmt.Sprintf("run %q not found", runID),
		}, nil
	}

	normalized := *audit
	if normalized.RecentEvents == nil {
		normalized.RecentEvents = []RunAuditEvent{}
	}
	if normalized.EvidenceRefs == nil {
		normalized.EvidenceRefs = []string{}
	}

	return nil, getRunAuditOutput{
		Available: true,
		Found:     true,
		Audit:     &normalized,
	}, nil
}

func (s *Server) handleReadEvidence(ctx context.Context, _ *sdkmcp.CallToolRequest, in readEvidenceInput) (*sdkmcp.CallToolResult, readEvidenceOutput, error) {
	digest := strings.TrimSpace(in.Digest)
	if digest == "" {
		return nil, readEvidenceOutput{}, fmt.Errorf("digest is required")
	}
	if s.evidence == nil {
		return nil, readEvidenceOutput{
			Available: false,
			Found:     false,
			Message:   "evidence store is not configured",
		}, nil
	}

	blob, err := s.evidence.ReadEvidence(ctx, digest)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, readEvidenceOutput{
				Available: true,
				Found:     false,
				Digest:    digest,
				Message:   fmt.Sprintf("evidence %q not found", digest),
			}, nil
		}
		return nil, readEvidenceOutput{}, fmt.Errorf("read evidence %q: %w", digest, err)
	}
	if blob == nil {
		return nil, readEvidenceOutput{
			Available: true,
			Found:     false,
			Digest:    digest,
			Message:   fmt.Sprintf("evidence %q not found", digest),
		}, nil
	}

	maxBytes := s.maxEvidenceBytes
	if maxBytes <= 0 || maxBytes > MaxEvidenceBytes {
		maxBytes = MaxEvidenceBytes
	}
	if in.MaxBytes > 0 && in.MaxBytes < maxBytes {
		maxBytes = in.MaxBytes
	}

	content, truncated := sanitizeAndBoundEvidence(blob.Data, maxBytes)
	byteCount := blob.ByteCount
	if byteCount == 0 && len(blob.Data) > 0 {
		byteCount = int64(len(blob.Data))
	}
	outDigest := strings.TrimSpace(blob.Digest)
	if outDigest == "" {
		outDigest = digest
	}

	return nil, readEvidenceOutput{
		Available: true,
		Found:     true,
		ID:        blob.ID,
		Digest:    outDigest,
		Kind:      blob.Kind,
		MediaType: blob.MediaType,
		ByteCount: byteCount,
		Truncated: truncated,
		Content:   content,
	}, nil
}

func (s *Server) handleGetDecisionLog(ctx context.Context, _ *sdkmcp.CallToolRequest, in getDecisionLogInput) (*sdkmcp.CallToolResult, getDecisionLogOutput, error) {
	if s.decisions == nil {
		return nil, getDecisionLogOutput{
			Available: false,
			Message:   "decision log reader is not configured",
			Stats:     emptyDecisionLogStats(),
			Entries:   []DecisionEntry{},
		}, nil
	}

	limit := clampLimit(in.Limit, DefaultDecisionLogLimit, MaxDecisionLogLimit)
	entries, err := s.decisions.ReadDecisions(ctx, limit)
	if err != nil {
		return nil, getDecisionLogOutput{}, fmt.Errorf("read decision log: %w", err)
	}
	if entries == nil {
		entries = []DecisionEntry{}
	}
	if len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}

	return nil, getDecisionLogOutput{
		Available: true,
		Stats:     summarizeDecisionEntries(entries),
		Entries:   entries,
	}, nil
}

func clampLimit(requested, fallback, maximum int) int {
	if requested <= 0 {
		return fallback
	}
	if requested > maximum {
		return maximum
	}
	return requested
}

// sanitizeAndBoundEvidence scrubs credentials with telemetry.RedactCredentials
// and enforces a strict maxBytes cap on valid UTF-8 boundaries.
func sanitizeAndBoundEvidence(raw []byte, maxBytes int) (string, bool) {
	if maxBytes <= 0 {
		maxBytes = MaxEvidenceBytes
	}
	if len(raw) == 0 {
		return "", false
	}

	truncated := false
	// Allow modest lookahead past maxBytes before redacting so a credential
	// straddling the boundary is redacted cleanly without scanning huge blobs.
	scanLimit := maxBytes + 4096
	sample := raw
	if len(sample) > scanLimit {
		sample = sample[:cutUTF8Bytes(sample, scanLimit)]
		truncated = true
	}

	redacted := redactText(string(sample))
	if len(redacted) > maxBytes {
		redacted = redacted[:cutUTF8String(redacted, maxBytes)]
		truncated = true
	}
	return redacted, truncated
}

func cutUTF8Bytes(b []byte, limit int) int {
	if limit <= 0 {
		return 0
	}
	if limit >= len(b) {
		return len(b)
	}
	for limit > 0 && !utf8.RuneStart(b[limit]) {
		limit--
	}
	return limit
}

func cutUTF8String(s string, limit int) int {
	if limit <= 0 {
		return 0
	}
	if limit >= len(s) {
		return len(s)
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return limit
}

func emptyDecisionLogStats() DecisionLogStats {
	return DecisionLogStats{
		ByGate:       map[string]int{},
		ScoreCounts:  map[string]int{},
		ChoiceCounts: map[string]int{},
	}
}

func summarizeDecisionEntries(entries []DecisionEntry) DecisionLogStats {
	stats := emptyDecisionLogStats()
	stats.TotalEntries = len(entries)
	for _, entry := range entries {
		gate := strings.TrimSpace(entry.Gate)
		if gate != "" {
			stats.ByGate[gate]++
		}
		if strings.TrimSpace(entry.Error) != "" {
			stats.ErrorCount++
		}
		if entry.ReasoningBefore != "" && entry.ReasoningAfter != "" &&
			!strings.EqualFold(entry.ReasoningBefore, entry.ReasoningAfter) {
			stats.DowngradeCount++
		}
		if score := strings.TrimSpace(entry.Score); score != "" {
			stats.ScoreCounts[score]++
		}
		if choice := strings.TrimSpace(entry.Choice); choice != "" {
			stats.ChoiceCounts[choice]++
		}
		stats.TotalCostUSD += entry.Cost
	}
	return stats
}
