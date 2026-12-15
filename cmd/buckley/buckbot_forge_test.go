package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/forge"
	"m31labs.dev/buckley/pkg/gitwatcher"
	"m31labs.dev/buckley/pkg/oneshot/commands"
)

// buckbotForgeRecordingClient is a fake forge.Client that records calls for
// assertions in the TestBuckbotForge_* tests.
type buckbotForgeRecordingClient struct {
	forgeKind forge.Kind

	comments  []forge.Comment
	listErr   error
	postErr   error
	statusErr error

	listCalls   int
	listRefs    []forge.PRRef
	postCalls   []buckbotForgeRecordedReview
	statusCalls []buckbotForgeRecordedStatus
}

type buckbotForgeRecordedReview struct {
	ref        forge.PRRef
	submission forge.ReviewSubmission
}

type buckbotForgeRecordedStatus struct {
	ref    forge.PRRef
	sha    string
	status forge.CommitStatus
}

var _ forge.Client = (*buckbotForgeRecordingClient)(nil)

func (c *buckbotForgeRecordingClient) Kind() forge.Kind {
	if c.forgeKind != "" {
		return c.forgeKind
	}
	return forge.KindGitHub
}

func (c *buckbotForgeRecordingClient) GetPR(_ context.Context, ref forge.PRRef) (*forge.PullRequest, error) {
	return &forge.PullRequest{Ref: ref}, nil
}

func (c *buckbotForgeRecordingClient) ListComments(_ context.Context, ref forge.PRRef) ([]forge.Comment, error) {
	c.listCalls++
	c.listRefs = append(c.listRefs, ref)
	return c.comments, c.listErr
}

func (c *buckbotForgeRecordingClient) PostReview(_ context.Context, ref forge.PRRef, review forge.ReviewSubmission) (string, error) {
	c.postCalls = append(c.postCalls, buckbotForgeRecordedReview{ref: ref, submission: review})
	return "review-123", c.postErr
}

func (c *buckbotForgeRecordingClient) PostComment(_ context.Context, _ forge.PRRef, _ string) (string, error) {
	return "comment-123", nil
}

func (c *buckbotForgeRecordingClient) UpdateComment(_ context.Context, _ forge.PRRef, _, _ string) error {
	return nil
}

func (c *buckbotForgeRecordingClient) SetCommitStatus(_ context.Context, ref forge.PRRef, sha string, status forge.CommitStatus) error {
	c.statusCalls = append(c.statusCalls, buckbotForgeRecordedStatus{ref: ref, sha: sha, status: status})
	return c.statusErr
}

