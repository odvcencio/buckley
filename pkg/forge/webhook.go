package forge

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// ErrUnsupportedEvent indicates a valid webhook payload that is outside the
// normalized PR/MR lifecycle and comment event set.
var ErrUnsupportedEvent = errors.New("forge: unsupported webhook event")

// VerifyWebhookSignature validates a forge webhook signature or shared token
// using constant-time comparison. It fails closed on empty secrets, missing
// headers, unknown forge kinds, or invalid signatures.
func VerifyWebhookSignature(kind Kind, headers http.Header, body []byte, secret string) error {
	normalized := normalizeKind(kind)
	if normalized == KindUnknown {
		return fmt.Errorf("forge: unsupported forge kind %q", kind)
	}
	if strings.TrimSpace(secret) == "" {
		return fmt.Errorf("forge %s: webhook secret is required", normalized)
	}
	if headers == nil {
		return fmt.Errorf("forge %s: webhook headers are required", normalized)
	}

	switch normalized {
	case KindGitHub:
		sig := headerValue(headers, "X-Hub-Signature-256")
		const prefix = "sha256="
		if !strings.HasPrefix(sig, prefix) {
			return errors.New("forge github: missing or malformed X-Hub-Signature-256 header")
		}
		if !verifyHexHMACSHA256(sig[len(prefix):], body, secret) {
			return errors.New("forge github: invalid webhook signature")
		}
		return nil

	case KindForgejo:
		sig := firstNonEmpty(headerValue(headers, "X-Forgejo-Signature"), headerValue(headers, "X-Gitea-Signature"))
		if sig == "" {
			return errors.New("forge forgejo: missing X-Forgejo-Signature header")
		}
		if !verifyHexHMACSHA256(sig, body, secret) {
			return errors.New("forge forgejo: invalid webhook signature")
		}
		return nil

	case KindGitea:
		sig := firstNonEmpty(headerValue(headers, "X-Gitea-Signature"), headerValue(headers, "X-Forgejo-Signature"))
		if sig == "" {
			return errors.New("forge gitea: missing X-Gitea-Signature header")
		}
		if !verifyHexHMACSHA256(sig, body, secret) {
			return errors.New("forge gitea: invalid webhook signature")
		}
		return nil

	case KindGitLab:
		token := rawHeaderValue(headers, "X-Gitlab-Token")
		if token == "" {
			return errors.New("forge gitlab: missing X-Gitlab-Token header")
		}
		if subtle.ConstantTimeCompare([]byte(token), []byte(secret)) != 1 {
			return errors.New("forge gitlab: invalid X-Gitlab-Token")
		}
		return nil

	default:
		return fmt.Errorf("forge: unsupported forge kind %q", kind)
	}
}

func verifyHexHMACSHA256(hexSig string, body []byte, secret string) bool {
	if hexSig == "" {
		return false
	}
	got, err := hex.DecodeString(hexSig)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expected := mac.Sum(nil)
	return hmac.Equal(expected, got)
}

// ParseWebhookEvent normalizes PR open/sync/reopen and PR/MR comment webhooks
// across GitHub, Forgejo/Gitea, and GitLab.
func ParseWebhookEvent(kind Kind, headers http.Header, body []byte) (*WebhookEvent, error) {
	normalized := normalizeKind(kind)
	if normalized == KindUnknown {
		return nil, fmt.Errorf("forge: unsupported forge kind %q", kind)
	}
	if len(body) == 0 {
		return nil, fmt.Errorf("forge %s: empty webhook body", normalized)
	}

	switch normalized {
	case KindGitHub:
		return parseGitHubLikeWebhook(KindGitHub, headerValue(headers, "X-GitHub-Event"), body)
	case KindForgejo:
		rawEvent := firstNonEmpty(
			headerValue(headers, "X-Forgejo-Event"),
			headerValue(headers, "X-Gitea-Event"),
			headerValue(headers, "X-GitHub-Event"),
		)
		return parseGitHubLikeWebhook(KindForgejo, rawEvent, body)
	case KindGitea:
		rawEvent := firstNonEmpty(
			headerValue(headers, "X-Gitea-Event"),
			headerValue(headers, "X-Forgejo-Event"),
			headerValue(headers, "X-GitHub-Event"),
		)
		return parseGitHubLikeWebhook(KindGitea, rawEvent, body)
	case KindGitLab:
		return parseGitLabWebhook(headerValue(headers, "X-Gitlab-Event"), body)
	default:
		return nil, fmt.Errorf("forge: unsupported forge kind %q", kind)
	}
}

