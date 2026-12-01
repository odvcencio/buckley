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

// GitLabClient implements Client against the GitLab REST API v4.
type GitLabClient struct {
	transport *apiTransport
	host      string
}

var _ Client = (*GitLabClient)(nil)

// NewGitLabClient constructs a GitLab API v4 client.
func NewGitLabClient(cfg ClientConfig) (*GitLabClient, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = DefaultGitLabAPIURL
	}
	baseURL = strings.TrimSuffix(baseURL, "/api/v4")

	token := strings.TrimSpace(cfg.Token)
	tr, err := newAPITransport(KindGitLab, baseURL, cfg, func(req *http.Request) {
		req.Header.Set("Accept", "application/json")
		if token != "" {
			req.Header.Set("PRIVATE-TOKEN", token)
		}
	})
	if err != nil {
		return nil, err
	}
	host := ""
	if u, err := url.Parse(tr.baseURL); err == nil {
		host = strings.ToLower(u.Host)
	}
	return &GitLabClient{transport: tr, host: host}, nil
}

// Kind returns KindGitLab.
func (c *GitLabClient) Kind() Kind {
	return KindGitLab
}

func gitlabProjectPath(ref PRRef) string {
	return url.PathEscape(ref.FullName())
}

type gitlabUser struct {
	Username string `json:"username"`
}

type gitlabDiffRefs struct {
	BaseSHA  string `json:"base_sha"`
	HeadSHA  string `json:"head_sha"`
	StartSHA string `json:"start_sha"`
}

type gitlabMRResponse struct {
	IID            int            `json:"iid"`
	Title          string         `json:"title"`
	Description    string         `json:"description"`
	State          string         `json:"state"`
	WebURL         string         `json:"web_url"`
	Draft          bool           `json:"draft"`
	WorkInProgress bool           `json:"work_in_progress"`
	Author         gitlabUser     `json:"author"`
	TargetBranch   string         `json:"target_branch"`
	SourceBranch   string         `json:"source_branch"`
	SHA            string         `json:"sha"`
	DiffRefs       gitlabDiffRefs `json:"diff_refs"`
}