func TestBuckbotForge_ResolveTokenExplicitEnvAndFallbacks(t *testing.T) {
	allTokenEnvs := []string{
		"BUCKBOT_FORGE_TEST_TOKEN",
		"GITHUB_TOKEN", "GH_TOKEN",
		"GITLAB_TOKEN", "GL_TOKEN",
		"FORGEJO_TOKEN", "GITEA_TOKEN",
	}
	setEnvs := func(t *testing.T, values map[string]string) {
		t.Helper()
		for _, name := range allTokenEnvs {
			t.Setenv(name, values[name])
		}
	}

	t.Run("explicit env wins over kind fallback", func(t *testing.T) {
		setEnvs(t, map[string]string{
			"BUCKBOT_FORGE_TEST_TOKEN": "  explicit-token  ",
			"GITHUB_TOKEN":             "github-token",
		})
		if got := resolveBuckbotForgeToken(forge.KindGitHub, " BUCKBOT_FORGE_TEST_TOKEN "); got != "explicit-token" {
			t.Fatalf("resolveBuckbotForgeToken() = %q, want %q", got, "explicit-token")
		}
	})

	t.Run("blank explicit env falls through to GitHub vars in order", func(t *testing.T) {
		setEnvs(t, map[string]string{
			"BUCKBOT_FORGE_TEST_TOKEN": "   ",
			"GITHUB_TOKEN":             "  ",
			"GH_TOKEN":                 "gh-token",
		})
		if got := resolveBuckbotForgeToken(forge.KindGitHub, "BUCKBOT_FORGE_TEST_TOKEN"); got != "gh-token" {
			t.Fatalf("resolveBuckbotForgeToken() = %q, want %q", got, "gh-token")
		}
	})

	t.Run("GitHub prefers GITHUB_TOKEN over GH_TOKEN", func(t *testing.T) {
		setEnvs(t, map[string]string{"GITHUB_TOKEN": "github-token", "GH_TOKEN": "gh-token"})
		if got := resolveBuckbotForgeToken(forge.KindGitHub, ""); got != "github-token" {
			t.Fatalf("resolveBuckbotForgeToken() = %q, want %q", got, "github-token")
		}
	})

	t.Run("GitLab falls back to GL_TOKEN", func(t *testing.T) {
		setEnvs(t, map[string]string{"GL_TOKEN": "gl-token"})
		if got := resolveBuckbotForgeToken(forge.KindGitLab, ""); got != "gl-token" {
			t.Fatalf("resolveBuckbotForgeToken() = %q, want %q", got, "gl-token")
		}
	})

	t.Run("Forgejo and Gitea share FORGEJO_TOKEN then GITEA_TOKEN order", func(t *testing.T) {
		setEnvs(t, map[string]string{"FORGEJO_TOKEN": "forgejo-token", "GITEA_TOKEN": "gitea-token"})
		if got := resolveBuckbotForgeToken(forge.KindForgejo, ""); got != "forgejo-token" {
			t.Fatalf("resolveBuckbotForgeToken(Forgejo) = %q, want %q", got, "forgejo-token")
		}
		if got := resolveBuckbotForgeToken(forge.KindGitea, ""); got != "forgejo-token" {
			t.Fatalf("resolveBuckbotForgeToken(Gitea) = %q, want %q", got, "forgejo-token")
		}
	})

	t.Run("Gitea uses FORGEJO_TOKEN when GITEA_TOKEN is blank", func(t *testing.T) {
		setEnvs(t, map[string]string{"FORGEJO_TOKEN": "forgejo-token", "GITEA_TOKEN": " "})
		if got := resolveBuckbotForgeToken(forge.KindGitea, ""); got != "forgejo-token" {
			t.Fatalf("resolveBuckbotForgeToken(Gitea) = %q, want %q", got, "forgejo-token")
		}
	})

	t.Run("unknown kind and missing vars yield empty token", func(t *testing.T) {
		setEnvs(t, map[string]string{"GITHUB_TOKEN": "github-token"})
		if got := resolveBuckbotForgeToken(forge.KindUnknown, ""); got != "" {
			t.Fatalf("resolveBuckbotForgeToken(Unknown) = %q, want empty", got)
		}
		if got := resolveBuckbotForgeToken(forge.KindGitLab, "BUCKBOT_FORGE_TEST_TOKEN"); got != "" {
			t.Fatalf("resolveBuckbotForgeToken(GitLab, blank) = %q, want empty", got)
		}
	})
}

func TestBuckbotForge_NewClient(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		kind    forge.Kind
		apiURL  string
		wantErr bool
		want    forge.Kind
	}{
		{name: "github default URL", kind: forge.KindGitHub, apiURL: "  ", want: forge.KindGitHub},
		{name: "github explicit URL", kind: forge.KindGitHub, apiURL: " https://api.github.com ", want: forge.KindGitHub},
		{name: "gitlab default URL", kind: forge.KindGitLab, want: forge.KindGitLab},
		{name: "gitlab explicit URL", kind: forge.KindGitLab, apiURL: "https://gitlab.com", want: forge.KindGitLab},
		{name: "forgejo", kind: forge.KindForgejo, apiURL: "https://codeberg.org", want: forge.KindForgejo},
		{name: "gitea", kind: forge.KindGitea, apiURL: "https://gitea.example.com", want: forge.KindGitea},
		{name: "forgejo requires URL", kind: forge.KindForgejo, wantErr: true},
		{name: "unknown kind and URL", kind: forge.KindUnknown, apiURL: "https://example.com", wantErr: true},
		{name: "kind inferred from GitHub URL", kind: forge.KindUnknown, apiURL: "https://github.com", want: forge.KindGitHub},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			client, err := newBuckbotForgeClient(test.kind, test.apiURL, " token ")
			if test.wantErr {
				if err == nil {
					t.Fatalf("newBuckbotForgeClient(%q, %q) error = nil, want error (client=%v)", test.kind, test.apiURL, client)
				}
				return
			}
			if err != nil {
				t.Fatalf("newBuckbotForgeClient(%q, %q) error = %v, want nil", test.kind, test.apiURL, err)
			}
			if client == nil {
				t.Fatalf("newBuckbotForgeClient(%q, %q) client = nil, want %q client", test.kind, test.apiURL, test.want)
			}
			if client.Kind() != test.want {
				t.Fatalf("client.Kind() = %q, want %q", client.Kind(), test.want)
			}
		})
	}
}

