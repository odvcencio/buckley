package forge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Kind identifies a supported Git hosting forge.
type Kind string

const (
	KindUnknown Kind = ""
	KindGitHub  Kind = "github"
	KindForgejo Kind = "forgejo"
	KindGitea   Kind = "gitea"
	KindGitLab  Kind = "gitlab"
)

// Review submission events.
const (
	ReviewApprove        = "APPROVE"
	ReviewComment        = "COMMENT"
	ReviewRequestChanges = "REQUEST_CHANGES"
)

// Commit status states.
const (
	CommitStatePending = "pending"
	CommitStateSuccess = "success"
	CommitStateFailure = "failure"
	CommitStateError   = "error"
)

// Normalized webhook event types.
const (
	EventPROpened       = "pr_opened"
	EventPRSync         = "pr_sync"
	EventPRReopened     = "pr_reopened"
	EventCommentCreated = "comment_created"
)

// Exported defaults for forge HTTP clients.
const (
	DefaultTimeout      = 30 * time.Second
	DefaultMaxBodyBytes = 4 << 20 // 4 MiB
	DefaultGitHubAPIURL = "https://api.github.com"
	DefaultGitLabAPIURL = "https://gitlab.com"
)

const userAgent = "buckley-forge/1.0"

// PRRef uniquely identifies a pull or merge request on a forge.
type PRRef struct {
	Owner  string `json:"owner" yaml:"owner"`
	Repo   string `json:"repo" yaml:"repo"`
	Number int    `json:"number" yaml:"number"`
	Host   string `json:"host,omitempty" yaml:"host,omitempty"`
}

// Validate checks that PRRef contains a repository owner, name, and positive PR number.
func (r PRRef) Validate() error {
	if strings.TrimSpace(r.Owner) == "" {
		return errors.New("forge: PR owner is required")
	}
	if strings.TrimSpace(r.Repo) == "" {
		return errors.New("forge: PR repo is required")
	}
	if r.Number <= 0 {
		return fmt.Errorf("forge: PR number must be positive, got %d", r.Number)
	}
	return nil
}

// FullName returns the repository path as "owner/repo".
func (r PRRef) FullName() string {
	return strings.TrimSpace(r.Owner) + "/" + strings.TrimSpace(r.Repo)
}

// PullRequest holds normalized pull or merge request metadata.
type PullRequest struct {
	Ref        PRRef  `json:"ref"`
	Title      string `json:"title"`
	Body       string `json:"body"`
	Author     string `json:"author"`
	State      string `json:"state"`
	BaseBranch string `json:"base_branch"`
	HeadBranch string `json:"head_branch"`
	BaseSHA    string `json:"base_sha"`
	HeadSHA    string `json:"head_sha"`
	URL        string `json:"url"`
	Draft      bool   `json:"draft"`
}

