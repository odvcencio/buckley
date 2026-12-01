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

// ForgejoClient implements Client against the Forgejo and Gitea REST API v1.
type ForgejoClient struct {
	kind      Kind
	transport *apiTransport
	host      string
}

var _ Client = (*ForgejoClient)(nil)

// NewForgejoClient constructs a Forgejo or Gitea API v1 client.
func NewForgejoClient(cfg ClientConfig) (*ForgejoClient, error) {
	kind := normalizeKind(cfg.Kind)
	if kind != KindGitea {
		kind = KindForgejo
	}

	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	baseURL = strings.TrimSuffix(baseURL, "/api/v1")
	if baseURL == "" {
		return nil, fmt.Errorf("forge %s: base URL is required", kind)
	}

	token := strings.TrimSpace(cfg.Token)
	tr, err := newAPITransport(kind, baseURL, cfg, func(req *http.Request) {
		req.Header.Set("Accept", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "token "+token)
		}
	})
	if err != nil {
		return nil, err
	}
	host := ""
	if u, err := url.Parse(tr.baseURL); err == nil {
		host = strings.ToLower(u.Host)
	}
	return &ForgejoClient{
		kind:      kind,
		transport: tr,
		host:      host,
	}, nil
}

// Kind returns KindForgejo or KindGitea depending on client configuration.
func (c *ForgejoClient) Kind() Kind {
	return c.kind
}

type forgejoUser struct {
	Login    string `json:"login"`
	Username string `json:"username"`
}

func (u forgejoUser) name() string {
	if strings.TrimSpace(u.Login) != "" {
		return u.Login
	}
	return u.Username
}

type forgejoBranchRef struct {
	Ref string `json:"ref"`
	SHA string `json:"sha"`
}

type forgejoPRResponse struct {
	Number  int              `json:"number"`
	Title   string           `json:"title"`
	Body    string           `json:"body"`
	State   string           `json:"state"`
	HTMLURL string           `json:"html_url"`
	Draft   bool             `json:"draft"`
	User    forgejoUser      `json:"user"`
	Base    forgejoBranchRef `json:"base"`
	Head    forgejoBranchRef `json:"head"`
}

// GetPR fetches pull request metadata from Forgejo or Gitea.
func (c *ForgejoClient) GetPR(ctx context.Context, ref PRRef) (*PullRequest, error) {
	if err := ref.Validate(); err != nil {
		return nil, err
	}
	path := fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d", url.PathEscape(ref.Owner), url.PathEscape(ref.Repo), ref.Number)
	var resp forgejoPRResponse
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
		Author:     resp.User.name(),
		State:      resp.State,
		BaseBranch: resp.Base.Ref,
		HeadBranch: resp.Head.Ref,
		BaseSHA:    resp.Base.SHA,
		HeadSHA:    resp.Head.SHA,
		URL:        resp.HTMLURL,
		Draft:      resp.Draft,
	}, nil
}

type forgejoCommentResponse struct {
	ID        int64       `json:"id"`
	Body      string      `json:"body"`
	HTMLURL   string      `json:"html_url"`
	User      forgejoUser `json:"user"`
	CreatedAt time.Time   `json:"created_at"`
	UpdatedAt time.Time   `json:"updated_at"`
}

// ListComments lists issue-level comments on a Forgejo/Gitea pull request.
func (c *ForgejoClient) ListComments(ctx context.Context, ref PRRef) ([]Comment, error) {
	if err := ref.Validate(); err != nil {
		return nil, err
	}
	path := fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d/comments", url.PathEscape(ref.Owner), url.PathEscape(ref.Repo), ref.Number)
	var raw []forgejoCommentResponse
	if err := c.transport.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}
	comments := make([]Comment, 0, len(raw))
	for _, item := range raw {
		comments = append(comments, Comment{
			ID:        strconv.FormatInt(item.ID, 10),
			Author:    item.User.name(),
			Body:      item.Body,
			URL:       item.HTMLURL,
			CreatedAt: item.CreatedAt,
			UpdatedAt: item.UpdatedAt,
		})
	}
	return comments, nil
}

type forgejoReviewCommentRequest struct {
	Path        string `json:"path"`
	Body        string `json:"body"`
	NewPosition int    `json:"new_position"`
}

type forgejoReviewRequest struct {
	CommitID string                        `json:"commit_id,omitempty"`
	Body     string                        `json:"body"`
	Event    string                        `json:"event"`
	Comments []forgejoReviewCommentRequest `json:"comments,omitempty"`
}

