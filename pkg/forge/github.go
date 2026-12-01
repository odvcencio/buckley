package forge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// GitHubClient implements Client against the GitHub REST API v3.
type GitHubClient struct {
	transport *apiTransport
	host      string
}

var _ Client = (*GitHubClient)(nil)

// NewGitHubClient constructs a GitHub REST API v3 client.
func NewGitHubClient(cfg ClientConfig) (*GitHubClient, error) {
	baseURL := strings.TrimSpace(cfg.BaseURL)
	if baseURL == "" {
		baseURL = DefaultGitHubAPIURL
	}
	token := strings.TrimSpace(cfg.Token)
	tr, err := newAPITransport(KindGitHub, baseURL, cfg, func(req *http.Request) {
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
	})
	if err != nil {
		return nil, err
	}
	host := ""
	if u, err := url.Parse(tr.baseURL); err == nil {
		host = strings.ToLower(u.Host)
	}
	return &GitHubClient{transport: tr, host: host}, nil
}

// Kind returns KindGitHub.
func (c *GitHubClient) Kind() Kind {
	return KindGitHub
}

type githubUser struct {
	Login string `json:"login"`
}

type githubBranchRef struct {
	Ref string `json:"ref"`
	SHA string `json:"sha"`
}

type githubPRResponse struct {
	Number  int             `json:"number"`
	Title   string          `json:"title"`
	Body    string          `json:"body"`
	State   string          `json:"state"`
	HTMLURL string          `json:"html_url"`
	Draft   bool            `json:"draft"`
	User    githubUser      `json:"user"`
	Base    githubBranchRef `json:"base"`
	Head    githubBranchRef `json:"head"`
}