func (c *GitLabClient) getMR(ctx context.Context, ref PRRef) (*gitlabMRResponse, error) {
	path := fmt.Sprintf("/api/v4/projects/%s/merge_requests/%d", gitlabProjectPath(ref), ref.Number)
	var resp gitlabMRResponse
	if err := c.transport.doJSON(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetPR fetches merge request metadata from GitLab.
func (c *GitLabClient) GetPR(ctx context.Context, ref PRRef) (*PullRequest, error) {
	if err := ref.Validate(); err != nil {
		return nil, err
	}
	resp, err := c.getMR(ctx, ref)
	if err != nil {
		return nil, err
	}
	outRef := ref
	if outRef.Host == "" {
		outRef.Host = c.host
	}
	if resp.IID > 0 {
		outRef.Number = resp.IID
	}
	headSHA := resp.DiffRefs.HeadSHA
	if headSHA == "" {
		headSHA = resp.SHA
	}
	return &PullRequest{
		Ref:        outRef,
		Title:      resp.Title,
		Body:       resp.Description,
		Author:     resp.Author.Username,
		State:      resp.State,
		BaseBranch: resp.TargetBranch,
		HeadBranch: resp.SourceBranch,
		BaseSHA:    resp.DiffRefs.BaseSHA,
		HeadSHA:    headSHA,
		URL:        resp.WebURL,
		Draft:      resp.Draft || resp.WorkInProgress,
	}, nil
}

type gitlabNotePosition struct {
	NewPath string `json:"new_path"`
	NewLine int    `json:"new_line"`
}

type gitlabNoteResponse struct {
	ID        int64               `json:"id"`
	Body      string              `json:"body"`
	System    bool                `json:"system"`
	Author    gitlabUser          `json:"author"`
	Position  *gitlabNotePosition `json:"position,omitempty"`
	CreatedAt time.Time           `json:"created_at"`
	UpdatedAt time.Time           `json:"updated_at"`
}

// ListComments lists non-system merge request notes on GitLab.
func (c *GitLabClient) ListComments(ctx context.Context, ref PRRef) ([]Comment, error) {
	if err := ref.Validate(); err != nil {
		return nil, err
	}
	path := fmt.Sprintf("/api/v4/projects/%s/merge_requests/%d/notes?per_page=100", gitlabProjectPath(ref), ref.Number)
	var raw []gitlabNoteResponse
	if err := c.transport.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}
	comments := make([]Comment, 0, len(raw))
	for _, item := range raw {
		if item.System {
			continue
		}
		comment := Comment{
			ID:        strconv.FormatInt(item.ID, 10),
			Author:    item.Author.Username,
			Body:      item.Body,
			CreatedAt: item.CreatedAt,
			UpdatedAt: item.UpdatedAt,
		}
		if item.Position != nil {
			comment.Path = item.Position.NewPath
			comment.Line = item.Position.NewLine
		}
		comments = append(comments, comment)
	}
	return comments, nil
}

type gitlabDiscussionPosition struct {
	PositionType string `json:"position_type"`
	BaseSHA      string `json:"base_sha"`
	StartSHA     string `json:"start_sha"`
	HeadSHA      string `json:"head_sha"`
	OldPath      string `json:"old_path"`
	NewPath      string `json:"new_path"`
	NewLine      int    `json:"new_line"`
}

type gitlabDiscussionRequest struct {
	Body     string                   `json:"body"`
	Position gitlabDiscussionPosition `json:"position"`
}

type gitlabDiscussionResponse struct {
	ID string `json:"id"`
}

type gitlabApproveRequest struct {
	SHA string `json:"sha,omitempty"`
}

// PostReview submits inline diff discussions, an optional summary note, and optional approval on GitLab.
func (c *GitLabClient) PostReview(ctx context.Context, ref PRRef, review ReviewSubmission) (string, error) {
	if err := ref.Validate(); err != nil {
		return "", err
	}
	event, err := normalizeReviewEvent(review.Event)
	if err != nil {
		return "", err
	}

	var firstDiscussionID string
	if len(review.Comments) > 0 {
		for _, ic := range review.Comments {
			if strings.TrimSpace(ic.Path) == "" || ic.Line <= 0 {
				return "", fmt.Errorf("forge gitlab: inline comment requires path and positive line, got %q:%d", ic.Path, ic.Line)
			}
		}
		mr, err := c.getMR(ctx, ref)
		if err != nil {
			return "", fmt.Errorf("forge gitlab: fetch MR diff refs for inline comments: %w", err)
		}
		headSHA := strings.TrimSpace(review.CommitSHA)
		if headSHA == "" {
			headSHA = mr.DiffRefs.HeadSHA
		}
		if headSHA == "" {
			headSHA = mr.SHA
		}
		startSHA := mr.DiffRefs.StartSHA
		if startSHA == "" {
			startSHA = mr.DiffRefs.BaseSHA
		}

		discPath := fmt.Sprintf("/api/v4/projects/%s/merge_requests/%d/discussions", gitlabProjectPath(ref), ref.Number)
		for _, ic := range review.Comments {
			reqBody := gitlabDiscussionRequest{
				Body: ic.Body,
				Position: gitlabDiscussionPosition{
					PositionType: "text",
					BaseSHA:      mr.DiffRefs.BaseSHA,
					StartSHA:     startSHA,
					HeadSHA:      headSHA,
					OldPath:      ic.Path,
					NewPath:      ic.Path,
					NewLine:      ic.Line,
				},
			}
			var discResp gitlabDiscussionResponse
			if err := c.transport.doJSON(ctx, http.MethodPost, discPath, reqBody, &discResp); err != nil {
				return "", err
			}
			if firstDiscussionID == "" {
				firstDiscussionID = discResp.ID
			}
		}
	}

	var noteID string
	if strings.TrimSpace(review.Body) != "" {
		noteID, err = c.PostComment(ctx, ref, review.Body)
		if err != nil {
			return "", err
		}
	}

	if event == ReviewApprove {
		approvePath := fmt.Sprintf("/api/v4/projects/%s/merge_requests/%d/approve", gitlabProjectPath(ref), ref.Number)
		var approveBody any
		if sha := strings.TrimSpace(review.CommitSHA); sha != "" {
			approveBody = gitlabApproveRequest{SHA: sha}
		}
		if err := c.transport.doJSON(ctx, http.MethodPost, approvePath, approveBody, nil); err != nil {
			return "", err
		}
	}

	if noteID != "" {
		return noteID, nil
	}
	if firstDiscussionID != "" {
		return firstDiscussionID, nil
	}
	if event == ReviewApprove {
		return "approved", nil
	}
	return "", nil
}

type gitlabNoteBodyRequest struct {
	Body string `json:"body"`
}

type gitlabIDResponse struct {
	ID int64 `json:"id"`
}

// PostComment creates a new note on a GitLab merge request.
func (c *GitLabClient) PostComment(ctx context.Context, ref PRRef, body string) (string, error) {
	if err := ref.Validate(); err != nil {
		return "", err
	}
	if strings.TrimSpace(body) == "" {
		return "", errors.New("forge gitlab: comment body is required")
	}
	path := fmt.Sprintf("/api/v4/projects/%s/merge_requests/%d/notes", gitlabProjectPath(ref), ref.Number)
	var resp gitlabIDResponse
	if err := c.transport.doJSON(ctx, http.MethodPost, path, gitlabNoteBodyRequest{Body: body}, &resp); err != nil {
		return "", err
	}
	return strconv.FormatInt(resp.ID, 10), nil
}

// UpdateComment updates an existing note on a GitLab merge request.
func (c *GitLabClient) UpdateComment(ctx context.Context, ref PRRef, commentID, body string) error {
	if err := ref.Validate(); err != nil {
		return err
	}
	commentID = strings.TrimSpace(commentID)
	if commentID == "" {
		return errors.New("forge gitlab: comment ID is required")
	}
	if strings.TrimSpace(body) == "" {
		return errors.New("forge gitlab: comment body is required")
	}
	path := fmt.Sprintf("/api/v4/projects/%s/merge_requests/%d/notes/%s", gitlabProjectPath(ref), ref.Number, url.PathEscape(commentID))
	return c.transport.doJSON(ctx, http.MethodPut, path, gitlabNoteBodyRequest{Body: body}, nil)
}

type gitlabStatusRequest struct {
	State       string `json:"state"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	TargetURL   string `json:"target_url,omitempty"`
}

// SetCommitStatus sets a commit status check on GitLab.
func (c *GitLabClient) SetCommitStatus(ctx context.Context, ref PRRef, sha string, status CommitStatus) error {
	if err := ref.Validate(); err != nil {
		return err
	}
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return errors.New("forge gitlab: commit SHA is required")
	}
	glState, err := mapGitLabCommitState(status.State)
	if err != nil {
		return err
	}
	reqBody := gitlabStatusRequest{
		State:       glState,
		Name:        strings.TrimSpace(status.Context),
		Description: status.Description,
		TargetURL:   strings.TrimSpace(status.TargetURL),
	}
	path := fmt.Sprintf("/api/v4/projects/%s/statuses/%s", gitlabProjectPath(ref), url.PathEscape(sha))
	return c.transport.doJSON(ctx, http.MethodPost, path, reqBody, nil)
}

func mapGitLabCommitState(state string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case CommitStatePending:
		return "pending", nil
	case CommitStateSuccess:
		return "success", nil
	case CommitStateFailure, CommitStateError, "failed":
		return "failed", nil
	case "running":
		return "running", nil
	case "canceled":
		return "canceled", nil
	default:
		return "", fmt.Errorf("forge gitlab: unsupported commit status state %q", state)
	}
}