func TestBuckbotForge_ParsePRRef(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		input      string
		prNumber   int
		wantKind   forge.Kind
		wantOwner  string
		wantRepo   string
		wantNumber int
		wantHost   string
		wantErr    bool
	}{
		{
			name: "github pull URL without number argument", input: "https://github.com/owner/repo/pull/42",
			wantKind: forge.KindGitHub, wantOwner: "owner", wantRepo: "repo", wantNumber: 42, wantHost: "github.com",
		},
		{
			name: "github pull URL with matching number argument", input: "https://github.com/owner/repo/pull/42", prNumber: 42,
			wantKind: forge.KindGitHub, wantOwner: "owner", wantRepo: "repo", wantNumber: 42, wantHost: "github.com",
		},
		{
			name: "github repo URL with number argument", input: "https://github.com/owner/repo", prNumber: 7,
			wantKind: forge.KindGitHub, wantOwner: "owner", wantRepo: "repo", wantNumber: 7, wantHost: "github.com",
		},
		{
			name: "gitlab merge request URL", input: "https://gitlab.com/group/repo/-/merge_requests/9",
			wantKind: forge.KindGitLab, wantOwner: "group", wantRepo: "repo", wantNumber: 9, wantHost: "gitlab.com",
		},
		{
			name: "gitlab nested group merge request URL", input: "https://gitlab.com/group/sub/repo/-/merge_requests/3",
			wantKind: forge.KindGitLab, wantOwner: "group/sub", wantRepo: "repo", wantNumber: 3, wantHost: "gitlab.com",
		},
		{
			name: "gitlab repo URL with number argument", input: "https://gitlab.com/group/repo", prNumber: 4,
			wantKind: forge.KindGitLab, wantOwner: "group", wantRepo: "repo", wantNumber: 4, wantHost: "gitlab.com",
		},
		{
			name: "forgejo pulls URL", input: "https://codeberg.org/owner/repo/pulls/5",
			wantKind: forge.KindForgejo, wantOwner: "owner", wantRepo: "repo", wantNumber: 5, wantHost: "codeberg.org",
		},
		{
			name: "gitea pulls URL with number argument", input: "https://gitea.com/owner/repo/pulls/6", prNumber: 6,
			wantKind: forge.KindGitea, wantOwner: "owner", wantRepo: "repo", wantNumber: 6, wantHost: "gitea.com",
		},
		{
			name: "scp-like github remote", input: "git@github.com:owner/repo.git", prNumber: 11,
			wantKind: forge.KindGitHub, wantOwner: "owner", wantRepo: "repo", wantNumber: 11, wantHost: "github.com",
		},
		{
			name: "bare host pull URL", input: "github.com/owner/repo/pull/13",
			wantKind: forge.KindGitHub, wantOwner: "owner", wantRepo: "repo", wantNumber: 13, wantHost: "github.com",
		},
		{
			name: "owner/repo with number", input: "owner/repo", prNumber: 12,
			wantKind: forge.KindUnknown, wantOwner: "owner", wantRepo: "repo", wantNumber: 12,
		},
		{
			name: "owner/repo with embedded pull number", input: "owner/repo/pull/17",
			wantKind: forge.KindUnknown, wantOwner: "owner", wantRepo: "repo", wantNumber: 17,
		},
		{name: "empty input", input: "  ", prNumber: 5, wantErr: true},
		{name: "owner/repo without number", input: "owner/repo", wantErr: true},
		{name: "single segment", input: "repo", prNumber: 5, wantErr: true},
		{name: "repo URL without number", input: "https://github.com/owner/repo", wantErr: true},
		{name: "negative number argument", input: "owner/repo", prNumber: -1, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			kind, ref, err := parseBuckbotForgePRRef(test.input, test.prNumber)
			if test.wantErr {
				if err == nil {
					t.Fatalf("parseBuckbotForgePRRef(%q, %d) = (%q, %#v, nil), want error", test.input, test.prNumber, kind, ref)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseBuckbotForgePRRef(%q, %d) error = %v, want nil", test.input, test.prNumber, err)
			}
			if kind != test.wantKind {
				t.Errorf("kind = %q, want %q", kind, test.wantKind)
			}
			wantRef := forge.PRRef{Owner: test.wantOwner, Repo: test.wantRepo, Number: test.wantNumber, Host: test.wantHost}
			if ref != wantRef {
				t.Errorf("ref = %#v, want %#v", ref, wantRef)
			}
			if err := ref.Validate(); err != nil {
				t.Errorf("ref.Validate() = %v, want nil", err)
			}
		})
	}
}