// Comment represents a comment or note posted on a pull or merge request.
type Comment struct {
	ID        string    `json:"id"`
	Author    string    `json:"author"`
	Body      string    `json:"body"`
	URL       string    `json:"url,omitempty"`
	Path      string    `json:"path,omitempty"`
	Line      int       `json:"line,omitempty"`
	CreatedAt time.Time `json:"created_at,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

// InlineComment attaches review feedback to a specific file path and line.
type InlineComment struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Body string `json:"body"`
}

// ReviewSubmission describes a review to submit against a pull or merge request.
type ReviewSubmission struct {
	Event     string          `json:"event"`
	Body      string          `json:"body"`
	CommitSHA string          `json:"commit_sha,omitempty"`
	Comments  []InlineComment `json:"comments,omitempty"`
}

// CommitStatus describes a CI or review status check for a commit SHA.
type CommitStatus struct {
	State       string `json:"state"`
	Context     string `json:"context"`
	Description string `json:"description,omitempty"`
	TargetURL   string `json:"target_url,omitempty"`
}

// WebhookEvent is the normalized representation of a forge webhook delivery.
type WebhookEvent struct {
	Kind          Kind     `json:"kind"`
	EventType     string   `json:"event_type"`
	Ref           PRRef    `json:"ref"`
	HeadSHA       string   `json:"head_sha,omitempty"`
	BaseSHA       string   `json:"base_sha,omitempty"`
	CommentID     string   `json:"comment_id,omitempty"`
	CommentAuthor string   `json:"comment_author,omitempty"`
	CommentBody   string   `json:"comment_body,omitempty"`
	Mentions      []string `json:"mentions,omitempty"`
	RawEvent      string   `json:"raw_event"`
}

// Client is the forge-agnostic port for PR metadata, reviews, comments, and commit statuses.
type Client interface {
	Kind() Kind
	GetPR(ctx context.Context, ref PRRef) (*PullRequest, error)
	ListComments(ctx context.Context, ref PRRef) ([]Comment, error)
	PostReview(ctx context.Context, ref PRRef, review ReviewSubmission) (string, error)
	PostComment(ctx context.Context, ref PRRef, body string) (string, error)
	UpdateComment(ctx context.Context, ref PRRef, commentID, body string) error
	SetCommitStatus(ctx context.Context, ref PRRef, sha string, status CommitStatus) error
}

// ClientConfig configures a forge HTTP adapter.
type ClientConfig struct {
	Kind       Kind          `yaml:"kind"`
	BaseURL    string        `yaml:"base_url"`
	Token      string        `yaml:"token"`
	Timeout    time.Duration `yaml:"timeout"`
	HTTPClient *http.Client  `yaml:"-"`
}

// APIError is returned when a forge API responds with a non-2xx HTTP status.
type APIError struct {
	Kind       Kind
	Method     string
	Path       string
	StatusCode int
	Body       string
}

func (e *APIError) Error() string {
	if e.Body != "" {
		return fmt.Sprintf("forge %s API %s %s failed with status %d: %s", e.Kind, e.Method, e.Path, e.StatusCode, e.Body)
	}
	return fmt.Sprintf("forge %s API %s %s failed with status %d", e.Kind, e.Method, e.Path, e.StatusCode)
}

// NewClient constructs a Client adapter for the configured forge kind.
// If cfg.Kind is empty and cfg.BaseURL is set, the forge kind is inferred from BaseURL.
func NewClient(cfg ClientConfig) (Client, error) {
	kind := normalizeKind(cfg.Kind)
	if kind == KindUnknown && strings.TrimSpace(cfg.BaseURL) != "" {
		kind = DetectForge(cfg.BaseURL)
	}
	cfg.Kind = kind

	switch kind {
	case KindGitHub:
		return NewGitHubClient(cfg)
	case KindForgejo, KindGitea:
		return NewForgejoClient(cfg)
	case KindGitLab:
		return NewGitLabClient(cfg)
	default:
		return nil, fmt.Errorf("forge: unsupported forge kind %q", cfg.Kind)
	}
}

// DetectForge infers the forge kind from a git remote URL or host URL.
func DetectForge(remoteURL string) Kind {
	host, _, err := parseRemoteHostAndPath(remoteURL)
	if err != nil || host == "" {
		return KindUnknown
	}
	hostname := strings.ToLower(stripPort(host))
	switch {
	case hostname == "github.com" || strings.HasSuffix(hostname, ".github.com") || strings.Contains(hostname, "github"):
		return KindGitHub
	case hostname == "gitlab.com" || strings.HasSuffix(hostname, ".gitlab.com") || strings.Contains(hostname, "gitlab"):
		return KindGitLab
	case hostname == "codeberg.org" || strings.HasSuffix(hostname, ".codeberg.org") || strings.Contains(hostname, "forgejo"):
		return KindForgejo
	case hostname == "gitea.com" || strings.HasSuffix(hostname, ".gitea.com") || strings.Contains(hostname, "gitea"):
		return KindGitea
	default:
		return KindUnknown
	}
}

// ParsePRRef parses a git remote URL and PR/MR number into a PRRef.
func ParsePRRef(remoteURL string, number int) (PRRef, error) {
	if number <= 0 {
		return PRRef{}, fmt.Errorf("forge: PR number must be positive, got %d", number)
	}
	host, rawPath, err := parseRemoteHostAndPath(remoteURL)
	if err != nil {
		return PRRef{}, fmt.Errorf("forge: parse remote URL %q: %w", remoteURL, err)
	}
	owner, repo, err := splitOwnerRepo(rawPath)
	if err != nil {
		return PRRef{}, fmt.Errorf("forge: parse remote URL %q: %w", remoteURL, err)
	}
	return PRRef{
		Owner:  owner,
		Repo:   repo,
		Number: number,
		Host:   strings.ToLower(host),
	}, nil
}

func normalizeKind(k Kind) Kind {
	switch strings.ToLower(strings.TrimSpace(string(k))) {
	case string(KindGitHub):
		return KindGitHub
	case string(KindForgejo):
		return KindForgejo
	case string(KindGitea):
		return KindGitea
	case string(KindGitLab):
		return KindGitLab
	default:
		return KindUnknown
	}
}

func parseRemoteHostAndPath(raw string) (host, repoPath string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", errors.New("remote URL is empty")
	}
	if strings.ContainsAny(raw, " \t\r\n") {
		return "", "", errors.New("remote URL contains whitespace")
	}

	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return "", "", fmt.Errorf("invalid URL: %w", err)
		}
		if strings.TrimSpace(u.Host) == "" {
			return "", "", errors.New("missing host")
		}
		return strings.ToLower(strings.TrimSpace(u.Host)), u.Path, nil
	}

	// SCP-style git remote: [user@]host:owner/repo(.git)
	if colon := strings.Index(raw, ":"); colon > 0 && !strings.Contains(raw[:colon], "/") {
		hostPart := raw[:colon]
		pathPart := raw[colon+1:]
		if at := strings.LastIndex(hostPart, "@"); at >= 0 {
			hostPart = hostPart[at+1:]
		}
		hostPart = strings.TrimSpace(hostPart)
		if hostPart == "" {
			return "", "", errors.New("missing host")
		}
		return strings.ToLower(hostPart), pathPart, nil
	}

	// Bare hostname or host/owner/repo
	u, err := url.Parse("https://" + raw)
	if err != nil || strings.TrimSpace(u.Host) == "" {
		return "", "", errors.New("invalid remote URL")
	}
	return strings.ToLower(strings.TrimSpace(u.Host)), u.Path, nil
}

func splitOwnerRepo(rawPath string) (owner, repo string, err error) {
	trimmed := strings.TrimSpace(rawPath)
	trimmed = strings.Trim(trimmed, "/")
	trimmed = strings.TrimSuffix(trimmed, ".git")
	trimmed = strings.Trim(trimmed, "/")
	if trimmed == "" {
		return "", "", errors.New("missing repository path")
	}
	parts := strings.Split(trimmed, "/")
	if len(parts) < 2 {
		return "", "", fmt.Errorf("expected owner/repo path, got %q", rawPath)
	}
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return "", "", fmt.Errorf("invalid repository path %q", rawPath)
		}
	}
	owner = strings.Join(parts[:len(parts)-1], "/")
	repo = parts[len(parts)-1]
	return owner, repo, nil
}

func stripPort(hostport string) string {
	hostport = strings.TrimSpace(hostport)
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		return host
	}
	return strings.Trim(hostport, "[]")
}

func normalizeReviewEvent(event string) (string, error) {
	e := strings.ToUpper(strings.TrimSpace(event))
	if e == "" {
		return ReviewComment, nil
	}
	switch e {
	case ReviewApprove, ReviewComment, ReviewRequestChanges:
		return e, nil
	default:
		return "", fmt.Errorf("forge: unsupported review event %q", event)
	}
}

func normalizeCommitState(state string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(state))
	switch s {
	case CommitStatePending, CommitStateSuccess, CommitStateFailure, CommitStateError:
		return s, nil
	default:
		return "", fmt.Errorf("forge: unsupported commit status state %q", state)
	}
}

type apiTransport struct {
	kind         Kind
	baseURL      string
	httpClient   *http.Client
	maxBodyBytes int64
	applyHeaders func(*http.Request)
}

func newAPITransport(kind Kind, baseURL string, cfg ClientConfig, applyHeaders func(*http.Request)) (*apiTransport, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return nil, fmt.Errorf("forge %s: base URL is required", kind)
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("forge %s: invalid base URL %q", kind, baseURL)
	}

	var copied http.Client
	if cfg.HTTPClient == nil {
		timeout := cfg.Timeout
		if timeout <= 0 {
			timeout = DefaultTimeout
		}
		copied = http.Client{Timeout: timeout}
	} else {
		copied = *cfg.HTTPClient
		if cfg.Timeout > 0 && copied.Timeout == 0 {
			copied.Timeout = cfg.Timeout
		}
	}
	origRedirect := copied.CheckRedirect
	copied.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if origRedirect != nil {
			if err := origRedirect(req, via); err != nil {
				return err
			}
		} else if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if len(via) > 0 {
			orig := via[0].URL
			if strings.EqualFold(orig.Scheme, "https") && strings.EqualFold(req.URL.Scheme, "http") {
				return fmt.Errorf("forge %s: refusing insecure redirect downgrade from %s to %s", kind, orig.Scheme, req.URL.Scheme)
			}
			if !strings.EqualFold(req.URL.Scheme, orig.Scheme) || !strings.EqualFold(req.URL.Host, orig.Host) {
				req.Header.Del("Authorization")
				req.Header.Del("PRIVATE-TOKEN")
				req.Header.Del("Cookie")
				req.Header.Del("Proxy-Authorization")
			}
		}
		return nil
	}
	httpClient := &copied

	return &apiTransport{
		kind:         kind,
		baseURL:      baseURL,
		httpClient:   httpClient,
		maxBodyBytes: DefaultMaxBodyBytes,
		applyHeaders: applyHeaders,
	}, nil
}

func (t *apiTransport) doJSON(ctx context.Context, method, reqPath string, payload any, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}

	var bodyReader io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("forge %s: encode request %s %s: %w", t.kind, method, reqPath, err)
		}
		bodyReader = bytes.NewReader(raw)
	}

	fullURL := t.baseURL + reqPath
	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return fmt.Errorf("forge %s: build request %s %s: %w", t.kind, method, reqPath, err)
	}
	req.Header.Set("User-Agent", userAgent)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if t.applyHeaders != nil {
		t.applyHeaders(req)
	}

	resp, err := t.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("forge %s: request %s %s: %w", t.kind, method, reqPath, err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()

	limited := io.LimitReader(resp.Body, t.maxBodyBytes+1)
	respBody, err := io.ReadAll(limited)
	if err != nil {
		return fmt.Errorf("forge %s: read response %s %s: %w", t.kind, method, reqPath, err)
	}
	if int64(len(respBody)) > t.maxBodyBytes {
		return fmt.Errorf("forge %s: response %s %s exceeded %d bytes", t.kind, method, reqPath, t.maxBodyBytes)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		excerpt := strings.TrimSpace(string(respBody))
		if len(excerpt) > 512 {
			excerpt = excerpt[:512] + "..."
		}
		return &APIError{
			Kind:       t.kind,
			Method:     method,
			Path:       reqPath,
			StatusCode: resp.StatusCode,
			Body:       excerpt,
		}
	}

	if out != nil && len(bytes.TrimSpace(respBody)) > 0 {
		if err := json.Unmarshal(respBody, out); err != nil {
			return fmt.Errorf("forge %s: decode response %s %s: %w", t.kind, method, reqPath, err)
		}
	}
	return nil
}