// GetPR fetches pull request metadata from GitHub.
func (c *GitHubClient) GetPR(ctx context.Context, ref PRRef) (*PullRequest, error) {
	if err := ref.Validate(); err != nil {
		return nil, err
	}
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d", url.PathEscape(ref.Owner), url.PathEscape(ref.Repo), ref.Number)
	var resp githubPRResponse
	if err := c.transport.doJSON(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	outRef := ref
	if outRef.Host == "" {
		outRef.Host = c.host
	}
	if resp.Number > 0 {
		outRef.Number = resp.Number
	}
	return &PullRequest{
		Ref:        outRef,
		Title:      resp.Title,
		Body:       resp.Body,
		Author:     resp.User.Login,
		State:      resp.State,
		BaseBranch: resp.Base.Ref,
		HeadBranch: resp.Head.Ref,
		BaseSHA:    resp.Base.SHA,
		HeadSHA:    resp.Head.SHA,
		URL:        resp.HTMLURL,
		Draft:      resp.Draft,
	}, nil
}

type githubCommentResponse struct {
	ID        int64      `json:"id"`
	Body      string     `json:"body"`
	HTMLURL   string     `json:"html_url"`
	User      githubUser `json:"user"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// ListComments lists issue-level comments on a GitHub pull request.
func (c *GitHubClient) ListComments(ctx context.Context, ref PRRef) ([]Comment, error) {
	if err := ref.Validate(); err != nil {
		return nil, err
	}
	path := fmt.Sprintf("/repos/%s/%s/issues/%d/comments?per_page=100", url.PathEscape(ref.Owner), url.PathEscape(ref.Repo), ref.Number)
	var raw []githubCommentResponse
	if err := c.transport.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}
	comments := make([]Comment, 0, len(raw))
	for _, item := range raw {
		comments = append(comments, Comment{
			ID:        strconv.FormatInt(item.ID, 10),
			Author:    item.User.Login,
			Body:      item.Body,
			URL:       item.HTMLURL,
			CreatedAt: item.CreatedAt,
			UpdatedAt: item.UpdatedAt,
		})
	}
	return comments, nil
}

type githubReviewCommentRequest struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Side string `json:"side,omitempty"`
	Body string `json:"body"`
}

type githubReviewRequest struct {
	CommitID string                       `json:"commit_id,omitempty"`
	Body     string                       `json:"body"`
	Event    string                       `json:"event"`
	Comments []githubReviewCommentRequest `json:"comments,omitempty"`
}

type githubIDResponse struct {
	ID int64 `json:"id"`
}

// PostReview submits a pull request review with optional inline comments on GitHub.
func (c *GitHubClient) PostReview(ctx context.Context, ref PRRef, review ReviewSubmission) (string, error) {
	if err := ref.Validate(); err != nil {
		return "", err
	}
	event, err := normalizeReviewEvent(review.Event)
	if err != nil {
		return "", err
	}
	inline := make([]githubReviewCommentRequest, 0, len(review.Comments))
	for _, ic := range review.Comments {
		if strings.TrimSpace(ic.Path) == "" || ic.Line <= 0 {
			return "", fmt.Errorf("forge github: inline comment requires path and positive line, got %q:%d", ic.Path, ic.Line)
		}
		inline = append(inline, githubReviewCommentRequest{
			Path: ic.Path,
			Line: ic.Line,
			Side: "RIGHT",
			Body: ic.Body,
		})
	}

	reqBody := githubReviewRequest{
		CommitID: strings.TrimSpace(review.CommitSHA),
		Body:     review.Body,
		Event:    event,
		Comments: inline,
	}
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/reviews", url.PathEscape(ref.Owner), url.PathEscape(ref.Repo), ref.Number)
	var resp githubIDResponse
	if err := c.transport.doJSON(ctx, http.MethodPost, path, reqBody, &resp); err != nil {
		return "", err
	}
	return strconv.FormatInt(resp.ID, 10), nil
}

type githubCommentBodyRequest struct {
	Body string `json:"body"`
}

// PostComment posts a new comment on a GitHub pull request.
func (c *GitHubClient) PostComment(ctx context.Context, ref PRRef, body string) (string, error) {
	if err := ref.Validate(); err != nil {
		return "", err
	}
	if strings.TrimSpace(body) == "" {
		return "", errors.New("forge github: comment body is required")
	}
	path := fmt.Sprintf("/repos/%s/%s/issues/%d/comments", url.PathEscape(ref.Owner), url.PathEscape(ref.Repo), ref.Number)
	var resp githubIDResponse
	if err := c.transport.doJSON(ctx, http.MethodPost, path, githubCommentBodyRequest{Body: body}, &resp); err != nil {
		return "", err
	}
	return strconv.FormatInt(resp.ID, 10), nil
}

// UpdateComment updates an existing issue/PR comment on GitHub.
func (c *GitHubClient) UpdateComment(ctx context.Context, ref PRRef, commentID, body string) error {
	if err := ref.Validate(); err != nil {
		return err
	}
	commentID = strings.TrimSpace(commentID)
	if commentID == "" {
		return errors.New("forge github: comment ID is required")
	}
	if strings.TrimSpace(body) == "" {
		return errors.New("forge github: comment body is required")
	}
	path := fmt.Sprintf("/repos/%s/%s/issues/comments/%s", url.PathEscape(ref.Owner), url.PathEscape(ref.Repo), url.PathEscape(commentID))
	return c.transport.doJSON(ctx, http.MethodPatch, path, githubCommentBodyRequest{Body: body}, nil)
}

type githubStatusRequest struct {
	State       string `json:"state"`
	TargetURL   string `json:"target_url,omitempty"`
	Description string `json:"description,omitempty"`
	Context     string `json:"context,omitempty"`
}

// SetCommitStatus sets a commit status check on GitHub.
func (c *GitHubClient) SetCommitStatus(ctx context.Context, ref PRRef, sha string, status CommitStatus) error {
	if err := ref.Validate(); err != nil {
		return err
	}
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return errors.New("forge github: commit SHA is required")
	}
	state, err := normalizeCommitState(status.State)
	if err != nil {
		return err
	}
	reqBody := githubStatusRequest{
		State:       state,
		TargetURL:   strings.TrimSpace(status.TargetURL),
		Description: status.Description,
		Context:     strings.TrimSpace(status.Context),
	}
	path := fmt.Sprintf("/repos/%s/%s/statuses/%s", url.PathEscape(ref.Owner), url.PathEscape(ref.Repo), url.PathEscape(sha))
	return c.transport.doJSON(ctx, http.MethodPost, path, reqBody, nil)
}