func TestBuckbotForge_PostReviewRequestChangesAndInlineComments(t *testing.T) {
	t.Parallel()

	review := buckbotReviewWithTwoFindings()
	ref := forge.PRRef{Owner: "owner", Repo: "repo", Number: 42}
	headSHA := "1234567890abcdef1234"
	client := &buckbotForgeRecordingClient{
		forgeKind: forge.KindGitLab,
		comments:  []forge.Comment{{ID: "1", Body: "unrelated earlier comment"}},
	}

	if err := postBuckbotForgeReview(context.Background(), client, ref, headSHA, review); err != nil {
		t.Fatalf("postBuckbotForgeReview() error = %v, want nil", err)
	}
	if client.listCalls != 1 || len(client.listRefs) != 1 || client.listRefs[0] != ref {
		t.Fatalf("ListComments calls = %d refs=%#v, want one call for %#v", client.listCalls, client.listRefs, ref)
	}
	if len(client.postCalls) != 1 {
		t.Fatalf("PostReview calls = %d, want 1", len(client.postCalls))
	}
	call := client.postCalls[0]
	if call.ref != ref {
		t.Fatalf("PostReview ref = %#v, want %#v", call.ref, ref)
	}
	submission := call.submission
	if submission.Event != forge.ReviewRequestChanges {
		t.Fatalf("submission.Event = %q, want %q", submission.Event, forge.ReviewRequestChanges)
	}
	if submission.CommitSHA != headSHA {
		t.Fatalf("submission.CommitSHA = %q, want %q", submission.CommitSHA, headSHA)
	}
	if !strings.HasPrefix(submission.Body, buckbotFinalReviewMarkerPrefix) {
		t.Fatalf("submission.Body = %q, want final marker prefix %q", submission.Body, buckbotFinalReviewMarkerPrefix)
	}
	if !strings.Contains(submission.Body, headSHA+":") {
		t.Fatalf("submission.Body = %q, want marker containing head SHA %q", submission.Body, headSHA)
	}
	if !strings.Contains(submission.Body, "Buckbot · Grade C · CHANGES REQUESTED") {
		t.Fatalf("submission.Body = %q, want formatBuckbotGitHubReview output", submission.Body)
	}
	if !strings.Contains(submission.Body, "First defect") {
		t.Fatalf("submission.Body = %q, want original review text", submission.Body)
	}

	parsed := commands.ParseReview(review)
	if len(parsed.Findings) != 2 {
		t.Fatalf("parsed findings = %d, want 2 (fixture changed)", len(parsed.Findings))
	}
	if len(submission.Comments) != 2 {
		t.Fatalf("submission.Comments = %#v, want 2 inline comments", submission.Comments)
	}
	for i, want := range parsed.Findings {
		got := submission.Comments[i]
		if got.Path != want.File || got.Line != want.Line {
			t.Errorf("Comments[%d] = %q:%d, want %q:%d", i, got.Path, got.Line, want.File, want.Line)
		}
		if wantBody := formatBuckbotInlineFinding(want); got.Body != wantBody {
			t.Errorf("Comments[%d].Body = %q, want %q", i, got.Body, wantBody)
		}
	}
}

func TestBuckbotForge_PostReviewCommentWhenNoBlockers(t *testing.T) {
	t.Parallel()

	review := `## Grade: B

## Findings
### FINDING-001: [MINOR] Small defect
- **File**: minor.go:3
- **Evidence**: The minor condition fails.
- **Impact**: Logs contain the wrong value.
- **Fix**: Correct the minor condition.

## Verdict
- **Approved**: NO
- **Blockers**: NONE
- **Suggestions**: FINDING-001`
	ref := forge.PRRef{Owner: "owner", Repo: "repo", Number: 8}
	client := &buckbotForgeRecordingClient{forgeKind: forge.KindForgejo}

	if parsed := commands.ParseReview(review); parsed.HasBlockers() {
		t.Fatalf("fixture unexpectedly has blockers: %+v", parsed.Findings)
	}
	if err := postBuckbotForgeReview(context.Background(), client, ref, "abc123", review); err != nil {
		t.Fatalf("postBuckbotForgeReview() error = %v, want nil", err)
	}
	if len(client.postCalls) != 1 {
		t.Fatalf("PostReview calls = %d, want 1", len(client.postCalls))
	}
	submission := client.postCalls[0].submission
	if submission.Event != forge.ReviewComment {
		t.Fatalf("submission.Event = %q, want %q", submission.Event, forge.ReviewComment)
	}
	if !strings.HasPrefix(submission.Body, buckbotFinalReviewMarkerPrefix) {
		t.Fatalf("submission.Body = %q, want final marker prefix", submission.Body)
	}
	if len(submission.Comments) != 1 || submission.Comments[0].Path != "minor.go" || submission.Comments[0].Line != 3 {
		t.Fatalf("submission.Comments = %#v, want minor.go:3", submission.Comments)
	}
}

