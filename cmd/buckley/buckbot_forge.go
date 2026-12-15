package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"

	"m31labs.dev/buckley/pkg/forge"
	"m31labs.dev/buckley/pkg/gitwatcher"
	"m31labs.dev/buckley/pkg/oneshot/commands"
)

// resolveBuckbotForgeToken returns a forge API token from the environment.
//
// explicitTokenEnv names an environment variable to consult first (after
// trimming whitespace from the name); its trimmed value is used when
// non-empty. Otherwise the conventional token variables for kind are tried
// in order:
//
//   - GitHub: GITHUB_TOKEN, then GH_TOKEN
//   - GitLab: GITLAB_TOKEN, then GL_TOKEN
//   - Forgejo/Gitea: FORGEJO_TOKEN, then GITEA_TOKEN
//
// Unknown kinds have no fallback variables and yield "".
func resolveBuckbotForgeToken(kind forge.Kind, explicitTokenEnv string) string {
	if name := strings.TrimSpace(explicitTokenEnv); name != "" {
		if token := strings.TrimSpace(os.Getenv(name)); token != "" {
			return token
		}
	}
	var envNames []string
	switch kind {
	case forge.KindGitHub:
		envNames = []string{"GITHUB_TOKEN", "GH_TOKEN"}
	case forge.KindGitLab:
		envNames = []string{"GITLAB_TOKEN", "GL_TOKEN"}
	case forge.KindForgejo, forge.KindGitea:
		envNames = []string{"FORGEJO_TOKEN", "GITEA_TOKEN"}
	default:
		return ""
	}
	for _, name := range envNames {
		if token := strings.TrimSpace(os.Getenv(name)); token != "" {
			return token
		}
	}
	return ""
}

// newBuckbotForgeClient constructs a forge client for kind, trimming
// surrounding whitespace from the API URL and token.
func newBuckbotForgeClient(kind forge.Kind, apiURL, token string) (forge.Client, error) {
	return forge.NewClient(forge.ClientConfig{
		Kind:    kind,
		BaseURL: strings.TrimSpace(apiURL),
		Token:   strings.TrimSpace(token),
	})
}

