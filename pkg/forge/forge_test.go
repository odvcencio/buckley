package forge

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func signHMACSHA256Hex(body []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func TestDetectForge_RemoteURLs(t *testing.T) {
	tests := []struct {
		name      string
		remoteURL string
		want      Kind
	}{
		{name: "github https", remoteURL: "https://github.com/m31labs/buckley.git", want: KindGitHub},
		{name: "github scp", remoteURL: "git@github.com:m31labs/buckley.git", want: KindGitHub},
		{name: "github api url", remoteURL: "https://api.github.com", want: KindGitHub},
		{name: "github enterprise", remoteURL: "https://github.corp.example/team/service", want: KindGitHub},
		{name: "forgejo codeberg https", remoteURL: "https://codeberg.org/m31/buckley.git", want: KindForgejo},
		{name: "forgejo codeberg scp", remoteURL: "git@codeberg.org:m31/buckley.git", want: KindForgejo},
		{name: "forgejo self hosted", remoteURL: "https://forgejo.example.org:3000/org/repo", want: KindForgejo},
		{name: "gitea cloud", remoteURL: "https://gitea.com/org/repo.git", want: KindGitea},
		{name: "gitea self hosted", remoteURL: "ssh://git@gitea.internal:2222/org/repo.git", want: KindGitea},
		{name: "gitlab cloud", remoteURL: "https://gitlab.com/group/sub/repo.git", want: KindGitLab},
		{name: "gitlab scp", remoteURL: "git@gitlab.example.net:group/repo.git", want: KindGitLab},
		{name: "unknown host", remoteURL: "https://git.example.com/org/repo.git", want: KindUnknown},
		{name: "empty url", remoteURL: "", want: KindUnknown},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := DetectForge(tc.remoteURL); got != tc.want {
				t.Fatalf("DetectForge(%q) = %q, want %q", tc.remoteURL, got, tc.want)
			}
		})
	}
}

func TestParsePRRef_RemoteURLs(t *testing.T) {
	tests := []struct {
		name      string
		remoteURL string
		number    int
		want      PRRef
		wantErr   bool
	}{
		{
			name:      "github https",
			remoteURL: "https://github.com/m31labs/buckley.git",
			number:    42,
			want:      PRRef{Owner: "m31labs", Repo: "buckley", Number: 42, Host: "github.com"},
		},
		{
			name:      "github scp",
			remoteURL: "git@github.com:m31labs/buckley.git",
			number:    7,
			want:      PRRef{Owner: "m31labs", Repo: "buckley", Number: 7, Host: "github.com"},
		},
		{
			name:      "gitlab nested subgroups",
			remoteURL: "https://gitlab.com/org/team/sub/buckley.git",
			number:    19,
			want:      PRRef{Owner: "org/team/sub", Repo: "buckley", Number: 19, Host: "gitlab.com"},
		},
		{
			name:      "forgejo ssh with port",
			remoteURL: "ssh://git@forgejo.example.org:2222/dev/tool.git",
			number:    3,
			want:      PRRef{Owner: "dev", Repo: "tool", Number: 3, Host: "forgejo.example.org:2222"},
		},
		{
			name:      "non-positive number",
			remoteURL: "https://github.com/m31labs/buckley.git",
			number:    0,
			wantErr:   true,
		},
		{
			name:      "missing repo segment",
			remoteURL: "https://github.com/m31labs",
			number:    5,
			wantErr:   true,
		},
		{
			name:      "path traversal rejected",
			remoteURL: "https://github.com/m31labs/../secret",
			number:    5,
			wantErr:   true,
		},
		{
			name:      "empty remote",
			remoteURL: "   ",
			number:    5,
			wantErr:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParsePRRef(tc.remoteURL, tc.number)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParsePRRef(%q, %d) expected error, got %+v", tc.remoteURL, tc.number, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParsePRRef(%q, %d) unexpected error: %v", tc.remoteURL, tc.number, err)
			}
			if got != tc.want {
				t.Fatalf("ParsePRRef(%q, %d) = %+v, want %+v", tc.remoteURL, tc.number, got, tc.want)
			}
		})
	}
}