func TestBuckbotForge_PostReviewIdempotentMarkerDedup(t *testing.T) {
	t.Parallel()

	review := buckbotReviewWithTwoFindings()
	ref := forge.PRRef{Owner: "owner", Repo: "repo", Number: 42}
	headSHA := "1234567890abcdef"
	client := &buckbotForgeRecordingClient{forgeKind: forge.KindGitHub}

	if err := postBuckbotForgeReview(context.Background(), client, ref, headSHA, review); err != nil {
		t.Fatalf("first postBuckbotForgeReview() error = %v, want nil", err)
	}
	if len(client.postCalls) != 1 {
		t.Fatalf("PostReview calls after first post = %d, want 1", len(client.postCalls))
	}
	marker, _, _ := strings.Cut(client.postCalls[0].submission.Body, "\n")
	if !strings.HasPrefix(marker, buckbotFinalReviewMarkerPrefix) {
		t.Fatalf("first submission marker = %q, want prefix %q", marker, buckbotFinalReviewMarkerPrefix)
	}
	// The marker embedded anywhere in an existing comment must dedup, even
	// when it is not the leading line of that comment.
	client.comments = []forge.Comment{{ID: "9", Body: "earlier\n" + marker + "\ntrailing"}}

	if err := postBuckbotForgeReview(context.Background(), client, ref, headSHA, review); err != nil {
		t.Fatalf("second postBuckbotForgeReview() error = %v, want nil", err)
	}
	if client.listCalls != 2 {
		t.Fatalf("ListComments calls = %d, want 2 (checked on both posts)", client.listCalls)
	}
	if len(client.postCalls) != 1 {
		t.Fatalf("PostReview calls after dedup = %d, want still 1", len(client.postCalls))
	}

	// The marker value also matches what buckbotFinalReviewMarker computes
	// directly for this ref/head/body combination.
	parsed := commands.ParseReview(review)
	formatted := formatBuckbotGitHubReview(parsed, review, headSHA)
	markerComments := []map[string]any{
		{"path": "first.go", "line": 12, "side": "RIGHT", "body": formatBuckbotInlineFinding(parsed.Findings[0])},
		{"path": "second.go", "line": 24, "side": "RIGHT", "body": formatBuckbotInlineFinding(parsed.Findings[1])},
	}
	event := gitwatcher.PullRequestEvent{Repository: ref.FullName(), Number: ref.Number, HeadSHA: headSHA}
	if want := buckbotFinalReviewMarker(event, formatted, markerComments); marker != want {
		t.Fatalf("marker = %q, want buckbotFinalReviewMarker() = %q", marker, want)
	}
}