// parseBuckbotForgePRRef parses repoOrURL into a forge kind and PR reference.
//
// Full URLs (https://github.com/owner/repo/pull/42,
// https://gitlab.com/group/repo/-/merge_requests/9,
// https://codeberg.org/owner/repo/pulls/5), SCP-style remotes
// (git@github.com:owner/repo.git), and bare host/owner/repo forms are
// recognised via forge.DetectForge and forge.ParsePRRef. A positive
// prNumber supplies the number when the URL omits it and wins when both are
// present; otherwise the number embedded in a PR/MR URL is used. Plain
// "owner/repo" strings have no host to detect, so they return
// forge.KindUnknown together with prNumber (or an embedded pull number).
func parseBuckbotForgePRRef(repoOrURL string, prNumber int) (forge.Kind, forge.PRRef, error) {
	trimmed := strings.TrimSpace(repoOrURL)
	if trimmed == "" {
		return forge.KindUnknown, forge.PRRef{}, fmt.Errorf("buckbot forge: repository or URL is required")
	}

	// Full URL with a scheme, e.g. https://github.com/owner/repo/pull/42.
	if strings.Contains(trimmed, "://") {
		kind := forge.DetectForge(trimmed)
		cleaned, extracted, err := buckbotForgeCleanPRURL(trimmed)
		if err != nil {
			return kind, forge.PRRef{}, err
		}
		effective, err := buckbotForgeEffectivePRNumber(prNumber, extracted)
		if err != nil {
			return kind, forge.PRRef{}, err
		}
		ref, err := forge.ParsePRRef(cleaned, effective)
		if err != nil {
			return kind, forge.PRRef{}, err
		}
		return kind, ref, nil
	}

	// SCP-style remote, e.g. git@github.com:owner/repo.git.
	if buckbotForgeIsSCPLikeRemote(trimmed) {
		kind := forge.DetectForge(trimmed)
		cleaned, extracted := buckbotForgeStripPRSuffixSCPLike(trimmed)
		effective, err := buckbotForgeEffectivePRNumber(prNumber, extracted)
		if err != nil {
			return kind, forge.PRRef{}, err
		}
		ref, err := forge.ParsePRRef(cleaned, effective)
		if err != nil {
			return kind, forge.PRRef{}, err
		}
		return kind, ref, nil
	}

	segments := buckbotForgePathSegments(trimmed)

	// Bare host/owner/repo form, e.g. github.com/owner/repo/pull/42. The
	// first segment is a host name (it contains a dot), unlike "owner/repo".
	if len(segments) > 0 && strings.Contains(segments[0], ".") {
		kind := forge.DetectForge(trimmed)
		repoSegments, extracted := buckbotForgeStripPRSuffix(segments)
		effective, err := buckbotForgeEffectivePRNumber(prNumber, extracted)
		if err != nil {
			return kind, forge.PRRef{}, err
		}
		ref, err := forge.ParsePRRef(strings.Join(repoSegments, "/"), effective)
		if err != nil {
			return kind, forge.PRRef{}, err
		}
		return kind, ref, nil
	}

	// Plain owner/repo form, optionally with an embedded /pull/<n> suffix.
	repoSegments, extracted := buckbotForgeStripPRSuffix(segments)
	effective, err := buckbotForgeEffectivePRNumber(prNumber, extracted)
	if err != nil {
		return forge.KindUnknown, forge.PRRef{}, err
	}
	if len(repoSegments) < 2 {
		return forge.KindUnknown, forge.PRRef{}, fmt.Errorf("buckbot forge: expected owner/repo, got %q", repoOrURL)
	}
	for i, segment := range repoSegments {
		segment = strings.TrimSpace(segment)
		if last := i == len(repoSegments)-1; last {
			segment = strings.TrimSuffix(segment, ".git")
		}
		if segment == "" || segment == "." || segment == ".." {
			return forge.KindUnknown, forge.PRRef{}, fmt.Errorf("buckbot forge: invalid repository path %q", repoOrURL)
		}
		repoSegments[i] = segment
	}
	ref := forge.PRRef{
		Owner:  strings.Join(repoSegments[:len(repoSegments)-1], "/"),
		Repo:   repoSegments[len(repoSegments)-1],
		Number: effective,
	}
	if err := ref.Validate(); err != nil {
		return forge.KindUnknown, forge.PRRef{}, err
	}
	return forge.KindUnknown, ref, nil
}