type webhookRepo struct {
	FullName string `json:"full_name"`
	Name     string `json:"name"`
	HTMLURL  string `json:"html_url"`
	Owner    struct {
		Login    string `json:"login"`
		Username string `json:"username"`
	} `json:"owner"`
}

func (r webhookRepo) toPRRef(number int) (PRRef, error) {
	var owner, repo string
	if strings.TrimSpace(r.FullName) != "" {
		var err error
		owner, repo, err = splitOwnerRepo(r.FullName)
		if err != nil {
			return PRRef{}, err
		}
	} else {
		owner = firstNonEmpty(r.Owner.Login, r.Owner.Username)
		repo = strings.TrimSpace(r.Name)
	}
	ref := PRRef{
		Owner:  owner,
		Repo:   repo,
		Number: number,
		Host:   hostFromURL(r.HTMLURL),
	}
	if err := ref.Validate(); err != nil {
		return PRRef{}, err
	}
	return ref, nil
}

type githubLikeWebhookPayload struct {
	Action      string      `json:"action"`
	Number      int         `json:"number"`
	IsPull      bool        `json:"is_pull"`
	Repository  webhookRepo `json:"repository"`
	PullRequest *struct {
		Number int `json:"number"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			SHA string `json:"sha"`
		} `json:"base"`
	} `json:"pull_request"`
	Issue *struct {
		Number      int             `json:"number"`
		PullRequest json.RawMessage `json:"pull_request"`
	} `json:"issue"`
	Comment *struct {
		ID   int64  `json:"id"`
		Body string `json:"body"`
		User struct {
			Login    string `json:"login"`
			Username string `json:"username"`
		} `json:"user"`
	} `json:"comment"`
}

func parseGitHubLikeWebhook(kind Kind, rawEvent string, body []byte) (*WebhookEvent, error) {
	if rawEvent == "" {
		return nil, fmt.Errorf("forge %s: missing webhook event header", kind)
	}
	var payload githubLikeWebhookPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("forge %s: decode %s webhook: %w", kind, rawEvent, err)
	}

	switch rawEvent {
	case "pull_request":
		eventType, ok := mapGitHubLikePRAction(payload.Action)
		if !ok {
			return nil, fmt.Errorf("%w: %s pull_request action %q", ErrUnsupportedEvent, kind, payload.Action)
		}
		num := payload.Number
		var headSHA, baseSHA string
		if payload.PullRequest != nil {
			if num == 0 {
				num = payload.PullRequest.Number
			}
			headSHA = payload.PullRequest.Head.SHA
			baseSHA = payload.PullRequest.Base.SHA
		}
		ref, err := payload.Repository.toPRRef(num)
		if err != nil {
			return nil, fmt.Errorf("forge %s: pull_request ref: %w", kind, err)
		}
		return &WebhookEvent{
			Kind:      kind,
			EventType: eventType,
			Ref:       ref,
			HeadSHA:   headSHA,
			BaseSHA:   baseSHA,
			RawEvent:  rawEvent,
		}, nil

	case "issue_comment", "pull_request_comment":
		if strings.ToLower(strings.TrimSpace(payload.Action)) != "created" {
			return nil, fmt.Errorf("%w: %s %s action %q", ErrUnsupportedEvent, kind, rawEvent, payload.Action)
		}
		if payload.Issue == nil || payload.Comment == nil {
			return nil, fmt.Errorf("forge %s: %s payload missing issue or comment", kind, rawEvent)
		}
		isPR := rawEvent == "pull_request_comment" || payload.IsPull || isNonNullJSON(payload.Issue.PullRequest)
		if !isPR {
			return nil, fmt.Errorf("%w: %s issue_comment is not on a pull request", ErrUnsupportedEvent, kind)
		}
		ref, err := payload.Repository.toPRRef(payload.Issue.Number)
		if err != nil {
			return nil, fmt.Errorf("forge %s: %s ref: %w", kind, rawEvent, err)
		}
		return &WebhookEvent{
			Kind:          kind,
			EventType:     EventCommentCreated,
			Ref:           ref,
			CommentID:     strconv.FormatInt(payload.Comment.ID, 10),
			CommentAuthor: firstNonEmpty(payload.Comment.User.Login, payload.Comment.User.Username),
			CommentBody:   payload.Comment.Body,
			Mentions:      ExtractMentions(payload.Comment.Body),
			RawEvent:      rawEvent,
		}, nil

	case "pull_request_review_comment":
		if strings.ToLower(strings.TrimSpace(payload.Action)) != "created" {
			return nil, fmt.Errorf("%w: %s pull_request_review_comment action %q", ErrUnsupportedEvent, kind, payload.Action)
		}
		if payload.PullRequest == nil || payload.Comment == nil {
			return nil, fmt.Errorf("forge %s: pull_request_review_comment payload missing pull_request or comment", kind)
		}
		ref, err := payload.Repository.toPRRef(payload.PullRequest.Number)
		if err != nil {
			return nil, fmt.Errorf("forge %s: pull_request_review_comment ref: %w", kind, err)
		}
		return &WebhookEvent{
			Kind:          kind,
			EventType:     EventCommentCreated,
			Ref:           ref,
			HeadSHA:       payload.PullRequest.Head.SHA,
			BaseSHA:       payload.PullRequest.Base.SHA,
			CommentID:     strconv.FormatInt(payload.Comment.ID, 10),
			CommentAuthor: firstNonEmpty(payload.Comment.User.Login, payload.Comment.User.Username),
			CommentBody:   payload.Comment.Body,
			Mentions:      ExtractMentions(payload.Comment.Body),
			RawEvent:      rawEvent,
		}, nil

	default:
		return nil, fmt.Errorf("%w: %s event %q", ErrUnsupportedEvent, kind, rawEvent)
	}
}

func mapGitHubLikePRAction(action string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "opened":
		return EventPROpened, true
	case "synchronize", "synchronized":
		return EventPRSync, true
	case "reopened":
		return EventPRReopened, true
	default:
		return "", false
	}
}

type gitlabWebhookPayload struct {
	ObjectKind string `json:"object_kind"`
	EventType  string `json:"event_type"`
	User       struct {
		Username string `json:"username"`
	} `json:"user"`
	Project struct {
		PathWithNamespace string `json:"path_with_namespace"`
		WebURL            string `json:"web_url"`
		Homepage          string `json:"homepage"`
	} `json:"project"`
	ObjectAttributes struct {
		ID           int64  `json:"id"`
		IID          int    `json:"iid"`
		Action       string `json:"action"`
		Note         string `json:"note"`
		NoteableType string `json:"noteable_type"`
		LastCommit   struct {
			ID string `json:"id"`
		} `json:"last_commit"`
		DiffRefs struct {
			BaseSHA string `json:"base_sha"`
			HeadSHA string `json:"head_sha"`
		} `json:"diff_refs"`
	} `json:"object_attributes"`
	MergeRequest *struct {
		IID        int `json:"iid"`
		LastCommit struct {
			ID string `json:"id"`
		} `json:"last_commit"`
	} `json:"merge_request"`
}

func parseGitLabWebhook(rawEvent string, body []byte) (*WebhookEvent, error) {
	var payload gitlabWebhookPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("forge gitlab: decode webhook: %w", err)
	}
	if rawEvent == "" {
		rawEvent = firstNonEmpty(payload.EventType, payload.ObjectKind)
	}
	if rawEvent == "" {
		return nil, errors.New("forge gitlab: missing X-Gitlab-Event header and object_kind")
	}

	kind := strings.ToLower(strings.TrimSpace(payload.ObjectKind))
	isMR := kind == "merge_request" || strings.EqualFold(rawEvent, "Merge Request Hook")
	isNote := kind == "note" || strings.EqualFold(rawEvent, "Note Hook")

	switch {
	case isMR:
		eventType, ok := mapGitLabMRAction(payload.ObjectAttributes.Action)
		if !ok {
			return nil, fmt.Errorf("%w: gitlab merge_request action %q", ErrUnsupportedEvent, payload.ObjectAttributes.Action)
		}
		ref, err := gitlabRefFromProject(payload.Project.PathWithNamespace, firstNonEmpty(payload.Project.WebURL, payload.Project.Homepage), payload.ObjectAttributes.IID)
		if err != nil {
			return nil, fmt.Errorf("forge gitlab: merge_request ref: %w", err)
		}
		headSHA := firstNonEmpty(payload.ObjectAttributes.LastCommit.ID, payload.ObjectAttributes.DiffRefs.HeadSHA)
		return &WebhookEvent{
			Kind:      KindGitLab,
			EventType: eventType,
			Ref:       ref,
			HeadSHA:   headSHA,
			BaseSHA:   payload.ObjectAttributes.DiffRefs.BaseSHA,
			RawEvent:  rawEvent,
		}, nil

	case isNote:
		if !strings.EqualFold(strings.TrimSpace(payload.ObjectAttributes.NoteableType), "MergeRequest") || payload.MergeRequest == nil {
			return nil, fmt.Errorf("%w: gitlab note is not on a merge request", ErrUnsupportedEvent)
		}
		ref, err := gitlabRefFromProject(payload.Project.PathWithNamespace, firstNonEmpty(payload.Project.WebURL, payload.Project.Homepage), payload.MergeRequest.IID)
		if err != nil {
			return nil, fmt.Errorf("forge gitlab: note ref: %w", err)
		}
		return &WebhookEvent{
			Kind:          KindGitLab,
			EventType:     EventCommentCreated,
			Ref:           ref,
			HeadSHA:       payload.MergeRequest.LastCommit.ID,
			CommentID:     strconv.FormatInt(payload.ObjectAttributes.ID, 10),
			CommentAuthor: payload.User.Username,
			CommentBody:   payload.ObjectAttributes.Note,
			Mentions:      ExtractMentions(payload.ObjectAttributes.Note),
			RawEvent:      rawEvent,
		}, nil

	default:
		return nil, fmt.Errorf("%w: gitlab event %q", ErrUnsupportedEvent, rawEvent)
	}
}

func mapGitLabMRAction(action string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "open":
		return EventPROpened, true
	case "update":
		return EventPRSync, true
	case "reopen":
		return EventPRReopened, true
	default:
		return "", false
	}
}

func gitlabRefFromProject(pathWithNamespace, webURL string, iid int) (PRRef, error) {
	owner, repo, err := splitOwnerRepo(pathWithNamespace)
	if err != nil {
		return PRRef{}, err
	}
	ref := PRRef{
		Owner:  owner,
		Repo:   repo,
		Number: iid,
		Host:   hostFromURL(webURL),
	}
	if err := ref.Validate(); err != nil {
		return PRRef{}, err
	}
	return ref, nil
}

// ExtractMentions extracts deduplicated lowercase @mentions (e.g. "@buckbot")
// from a comment body, ignoring fenced/inline code spans and email addresses.
func ExtractMentions(body string) []string {
	cleaned := stripMarkdownCode(body)
	var mentions []string
	seen := make(map[string]struct{})

	for i := 0; i < len(cleaned); i++ {
		if cleaned[i] != '@' {
			continue
		}
		if i > 0 && isMentionPrefixDisallowed(cleaned[i-1]) {
			continue
		}
		start := i + 1
		if start >= len(cleaned) || !isHandleStart(cleaned[start]) {
			continue
		}
		end := start + 1
		for end < len(cleaned) && isHandleChar(cleaned[end]) && end-start < 39 {
			end++
		}
		handle := strings.TrimRight(cleaned[start:end], "-_")
		if handle == "" {
			continue
		}
		mention := "@" + strings.ToLower(handle)
		if _, exists := seen[mention]; !exists {
			seen[mention] = struct{}{}
			mentions = append(mentions, mention)
		}
		i = end - 1
	}
	return mentions
}

func stripMarkdownCode(s string) string {
	var b strings.Builder
	b.Grow(len(s))

	i := 0
	for i < len(s) {
		// Fenced code blocks (``` or ~~~)
		if (i == 0 || s[i-1] == '\n') && (strings.HasPrefix(s[i:], "```") || strings.HasPrefix(s[i:], "~~~")) {
			fence := s[i : i+3]
			i += 3
			for i < len(s) {
				nl := strings.IndexByte(s[i:], '\n')
				if nl < 0 {
					i = len(s)
					break
				}
				i += nl + 1
				if strings.HasPrefix(strings.TrimLeft(s[i:], " \t"), fence) {
					endLine := strings.IndexByte(s[i:], '\n')
					if endLine < 0 {
						i = len(s)
					} else {
						i += endLine + 1
					}
					break
				}
			}
			b.WriteByte(' ')
			continue
		}
		// Inline code spans (`...`)
		if s[i] == '`' {
			ticks := 1
			for i+ticks < len(s) && s[i+ticks] == '`' {
				ticks++
			}
			delim := s[i : i+ticks]
			if closeIdx := strings.Index(s[i+ticks:], delim); closeIdx >= 0 {
				i += ticks + closeIdx + ticks
				b.WriteByte(' ')
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func isMentionPrefixDisallowed(c byte) bool {
	return isHandleChar(c) || c == '.' || c == '+' || c == '@'
}

func isHandleStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func isHandleChar(c byte) bool {
	return isHandleStart(c) || c == '-' || c == '_'
}

func rawHeaderValue(h http.Header, key string) string {
	if h == nil {
		return ""
	}
	if v := h.Get(key); v != "" {
		return v
	}
	for k, vals := range h {
		if strings.EqualFold(k, key) && len(vals) > 0 {
			return vals[0]
		}
	}
	return ""
}

func headerValue(h http.Header, key string) string {
	return strings.TrimSpace(rawHeaderValue(h, key))
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func hostFromURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(u.Host))
}

func isNonNullJSON(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "null"
}