func TestNewClient_Factory(t *testing.T) {
	tests := []struct {
		name     string
		cfg      ClientConfig
		wantKind Kind
		wantErr  bool
	}{
		{
			name:     "explicit github",
			cfg:      ClientConfig{Kind: KindGitHub, Token: "ghp_test"},
			wantKind: KindGitHub,
		},
		{
			name:     "explicit forgejo",
			cfg:      ClientConfig{Kind: KindForgejo, BaseURL: "https://codeberg.org", Token: "tok"},
			wantKind: KindForgejo,
		},
		{
			name:     "explicit gitea",
			cfg:      ClientConfig{Kind: KindGitea, BaseURL: "https://gitea.example.com/api/v1", Token: "tok"},
			wantKind: KindGitea,
		},
		{
			name:     "explicit gitlab",
			cfg:      ClientConfig{Kind: KindGitLab, Token: "glpat_test"},
			wantKind: KindGitLab,
		},
		{
			name:     "inferred from base URL",
			cfg:      ClientConfig{BaseURL: "https://codeberg.org", Token: "tok"},
			wantKind: KindForgejo,
		},
		{
			name:    "forgejo missing base URL",
			cfg:     ClientConfig{Kind: KindForgejo, Token: "tok"},
			wantErr: true,
		},
		{
			name:    "unknown forge kind",
			cfg:     ClientConfig{Kind: Kind("bitbucket"), BaseURL: "https://bitbucket.org"},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client, err := NewClient(tc.cfg)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("NewClient(%+v) expected error, got %T", tc.cfg, client)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewClient(%+v) unexpected error: %v", tc.cfg, err)
			}
			if client.Kind() != tc.wantKind {
				t.Fatalf("client.Kind() = %q, want %q", client.Kind(), tc.wantKind)
			}
		})
	}
}

func TestGitHubClient_Operations(t *testing.T) {
	createdAt := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	var (
		gotReviewPayload map[string]any
		gotStatusPayload map[string]any
		gotUpdateBody    map[string]any
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer gh-secret-token" {
			t.Errorf("Authorization header = %q, want Bearer gh-secret-token", got)
		}
		if got := r.Header.Get("Accept"); got != "application/vnd.github+json" {
			t.Errorf("Accept header = %q, want application/vnd.github+json", got)
		}
		if got := r.Header.Get("X-GitHub-Api-Version"); got != "2022-11-28" {
			t.Errorf("X-GitHub-Api-Version = %q, want 2022-11-28", got)
		}

		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/m31labs/buckley/pulls/12":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number":   12,
				"title":    "Add multi-forge support",
				"body":     "Implements pkg/forge",
				"state":    "open",
				"html_url": "https://github.com/m31labs/buckley/pull/12",
				"draft":    true,
				"user":     map[string]any{"login": "alice"},
				"base":     map[string]any{"ref": "main", "sha": "base111"},
				"head":     map[string]any{"ref": "feat/forge", "sha": "head222"},
			})

		case r.Method == http.MethodGet && r.URL.Path == "/repos/m31labs/buckley/issues/12/comments":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":         101,
					"body":       "Looks promising @buckbot",
					"html_url":   "https://github.com/m31labs/buckley/pull/12#issuecomment-101",
					"user":       map[string]any{"login": "bob"},
					"created_at": createdAt.Format(time.RFC3339),
					"updated_at": createdAt.Format(time.RFC3339),
				},
			})

		case r.Method == http.MethodPost && r.URL.Path == "/repos/m31labs/buckley/pulls/12/reviews":
			if err := json.NewDecoder(r.Body).Decode(&gotReviewPayload); err != nil {
				t.Errorf("decode review request: %v", err)
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 555})

		case r.Method == http.MethodPost && r.URL.Path == "/repos/m31labs/buckley/issues/12/comments":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 777})

		case r.Method == http.MethodPatch && r.URL.Path == "/repos/m31labs/buckley/issues/comments/777":
			if err := json.NewDecoder(r.Body).Decode(&gotUpdateBody); err != nil {
				t.Errorf("decode update comment: %v", err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 777})

		case r.Method == http.MethodPost && r.URL.Path == "/repos/m31labs/buckley/statuses/head222":
			if err := json.NewDecoder(r.Body).Decode(&gotStatusPayload); err != nil {
				t.Errorf("decode status request: %v", err)
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "success"})

		case r.Method == http.MethodGet && r.URL.Path == "/repos/m31labs/buckley/pulls/999":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))

		default:
			t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := NewGitHubClient(ClientConfig{
		BaseURL: srv.URL,
		Token:   "gh-secret-token",
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewGitHubClient: %v", err)
	}

	ctx := context.Background()
	ref := PRRef{Owner: "m31labs", Repo: "buckley", Number: 12}

	pr, err := client.GetPR(ctx, ref)
	if err != nil {
		t.Fatalf("GetPR: %v", err)
	}
	if pr.Title != "Add multi-forge support" || pr.Author != "alice" || pr.BaseSHA != "base111" || pr.HeadSHA != "head222" || !pr.Draft {
		t.Fatalf("GetPR returned unexpected PR: %+v", pr)
	}

	comments, err := client.ListComments(ctx, ref)
	if err != nil {
		t.Fatalf("ListComments: %v", err)
	}
	if len(comments) != 1 || comments[0].ID != "101" || comments[0].Author != "bob" {
		t.Fatalf("ListComments returned unexpected comments: %+v", comments)
	}

	reviewID, err := client.PostReview(ctx, ref, ReviewSubmission{
		Event:     ReviewRequestChanges,
		Body:      "Found one issue",
		CommitSHA: "head222",
		Comments: []InlineComment{
			{Path: "pkg/forge/github.go", Line: 42, Body: "Check error wrap"},
		},
	})
	if err != nil {
		t.Fatalf("PostReview: %v", err)
	}
	if reviewID != "555" {
		t.Fatalf("PostReview ID = %q, want 555", reviewID)
	}
	if gotReviewPayload["event"] != ReviewRequestChanges || gotReviewPayload["commit_id"] != "head222" {
		t.Fatalf("unexpected review payload: %+v", gotReviewPayload)
	}
	rawComments, ok := gotReviewPayload["comments"].([]any)
	if !ok || len(rawComments) != 1 {
		t.Fatalf("expected 1 inline comment in review payload, got %+v", gotReviewPayload["comments"])
	}

	commentID, err := client.PostComment(ctx, ref, "Initial summary")
	if err != nil {
		t.Fatalf("PostComment: %v", err)
	}
	if commentID != "777" {
		t.Fatalf("PostComment ID = %q, want 777", commentID)
	}

	if err := client.UpdateComment(ctx, ref, "777", "Updated summary"); err != nil {
		t.Fatalf("UpdateComment: %v", err)
	}
	if gotUpdateBody["body"] != "Updated summary" {
		t.Fatalf("UpdateComment body = %+v, want Updated summary", gotUpdateBody)
	}

	if err := client.SetCommitStatus(ctx, ref, "head222", CommitStatus{
		State:       CommitStateSuccess,
		Context:     "buckley/review",
		Description: "All checks passed",
		TargetURL:   "https://ci.example/runs/1",
	}); err != nil {
		t.Fatalf("SetCommitStatus: %v", err)
	}
	if gotStatusPayload["state"] != "success" || gotStatusPayload["context"] != "buckley/review" {
		t.Fatalf("unexpected status payload: %+v", gotStatusPayload)
	}

	_, err = client.GetPR(ctx, PRRef{Owner: "m31labs", Repo: "buckley", Number: 999})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 APIError, got %v", err)
	}
}