// postBuckbotForgeReview formats reviewText for posting to a forge PR/MR and
// submits it through client.
//
// The body is produced by formatBuckbotGitHubReview and prepended with the
// same buckbotFinalReviewMarker used by the GitHub-native poster. Line-scoped
// findings become forge inline comments. If any existing comment already
// contains the final marker the review is considered posted and nil is
// returned without submitting a duplicate. The review event is
// forge.ReviewRequestChanges when the parsed review has blockers, otherwise
// forge.ReviewComment.
func postBuckbotForgeReview(ctx context.Context, client forge.Client, ref forge.PRRef, headSHA, reviewText string) error {
	if client == nil {
		return fmt.Errorf("buckbot forge: client is required")
	}
	if err := ref.Validate(); err != nil {
		return err
	}
	if strings.TrimSpace(reviewText) == "" {
		return fmt.Errorf("buckbot forge: review text is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	parsed := commands.ParseReview(reviewText)
	if parsed == nil {
		parsed = &commands.ParsedReview{}
	}
	formatted := formatBuckbotGitHubReview(parsed, reviewText, headSHA)

	inlineComments := make([]forge.InlineComment, 0, len(parsed.Findings))
	markerComments := make([]map[string]any, 0, len(parsed.Findings))
	for _, finding := range parsed.Findings {
		if finding.Line <= 0 || strings.TrimSpace(finding.File) == "" {
			continue
		}
		body := formatBuckbotInlineFinding(finding)
		inlineComments = append(inlineComments, forge.InlineComment{
			Path: finding.File,
			Line: finding.Line,
			Body: body,
		})
		markerComments = append(markerComments, map[string]any{
			"path": finding.File,
			"line": finding.Line,
			"side": "RIGHT",
			"body": body,
		})
	}

	event := gitwatcher.PullRequestEvent{
		Repository: ref.FullName(),
		Number:     ref.Number,
		HeadSHA:    headSHA,
	}
	finalMarker := buckbotFinalReviewMarker(event, formatted, markerComments)
	body := finalMarker + "\n" + formatted

	existing, err := client.ListComments(ctx, ref)
	if err != nil {
		return err
	}
	for _, comment := range existing {
		if strings.Contains(comment.Body, finalMarker) {
			return nil
		}
	}

	reviewEvent := forge.ReviewComment
	if parsed.HasBlockers() {
		reviewEvent = forge.ReviewRequestChanges
	}
	submission := forge.ReviewSubmission{
		Event:     reviewEvent,
		Body:      body,
		CommitSHA: headSHA,
		Comments:  inlineComments,
	}
	_, err = client.PostReview(ctx, ref, submission)
	return err
}

// postBuckbotCommitStatus records a Buckbot commit status on the forge under
// the fixed "buckbot/review" context.
func postBuckbotCommitStatus(ctx context.Context, client forge.Client, ref forge.PRRef, sha, state, desc string) error {
	if client == nil {
		return fmt.Errorf("buckbot forge: client is required")
	}
	if err := ref.Validate(); err != nil {
		return err
	}
	if strings.TrimSpace(sha) == "" {
		return fmt.Errorf("buckbot forge: commit SHA is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return client.SetCommitStatus(ctx, ref, sha, forge.CommitStatus{
		State:       state,
		Context:     "buckbot/review",
		Description: desc,
	})
}

func buckbotForgeEffectivePRNumber(prNumber, extracted int) (int, error) {
	effective := prNumber
	if effective <= 0 {
		effective = extracted
	}
	if effective <= 0 {
		return 0, fmt.Errorf("forge: PR number must be positive, got %d", effective)
	}
	return effective, nil
}

// buckbotForgeCleanPRURL removes a trailing PR/MR path suffix (for example
// /pull/42 or /-/merge_requests/9) from an absolute URL so the remainder can
// be parsed by forge.ParsePRRef, and returns any embedded PR number.
func buckbotForgeCleanPRURL(raw string) (string, int, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", 0, fmt.Errorf("buckbot forge: parse URL %q: %w", raw, err)
	}
	segments := buckbotForgePathSegments(u.Path)
	repoSegments, extracted := buckbotForgeStripPRSuffix(segments)
	u.Path = "/" + strings.Join(repoSegments, "/")
	if len(repoSegments) == 0 {
		u.Path = ""
	}
	u.RawPath = ""
	return u.String(), extracted, nil
}

func buckbotForgeIsSCPLikeRemote(raw string) bool {
	colon := strings.Index(raw, ":")
	if colon <= 0 {
		return false
	}
	hostPart := raw[:colon]
	if strings.Contains(hostPart, "/") {
		return false
	}
	if at := strings.LastIndex(hostPart, "@"); at >= 0 {
		hostPart = hostPart[at+1:]
	}
	return strings.Contains(hostPart, ".") || strings.Contains(raw[:colon], "@")
}

func buckbotForgeStripPRSuffixSCPLike(raw string) (string, int) {
	colon := strings.Index(raw, ":")
	prefix, pathPart := raw[:colon+1], raw[colon+1:]
	repoSegments, extracted := buckbotForgeStripPRSuffix(buckbotForgePathSegments(pathPart))
	return prefix + strings.Join(repoSegments, "/"), extracted
}

func buckbotForgePathSegments(raw string) []string {
	trimmed := strings.Trim(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return nil
	}
	parts := strings.Split(trimmed, "/")
	segments := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			segments = append(segments, part)
		}
	}
	return segments
}

// buckbotForgeStripPRSuffix truncates segments at a PR/MR marker segment
// ("pull", "pulls", "merge_requests", "merge-requests") followed by a
// positive number, also dropping a GitLab "-" separator before the marker.
// It returns the repository segments and the embedded number, if any.
func buckbotForgeStripPRSuffix(segments []string) ([]string, int) {
	for i, segment := range segments {
		switch strings.ToLower(strings.TrimSpace(segment)) {
		case "pull", "pulls", "merge_requests", "merge-requests":
		default:
			continue
		}
		if i+1 >= len(segments) {
			continue
		}
		number, err := strconv.Atoi(strings.TrimSpace(segments[i+1]))
		if err != nil || number <= 0 {
			continue
		}
		end := i
		if end > 0 && segments[end-1] == "-" {
			end--
		}
		return segments[:end], number
	}
	return segments, 0
}