type forgejoIDResponse struct {
	ID int64 `json:"id"`
}

// PostReview submits a pull request review with optional inline comments on Forgejo/Gitea.
func (c *ForgejoClient) PostReview(ctx context.Context, ref PRRef, review ReviewSubmission) (string, error) {
	if err := ref.Validate(); err != nil {
		return "", err
	}
	event, err := normalizeReviewEvent(review.Event)
	if err != nil {
		return "", err
	}
	forgejoEvent := event
	if event == ReviewApprove {
		forgejoEvent = "APPROVED"
	}

	inline := make([]forgejoReviewCommentRequest, 0, len(review.Comments))
	for _, ic := range review.Comments {
		if strings.TrimSpace(ic.Path) == "" || ic.Line <= 0 {
			return "", fmt.Errorf("forge %s: inline comment requires path and positive line, got %q:%d", c.kind, ic.Path, ic.Line)
		}
		inline = append(inline, forgejoReviewCommentRequest{
			Path:        ic.Path,
			Body:        ic.Body,
			NewPosition: ic.Line,
		})
	}

	reqBody := forgejoReviewRequest{
		CommitID: strings.TrimSpace(review.CommitSHA),
		Body:     review.Body,
		Event:    forgejoEvent,
		Comments: inline,
	}
	path := fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d/reviews", url.PathEscape(ref.Owner), url.PathEscape(ref.Repo), ref.Number)
	var resp forgejoIDResponse
	if err := c.transport.doJSON(ctx, http.MethodPost, path, reqBody, &resp); err != nil {
		return "", err
	}
	return strconv.FormatInt(resp.ID, 10), nil
}

type forgejoCommentBodyRequest struct {
	Body string `json:"body"`
}

// PostComment posts a new comment on a Forgejo/Gitea pull request.
func (c *ForgejoClient) PostComment(ctx context.Context, ref PRRef, body string) (string, error) {
	if err := ref.Validate(); err != nil {
		return "", err
	}
	if strings.TrimSpace(body) == "" {
		return "", fmt.Errorf("forge %s: comment body is required", c.kind)
	}
	path := fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d/comments", url.PathEscape(ref.Owner), url.PathEscape(ref.Repo), ref.Number)
	var resp forgejoIDResponse
	if err := c.transport.doJSON(ctx, http.MethodPost, path, forgejoCommentBodyRequest{Body: body}, &resp); err != nil {
		return "", err
	}
	return strconv.FormatInt(resp.ID, 10), nil
}

// UpdateComment updates an existing issue/PR comment on Forgejo/Gitea.
func (c *ForgejoClient) UpdateComment(ctx context.Context, ref PRRef, commentID, body string) error {
	if err := ref.Validate(); err != nil {
		return err
	}
	commentID = strings.TrimSpace(commentID)
	if commentID == "" {
		return fmt.Errorf("forge %s: comment ID is required", c.kind)
	}
	if strings.TrimSpace(body) == "" {
		return fmt.Errorf("forge %s: comment body is required", c.kind)
	}
	path := fmt.Sprintf("/api/v1/repos/%s/%s/issues/comments/%s", url.PathEscape(ref.Owner), url.PathEscape(ref.Repo), url.PathEscape(commentID))
	return c.transport.doJSON(ctx, http.MethodPatch, path, forgejoCommentBodyRequest{Body: body}, nil)
}

type forgejoStatusRequest struct {
	State       string `json:"state"`
	TargetURL   string `json:"target_url,omitempty"`
	Description string `json:"description,omitempty"`
	Context     string `json:"context,omitempty"`
}

// SetCommitStatus sets a commit status check on Forgejo/Gitea.
func (c *ForgejoClient) SetCommitStatus(ctx context.Context, ref PRRef, sha string, status CommitStatus) error {
	if err := ref.Validate(); err != nil {
		return err
	}
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return errors.New("forge: commit SHA is required")
	}
	state, err := normalizeCommitState(status.State)
	if err != nil {
		return err
	}
	reqBody := forgejoStatusRequest{
		State:       state,
		TargetURL:   strings.TrimSpace(status.TargetURL),
		Description: status.Description,
		Context:     strings.TrimSpace(status.Context),
	}
	path := fmt.Sprintf("/api/v1/repos/%s/%s/statuses/%s", url.PathEscape(ref.Owner), url.PathEscape(ref.Repo), url.PathEscape(sha))
	return c.transport.doJSON(ctx, http.MethodPost, path, reqBody, nil)
}