func TestForgejoClient_Operations(t *testing.T) {
	for _, kind := range []Kind{KindForgejo, KindGitea} {
		t.Run(string(kind), func(t *testing.T) {
			var (
				gotReviewPayload map[string]any
				gotStatusPayload map[string]any
				gotUpdateBody    map[string]any
			)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("Authorization"); got != "token fj-secret" {
					t.Errorf("Authorization = %q, want token fj-secret", got)
				}
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/team/app/pulls/5":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"number":   5,
						"title":    "Fix cache race",
						"body":     "Adds mutex",
						"state":    "open",
						"html_url": "https://codeberg.org/team/app/pulls/5",
						"draft":    false,
						"user":     map[string]any{"username": "carol"},
						"base":     map[string]any{"ref": "main", "sha": "b001"},
						"head":     map[string]any{"ref": "fix/race", "sha": "h002"},
					})

				case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/team/app/issues/5/comments":
					_ = json.NewEncoder(w).Encode([]map[string]any{
						{"id": 21, "body": "ping @buckbot", "user": map[string]any{"login": "dave"}},
					})

				case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/team/app/pulls/5/reviews":
					if err := json.NewDecoder(r.Body).Decode(&gotReviewPayload); err != nil {
						t.Errorf("decode review: %v", err)
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"id": 88})

				case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/team/app/issues/5/comments":
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(map[string]any{"id": 99})

				case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/repos/team/app/issues/comments/99":
					if err := json.NewDecoder(r.Body).Decode(&gotUpdateBody); err != nil {
						t.Errorf("decode update: %v", err)
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"id": 99})

				case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/team/app/statuses/h002":
					if err := json.NewDecoder(r.Body).Decode(&gotStatusPayload); err != nil {
						t.Errorf("decode status: %v", err)
					}
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(map[string]any{"status": "pending"})

				case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/team/app/statuses/badsha":
					w.WriteHeader(http.StatusUnprocessableEntity)
					_, _ = w.Write([]byte(`{"message":"invalid sha"}`))

				default:
					t.Errorf("unexpected Forgejo/Gitea request: %s %s", r.Method, r.URL.String())
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			// Pass /api/v1 suffix to ensure deduplication works cleanly.
			client, err := NewForgejoClient(ClientConfig{
				Kind:    kind,
				BaseURL: srv.URL + "/api/v1",
				Token:   "fj-secret",
			})
			if err != nil {
				t.Fatalf("NewForgejoClient: %v", err)
			}
			if client.Kind() != kind {
				t.Fatalf("Kind() = %q, want %q", client.Kind(), kind)
			}

			ctx := context.Background()
			ref := PRRef{Owner: "team", Repo: "app", Number: 5}

			pr, err := client.GetPR(ctx, ref)
			if err != nil {
				t.Fatalf("GetPR: %v", err)
			}
			if pr.Author != "carol" || pr.HeadSHA != "h002" || pr.BaseBranch != "main" {
				t.Fatalf("unexpected PR: %+v", pr)
			}

			comments, err := client.ListComments(ctx, ref)
			if err != nil {
				t.Fatalf("ListComments: %v", err)
			}
			if len(comments) != 1 || comments[0].ID != "21" || comments[0].Author != "dave" {
				t.Fatalf("unexpected comments: %+v", comments)
			}

			reviewID, err := client.PostReview(ctx, ref, ReviewSubmission{
				Event:     ReviewApprove,
				Body:      "LGTM",
				CommitSHA: "h002",
				Comments: []InlineComment{
					{Path: "cache.go", Line: 18, Body: "Nice lock ordering"},
				},
			})
			if err != nil {
				t.Fatalf("PostReview: %v", err)
			}
			if reviewID != "88" {
				t.Fatalf("reviewID = %q, want 88", reviewID)
			}
			if gotReviewPayload["event"] != "APPROVED" {
				t.Fatalf("forgejo review event = %v, want APPROVED", gotReviewPayload["event"])
			}
			inlineComments := gotReviewPayload["comments"].([]any)
			firstInline := inlineComments[0].(map[string]any)
			if firstInline["new_position"] != float64(18) || firstInline["path"] != "cache.go" {
				t.Fatalf("unexpected inline comment payload: %+v", firstInline)
			}

			commentID, err := client.PostComment(ctx, ref, "Review started")
			if err != nil {
				t.Fatalf("PostComment: %v", err)
			}
			if commentID != "99" {
				t.Fatalf("commentID = %q, want 99", commentID)
			}

			if err := client.UpdateComment(ctx, ref, "99", "Review complete"); err != nil {
				t.Fatalf("UpdateComment: %v", err)
			}
			if gotUpdateBody["body"] != "Review complete" {
				t.Fatalf("unexpected update body: %+v", gotUpdateBody)
			}

			if err := client.SetCommitStatus(ctx, ref, "h002", CommitStatus{
				State:       CommitStatePending,
				Context:     "buckley/review",
				Description: "Reviewing",
			}); err != nil {
				t.Fatalf("SetCommitStatus: %v", err)
			}
			if gotStatusPayload["state"] != "pending" {
				t.Fatalf("unexpected status payload: %+v", gotStatusPayload)
			}

			err = client.SetCommitStatus(ctx, ref, "badsha", CommitStatus{State: CommitStateFailure})
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnprocessableEntity {
				t.Fatalf("expected 422 APIError, got %v", err)
			}
		})
	}
}