func TestBuckbotForge_PostReviewGuardsAndErrors(t *testing.T) {
	t.Parallel()

	ref := forge.PRRef{Owner: "owner", Repo: "repo", Number: 42}
	review := "## Grade: B\n\nLooks correct."
	sentinel := errors.New("forge boom")

	t.Run("nil client", func(t *testing.T) {
		t.Parallel()
		if err := postBuckbotForgeReview(context.Background(), nil, ref, "abc", review); err == nil {
			t.Fatal("postBuckbotForgeReview(nil client) error = nil, want error")
		}
	})

	t.Run("invalid ref", func(t *testing.T) {
		t.Parallel()
		client := &buckbotForgeRecordingClient{}
		if err := postBuckbotForgeReview(context.Background(), client, forge.PRRef{Owner: "owner"}, "abc", review); err == nil {
			t.Fatal("postBuckbotForgeReview(invalid ref) error = nil, want error")
		}
		if client.listCalls != 0 || len(client.postCalls) != 0 {
			t.Fatalf("client calls = list %d post %d, want none", client.listCalls, len(client.postCalls))
		}
	})

	t.Run("empty review", func(t *testing.T) {
		t.Parallel()
		client := &buckbotForgeRecordingClient{}
		if err := postBuckbotForgeReview(context.Background(), client, ref, "abc", "  \n "); err == nil {
			t.Fatal("postBuckbotForgeReview(empty review) error = nil, want error")
		}
		if client.listCalls != 0 || len(client.postCalls) != 0 {
			t.Fatalf("client calls = list %d post %d, want none", client.listCalls, len(client.postCalls))
		}
	})

	t.Run("ListComments error propagates without posting", func(t *testing.T) {
		t.Parallel()
		client := &buckbotForgeRecordingClient{listErr: sentinel}
		err := postBuckbotForgeReview(context.Background(), client, ref, "abc", review)
		if !errors.Is(err, sentinel) {
			t.Fatalf("postBuckbotForgeReview() error = %v, want sentinel", err)
		}
		if len(client.postCalls) != 0 {
			t.Fatalf("PostReview calls = %d, want 0", len(client.postCalls))
		}
	})

	t.Run("PostReview error propagates", func(t *testing.T) {
		t.Parallel()
		client := &buckbotForgeRecordingClient{postErr: sentinel}
		err := postBuckbotForgeReview(context.Background(), client, ref, "abc", review)
		if !errors.Is(err, sentinel) {
			t.Fatalf("postBuckbotForgeReview() error = %v, want sentinel", err)
		}
		if len(client.postCalls) != 1 {
			t.Fatalf("PostReview calls = %d, want 1", len(client.postCalls))
		}
	})
}

func TestBuckbotForge_PostCommitStatus(t *testing.T) {
	t.Parallel()

	ref := forge.PRRef{Owner: "owner", Repo: "repo", Number: 42}
	client := &buckbotForgeRecordingClient{forgeKind: forge.KindGitea}

	if err := postBuckbotCommitStatus(context.Background(), client, ref, "abc123", "success", "review complete"); err != nil {
		t.Fatalf("postBuckbotCommitStatus() error = %v, want nil", err)
	}
	if len(client.statusCalls) != 1 {
		t.Fatalf("SetCommitStatus calls = %d, want 1", len(client.statusCalls))
	}
	call := client.statusCalls[0]
	if call.ref != ref {
		t.Fatalf("status ref = %#v, want %#v", call.ref, ref)
	}
	if call.sha != "abc123" {
		t.Fatalf("status sha = %q, want %q", call.sha, "abc123")
	}
	wantStatus := forge.CommitStatus{State: "success", Context: "buckbot/review", Description: "review complete"}
	if call.status != wantStatus {
		t.Fatalf("status = %#v, want %#v", call.status, wantStatus)
	}
}

func TestBuckbotForge_PostCommitStatusGuardsAndErrors(t *testing.T) {
	t.Parallel()

	ref := forge.PRRef{Owner: "owner", Repo: "repo", Number: 42}
	sentinel := errors.New("status boom")

	if err := postBuckbotCommitStatus(context.Background(), nil, ref, "abc", "success", "done"); err == nil {
		t.Fatal("postBuckbotCommitStatus(nil client) error = nil, want error")
	}

	client := &buckbotForgeRecordingClient{}
	if err := postBuckbotCommitStatus(context.Background(), client, forge.PRRef{}, "abc", "success", "done"); err == nil {
		t.Fatal("postBuckbotCommitStatus(invalid ref) error = nil, want error")
	}
	if err := postBuckbotCommitStatus(context.Background(), client, ref, "  ", "success", "done"); err == nil {
		t.Fatal("postBuckbotCommitStatus(empty sha) error = nil, want error")
	}
	if len(client.statusCalls) != 0 {
		t.Fatalf("SetCommitStatus calls = %d, want 0 after guards", len(client.statusCalls))
	}

	client.statusErr = sentinel
	if err := postBuckbotCommitStatus(context.Background(), client, ref, "abc", "failure", "blocked"); !errors.Is(err, sentinel) {
		t.Fatalf("postBuckbotCommitStatus() error = %v, want sentinel", err)
	}
	if len(client.statusCalls) != 1 {
		t.Fatalf("SetCommitStatus calls = %d, want 1", len(client.statusCalls))
	}
	if client.statusCalls[0].status.Context != "buckbot/review" {
		t.Fatalf("status context = %q, want %q", client.statusCalls[0].status.Context, "buckbot/review")
	}
}