func TestGitLabClient_Operations(t *testing.T) {
	var (
		gotDiscussions []map[string]any
		gotApproved    bool
		gotStatusState string
		gotUpdatedBody string
	)

	const escapedProject = "org%2Fsub%2Fbuckley"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("PRIVATE-TOKEN"); got != "gl-secret" {
			t.Errorf("PRIVATE-TOKEN = %q, want gl-secret", got)
		}
		escapedPath := r.URL.EscapedPath()
		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.Method == http.MethodGet && escapedPath == "/api/v4/projects/"+escapedProject+"/merge_requests/9":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"iid":              9,
				"title":            "Harden webhook checks",
				"description":      "Adds constant-time checks",
				"state":            "opened",
				"web_url":          "https://gitlab.example.com/org/sub/buckley/-/merge_requests/9",
				"work_in_progress": true,
				"author":           map[string]any{"username": "eve"},
				"target_branch":    "main",
				"source_branch":    "feat/webhooks",
				"sha":              "head999",
				"diff_refs": map[string]any{
					"base_sha":  "base111",
					"start_sha": "start222",
					"head_sha":  "head999",
				},
			})

		case r.Method == http.MethodGet && escapedPath == "/api/v4/projects/"+escapedProject+"/merge_requests/9/notes":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 1, "body": "added 2 commits", "system": true, "author": map[string]any{"username": "eve"}},
				{
					"id":     2,
					"body":   "@buckbot explain this diff",
					"system": false,
					"author": map[string]any{"username": "frank"},
					"position": map[string]any{
						"new_path": "webhook.go",
						"new_line": 30,
					},
				},
			})

		case r.Method == http.MethodPost && escapedPath == "/api/v4/projects/"+escapedProject+"/merge_requests/9/discussions":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode discussion: %v", err)
			}
			gotDiscussions = append(gotDiscussions, body)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "disc-abc"})

		case r.Method == http.MethodPost && escapedPath == "/api/v4/projects/"+escapedProject+"/merge_requests/9/notes":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 404})

		case r.Method == http.MethodPut && escapedPath == "/api/v4/projects/"+escapedProject+"/merge_requests/9/notes/404":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode put note: %v", err)
			}
			gotUpdatedBody = body["body"]
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 404})

		case r.Method == http.MethodPost && escapedPath == "/api/v4/projects/"+escapedProject+"/merge_requests/9/approve":
			gotApproved = true
			_ = json.NewEncoder(w).Encode(map[string]any{"approved": true})

		case r.Method == http.MethodPost && escapedPath == "/api/v4/projects/"+escapedProject+"/statuses/head999":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode status: %v", err)
			}
			gotStatusState = body["state"]
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": gotStatusState})

		case r.Method == http.MethodGet && escapedPath == "/api/v4/projects/"+escapedProject+"/merge_requests/403":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"403 Forbidden"}`))

		default:
			t.Errorf("unexpected GitLab request: %s %s (escaped: %s)", r.Method, r.URL.String(), escapedPath)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := NewGitLabClient(ClientConfig{
		BaseURL: srv.URL + "/api/v4",
		Token:   "gl-secret",
	})
	if err != nil {
		t.Fatalf("NewGitLabClient: %v", err)
	}

	ctx := context.Background()
	ref := PRRef{Owner: "org/sub", Repo: "buckley", Number: 9}

	pr, err := client.GetPR(ctx, ref)
	if err != nil {
		t.Fatalf("GetPR: %v", err)
	}
	if pr.Title != "Harden webhook checks" || pr.Author != "eve" || pr.BaseSHA != "base111" || pr.HeadSHA != "head999" || !pr.Draft {
		t.Fatalf("unexpected GitLab MR: %+v", pr)
	}

	comments, err := client.ListComments(ctx, ref)
	if err != nil {
		t.Fatalf("ListComments: %v", err)
	}
	if len(comments) != 1 || comments[0].ID != "2" || comments[0].Path != "webhook.go" || comments[0].Line != 30 {
		t.Fatalf("ListComments expected 1 non-system note with position, got %+v", comments)
	}

	reviewID, err := client.PostReview(ctx, ref, ReviewSubmission{
		Event:     ReviewApprove,
		Body:      "Approved after checks",
		CommitSHA: "head999",
		Comments: []InlineComment{
			{Path: "webhook.go", Line: 55, Body: "Great constant-time compare"},
		},
	})
	if err != nil {
		t.Fatalf("PostReview: %v", err)
	}
	if reviewID != "404" {
		t.Fatalf("PostReview returned %q, want 404", reviewID)
	}
	if !gotApproved {
		t.Fatal("expected GitLab /approve endpoint to be called")
	}
	if len(gotDiscussions) != 1 {
		t.Fatalf("expected 1 GitLab discussion, got %d", len(gotDiscussions))
	}
	pos := gotDiscussions[0]["position"].(map[string]any)
	if pos["base_sha"] != "base111" || pos["start_sha"] != "start222" || pos["head_sha"] != "head999" || pos["new_line"] != float64(55) {
		t.Fatalf("unexpected GitLab discussion position: %+v", pos)
	}

	if err := client.UpdateComment(ctx, ref, "404", "Edited note"); err != nil {
		t.Fatalf("UpdateComment: %v", err)
	}
	if gotUpdatedBody != "Edited note" {
		t.Fatalf("UpdateComment body = %q, want Edited note", gotUpdatedBody)
	}

	if err := client.SetCommitStatus(ctx, ref, "head999", CommitStatus{
		State:       CommitStateFailure,
		Context:     "buckley/review",
		Description: "Blocking finding",
	}); err != nil {
		t.Fatalf("SetCommitStatus: %v", err)
	}
	if gotStatusState != "failed" {
		t.Fatalf("GitLab status state = %q, want failed", gotStatusState)
	}

	_, err = client.GetPR(ctx, PRRef{Owner: "org/sub", Repo: "buckley", Number: 403})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 APIError, got %v", err)
	}
}

func TestVerifyWebhookSignature_AllForges(t *testing.T) {
	body := []byte(`{"action":"opened","number":1}`)
	tampered := []byte(`{"action":"opened","number":2}`)
	const secret = "top-secret-key"

	validGH := http.Header{"X-Hub-Signature-256": []string{"sha256=" + signHMACSHA256Hex(body, secret)}}
	validFJ := http.Header{"X-Forgejo-Signature": []string{signHMACSHA256Hex(body, secret)}}
	validGT := http.Header{"X-Gitea-Signature": []string{signHMACSHA256Hex(body, secret)}}
	validGL := http.Header{"X-Gitlab-Token": []string{secret}}

	tests := []struct {
		name    string
		kind    Kind
		headers http.Header
		body    []byte
		secret  string
		wantErr bool
	}{
		{name: "github valid", kind: KindGitHub, headers: validGH, body: body, secret: secret},
		{name: "github wrong secret", kind: KindGitHub, headers: validGH, body: body, secret: "wrong", wantErr: true},
		{name: "github tampered body", kind: KindGitHub, headers: validGH, body: tampered, secret: secret, wantErr: true},
		{name: "github missing header", kind: KindGitHub, headers: http.Header{}, body: body, secret: secret, wantErr: true},
		{name: "github missing sha256 prefix", kind: KindGitHub, headers: http.Header{"X-Hub-Signature-256": []string{signHMACSHA256Hex(body, secret)}}, body: body, secret: secret, wantErr: true},
		{name: "github empty secret fails closed", kind: KindGitHub, headers: validGH, body: body, secret: "", wantErr: true},

		{name: "forgejo valid", kind: KindForgejo, headers: validFJ, body: body, secret: secret},
		{name: "forgejo accepts gitea fallback header", kind: KindForgejo, headers: validGT, body: body, secret: secret},
		{name: "forgejo wrong secret", kind: KindForgejo, headers: validFJ, body: body, secret: "other", wantErr: true},
		{name: "forgejo tampered body", kind: KindForgejo, headers: validFJ, body: tampered, secret: secret, wantErr: true},
		{name: "forgejo missing header", kind: KindForgejo, headers: http.Header{}, body: body, secret: secret, wantErr: true},
		{name: "forgejo empty secret fails closed", kind: KindForgejo, headers: validFJ, body: body, secret: "   ", wantErr: true},

		{name: "gitea valid", kind: KindGitea, headers: validGT, body: body, secret: secret},
		{name: "gitea tampered body", kind: KindGitea, headers: validGT, body: tampered, secret: secret, wantErr: true},

		{name: "gitlab valid token", kind: KindGitLab, headers: validGL, body: body, secret: secret},
		{name: "gitlab wrong token", kind: KindGitLab, headers: http.Header{"X-Gitlab-Token": []string{"wrong"}}, body: body, secret: secret, wantErr: true},
		{name: "gitlab missing header", kind: KindGitLab, headers: http.Header{}, body: body, secret: secret, wantErr: true},
		{name: "gitlab empty secret fails closed", kind: KindGitLab, headers: validGL, body: body, secret: "", wantErr: true},

		{name: "unknown forge fails closed", kind: Kind("unknown"), headers: validGH, body: body, secret: secret, wantErr: true},
		{name: "nil headers fails closed", kind: KindGitHub, headers: nil, body: body, secret: secret, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := VerifyWebhookSignature(tc.kind, tc.headers, tc.body, tc.secret)
			if tc.wantErr && err == nil {
				t.Fatalf("VerifyWebhookSignature(%q) expected error, got nil", tc.kind)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("VerifyWebhookSignature(%q) unexpected error: %v", tc.kind, err)
			}
		})
	}
}

func TestParseWebhookEvent_AllForges(t *testing.T) {
	tests := []struct {
		name            string
		kind            Kind
		headers         http.Header
		body            string
		want            *WebhookEvent
		wantUnsupported bool
		wantErr         bool
	}{
		{
			name:    "github pr opened",
			kind:    KindGitHub,
			headers: http.Header{"X-GitHub-Event": []string{"pull_request"}},
			body: `{
				"action":"opened",
				"number":42,
				"repository":{"full_name":"m31labs/buckley","html_url":"https://github.com/m31labs/buckley"},
				"pull_request":{"number":42,"head":{"sha":"abc123"},"base":{"sha":"def456"}}
			}`,
			want: &WebhookEvent{
				Kind:      KindGitHub,
				EventType: EventPROpened,
				Ref:       PRRef{Owner: "m31labs", Repo: "buckley", Number: 42, Host: "github.com"},
				HeadSHA:   "abc123",
				BaseSHA:   "def456",
				RawEvent:  "pull_request",
			},
		},
		{
			name:    "github pr synchronize",
			kind:    KindGitHub,
			headers: http.Header{"X-GitHub-Event": []string{"pull_request"}},
			body: `{
				"action":"synchronize",
				"number":42,
				"repository":{"full_name":"m31labs/buckley","html_url":"https://github.com/m31labs/buckley"},
				"pull_request":{"number":42,"head":{"sha":"newsha"},"base":{"sha":"basesha"}}
			}`,
			want: &WebhookEvent{
				Kind:      KindGitHub,
				EventType: EventPRSync,
				Ref:       PRRef{Owner: "m31labs", Repo: "buckley", Number: 42, Host: "github.com"},
				HeadSHA:   "newsha",
				BaseSHA:   "basesha",
				RawEvent:  "pull_request",
			},
		},
		{
			name:    "github pr comment with buckbot mention",
			kind:    KindGitHub,
			headers: http.Header{"X-GitHub-Event": []string{"issue_comment"}},
			body: `{
				"action":"created",
				"repository":{"full_name":"m31labs/buckley","html_url":"https://github.com/m31labs/buckley"},
				"issue":{"number":42,"pull_request":{"url":"https://api.github.com/repos/m31labs/buckley/pulls/42"}},
				"comment":{"id":9001,"body":"Hey @Buckbot, why did this fail? cc @alice (not email@example.com)","user":{"login":"reviewer1"}}
			}`,
			want: &WebhookEvent{
				Kind:          KindGitHub,
				EventType:     EventCommentCreated,
				Ref:           PRRef{Owner: "m31labs", Repo: "buckley", Number: 42, Host: "github.com"},
				CommentID:     "9001",
				CommentAuthor: "reviewer1",
				CommentBody:   "Hey @Buckbot, why did this fail? cc @alice (not email@example.com)",
				Mentions:      []string{"@buckbot", "@alice"},
				RawEvent:      "issue_comment",
			},
		},
		{
			name:    "github plain issue comment ignored",
			kind:    KindGitHub,
			headers: http.Header{"X-GitHub-Event": []string{"issue_comment"}},
			body: `{
				"action":"created",
				"repository":{"full_name":"m31labs/buckley"},
				"issue":{"number":10},
				"comment":{"id":5,"body":"@buckbot hi","user":{"login":"user1"}}
			}`,
			wantUnsupported: true,
		},
		{
			name:    "forgejo pr synchronized",
			kind:    KindForgejo,
			headers: http.Header{"X-Forgejo-Event": []string{"pull_request"}},
			body: `{
				"action":"synchronized",
				"number":8,
				"repository":{"full_name":"team/repo","html_url":"https://codeberg.org/team/repo"},
				"pull_request":{"number":8,"head":{"sha":"fjhead"},"base":{"sha":"fjbase"}}
			}`,
			want: &WebhookEvent{
				Kind:      KindForgejo,
				EventType: EventPRSync,
				Ref:       PRRef{Owner: "team", Repo: "repo", Number: 8, Host: "codeberg.org"},
				HeadSHA:   "fjhead",
				BaseSHA:   "fjbase",
				RawEvent:  "pull_request",
			},
		},
		{
			name:    "gitea pr reopened",
			kind:    KindGitea,
			headers: http.Header{"X-Gitea-Event": []string{"pull_request"}},
			body: `{
				"action":"reopened",
				"number":11,
				"repository":{"full_name":"team/repo","html_url":"https://gitea.example/team/repo"},
				"pull_request":{"number":11,"head":{"sha":"gt1"},"base":{"sha":"gt0"}}
			}`,
			want: &WebhookEvent{
				Kind:      KindGitea,
				EventType: EventPRReopened,
				Ref:       PRRef{Owner: "team", Repo: "repo", Number: 11, Host: "gitea.example"},
				HeadSHA:   "gt1",
				BaseSHA:   "gt0",
				RawEvent:  "pull_request",
			},
		},
		{
			name:    "forgejo pr comment via is_pull flag",
			kind:    KindForgejo,
			headers: http.Header{"X-Forgejo-Event": []string{"issue_comment"}},
			body: `{
				"action":"created",
				"is_pull":true,
				"repository":{"full_name":"team/repo","html_url":"https://codeberg.org/team/repo"},
				"issue":{"number":8},
				"comment":{"id":77,"body":"@buckbot re-review please","user":{"username":"dev1"}}
			}`,
			want: &WebhookEvent{
				Kind:          KindForgejo,
				EventType:     EventCommentCreated,
				Ref:           PRRef{Owner: "team", Repo: "repo", Number: 8, Host: "codeberg.org"},
				CommentID:     "77",
				CommentAuthor: "dev1",
				CommentBody:   "@buckbot re-review please",
				Mentions:      []string{"@buckbot"},
				RawEvent:      "issue_comment",
			},
		},
		{
			name:    "gitlab mr open",
			kind:    KindGitLab,
			headers: http.Header{"X-Gitlab-Event": []string{"Merge Request Hook"}},
			body: `{
				"object_kind":"merge_request",
				"project":{"path_with_namespace":"org/sub/buckley","web_url":"https://gitlab.com/org/sub/buckley"},
				"object_attributes":{
					"iid":15,
					"action":"open",
					"last_commit":{"id":"glhead"},
					"diff_refs":{"base_sha":"glbase","head_sha":"glhead"}
				}
			}`,
			want: &WebhookEvent{
				Kind:      KindGitLab,
				EventType: EventPROpened,
				Ref:       PRRef{Owner: "org/sub", Repo: "buckley", Number: 15, Host: "gitlab.com"},
				HeadSHA:   "glhead",
				BaseSHA:   "glbase",
				RawEvent:  "Merge Request Hook",
			},
		},
		{
			name:    "gitlab mr update and reopen",
			kind:    KindGitLab,
			headers: http.Header{"X-Gitlab-Event": []string{"Merge Request Hook"}},
			body: `{
				"object_kind":"merge_request",
				"project":{"path_with_namespace":"org/buckley","web_url":"https://gitlab.com/org/buckley"},
				"object_attributes":{"iid":16,"action":"reopen","last_commit":{"id":"glreopen"}}
			}`,
			want: &WebhookEvent{
				Kind:      KindGitLab,
				EventType: EventPRReopened,
				Ref:       PRRef{Owner: "org", Repo: "buckley", Number: 16, Host: "gitlab.com"},
				HeadSHA:   "glreopen",
				RawEvent:  "Merge Request Hook",
			},
		},
		{
			name:    "gitlab mr note with buckbot mention",
			kind:    KindGitLab,
			headers: http.Header{"X-Gitlab-Event": []string{"Note Hook"}},
			body: `{
				"object_kind":"note",
				"user":{"username":"gl-reviewer"},
				"project":{"path_with_namespace":"org/sub/buckley","web_url":"https://gitlab.com/org/sub/buckley"},
				"object_attributes":{"id":333,"noteable_type":"MergeRequest","note":"@buckbot can you check concurrency?"},
				"merge_request":{"iid":15,"last_commit":{"id":"glhead"}}
			}`,
			want: &WebhookEvent{
				Kind:          KindGitLab,
				EventType:     EventCommentCreated,
				Ref:           PRRef{Owner: "org/sub", Repo: "buckley", Number: 15, Host: "gitlab.com"},
				HeadSHA:       "glhead",
				CommentID:     "333",
				CommentAuthor: "gl-reviewer",
				CommentBody:   "@buckbot can you check concurrency?",
				Mentions:      []string{"@buckbot"},
				RawEvent:      "Note Hook",
			},
		},
		{
			name:    "gitlab issue note ignored",
			kind:    KindGitLab,
			headers: http.Header{"X-Gitlab-Event": []string{"Note Hook"}},
			body: `{
				"object_kind":"note",
				"user":{"username":"u1"},
				"project":{"path_with_namespace":"org/buckley"},
				"object_attributes":{"id":1,"noteable_type":"Issue","note":"@buckbot"}
			}`,
			wantUnsupported: true,
		},
		{
			name:    "malformed json rejected",
			kind:    KindGitHub,
			headers: http.Header{"X-GitHub-Event": []string{"pull_request"}},
			body:    `{invalid`,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseWebhookEvent(tc.kind, tc.headers, []byte(tc.body))
			if tc.wantUnsupported {
				if !errors.Is(err, ErrUnsupportedEvent) {
					t.Fatalf("expected ErrUnsupportedEvent, got err=%v event=%+v", err, got)
				}
				return
			}
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got event=%+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseWebhookEvent unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ParseWebhookEvent mismatch:\n got: %+v\nwant: %+v", got, tc.want)
			}
		})
	}
}

func TestExtractMentions_EdgeCases(t *testing.T) {
	tests := []struct {
		name string
		body string
		want []string
	}{
		{
			name: "deduplicates case-insensitively",
			body: "@BuckBot please check this, thanks @buckbot and @Alice-Dev!",
			want: []string{"@buckbot", "@alice-dev"},
		},
		{
			name: "ignores emails and code spans",
			body: "Contact dev@example.com or run `@fakebot`:\n```\n@in-code-block\n```\nReal ping: (@buckbot)",
			want: []string{"@buckbot"},
		},
		{
			name: "no mentions",
			body: "Plain comment with no handles or only foo+bar@example.org",
			want: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ExtractMentions(tc.body)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ExtractMentions(%q) = %#v, want %#v", tc.body, got, tc.want)
			}
		})
	}
}

func TestAPITransport_BoundedResponseBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(strings.Repeat("a", 256)))
	}))
	defer srv.Close()

	tr, err := newAPITransport(KindGitHub, srv.URL, ClientConfig{}, nil)
	if err != nil {
		t.Fatalf("newAPITransport: %v", err)
	}
	tr.maxBodyBytes = 64

	err = tr.doJSON(context.Background(), http.MethodGet, "/oversized", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "exceeded 64 bytes") {
		t.Fatalf("expected oversized body error, got %v", err)
	}
}
