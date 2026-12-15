package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"m31labs.dev/buckley/pkg/embeddings"
	"m31labs.dev/buckley/pkg/forge"
	"m31labs.dev/buckley/pkg/reviewstate"
)

// errBuckbotPRWebhookRunnerNotConfigured is returned by TriggerReview when a
// bridge has no review runner wired. Posting an automated review is explicit,
// so the bridge never spends model calls through an accidental default.
var errBuckbotPRWebhookRunnerNotConfigured = errors.New("buckbot webhook bridge: RunReviewPR is not configured")

// buckbotPRWebhookBridge adapts the forge-agnostic webhook handler
// (PRReviewTrigger / PRCommentResponder) to a real Buckbot PR review and to
// grounded @buckbot thread Q&A over the persisted reviewstate store.
//
// ForgeClient, Store, and Memory are optional: without a forge client replies
// are computed but never posted, without a store Q&A falls back to ungrounded
// context and status/triage report that no history is available, and without
// memory triage still updates the stored finding status.
type buckbotPRWebhookBridge struct {
	// Forge is the default forge kind passed to the review runner as --forge
	// when set. A request's Forge is used when this is empty.
	Forge forge.Kind
	// ForgeAPIURL is passed to the review runner as --forge-api-url when
	// non-empty (trimmed).
	ForgeAPIURL string
	// BotHandle is the @mention / slash-command handle (default "buckbot").
	BotHandle string
	// Post enables writing replies and commit statuses back to the forge and
	// passes --post to the review runner.
	Post bool
	// DryRun accepts webhook reviews without invoking the review runner.
	DryRun bool
	// Model and Depth are passed through to the review runner when non-empty.
	Model string
	Depth string

	Store       *reviewstate.Store
	Memory      *embeddings.ReviewMemory
	ForgeClient forge.Client

	// RunReviewPR executes a PR review for the built argument list. It must
	// be wired by the caller (for example around runReviewPRCommand); a nil
	// runner fails TriggerReview with a clear error.
	RunReviewPR func(ctx context.Context, args []string) error
	// AnswerQA answers a grounded thread question prompt. When nil, question
	// and explain commands receive a fallback message instead of a model call.
	AnswerQA func(ctx context.Context, prompt string) (string, error)

	// Logger receives acceptance and best-effort status diagnostics.
	Logger *slog.Logger
}

// buckbotPRWebhookBridgeConfig is an alias so callers can build the bridge
// through a config-shaped name without a second copy of the fields.
type buckbotPRWebhookBridgeConfig = buckbotPRWebhookBridge

// newBuckbotPRWebhookBridge returns a bridge from cfg (which is the bridge
// value itself).
func newBuckbotPRWebhookBridge(cfg buckbotPRWebhookBridgeConfig) buckbotPRWebhookBridge {
	return cfg
}

var (
	_ PRReviewTrigger    = buckbotPRWebhookBridge{}
	_ PRCommentResponder = buckbotPRWebhookBridge{}
	_ PRReviewTrigger    = (*buckbotPRWebhookBridge)(nil)
	_ PRCommentResponder = (*buckbotPRWebhookBridge)(nil)
)

// TriggerReview implements PRReviewTrigger. In dry-run mode it only logs
// acceptance. Otherwise it best-effort posts a pending commit status, runs
// the configured PR review runner, and best-effort posts a success or
// failure commit status for the request head.
func (b buckbotPRWebhookBridge) TriggerReview(ctx context.Context, req PRReviewRequest) error {
	if ctx == nil {
		ctx = context.Background()
	}
	repository := strings.TrimSpace(req.Repository)
	if repository == "" || req.PRNumber <= 0 {
		return fmt.Errorf("buckbot webhook bridge: repository and a positive PR number are required, got %q#%d", req.Repository, req.PRNumber)
	}
	target := fmt.Sprintf("%s#%d", repository, req.PRNumber)

	if b.DryRun {
		b.logger().Info("buckbot webhook review accepted (dry run)",
			"repository", repository,
			"pr_number", req.PRNumber,
			"head_sha", strings.TrimSpace(req.HeadSHA),
			"delivery_id", strings.TrimSpace(req.DeliveryID),
		)
		return nil
	}

	ref, haveRef := b.commitStatusRef(req)
	if haveRef {
		bestEffortDesc := "buckbot review pending"
		if err := postBuckbotCommitStatus(ctx, b.ForgeClient, ref, strings.TrimSpace(req.HeadSHA), forge.CommitStatePending, bestEffortDesc); err != nil {
			b.logger().Warn("buckbot webhook pending commit status failed",
				"repository", repository, "pr_number", req.PRNumber, "error", err)
		}
	}

	args := []string{target}
	if forgeKind := b.forgeKindFor(req.Forge); forgeKind != "" {
		args = append(args, "--forge", forgeKind)
	}
	if strings.TrimSpace(b.ForgeAPIURL) != "" {
		args = append(args, "--forge-api-url", strings.TrimSpace(b.ForgeAPIURL))
	}
	if b.Post {
		args = append(args, "--post")
	}
	if model := strings.TrimSpace(b.Model); model != "" {
		args = append(args, "--model", model)
	}
	if depth := strings.TrimSpace(b.Depth); depth != "" {
		args = append(args, "--depth", depth)
	}

	runErr := b.runReviewPR(ctx, args)
	if haveRef {
		if runErr == nil {
			if err := postBuckbotCommitStatus(ctx, b.ForgeClient, ref, strings.TrimSpace(req.HeadSHA), forge.CommitStateSuccess, "buckbot review complete"); err != nil {
				b.logger().Warn("buckbot webhook success commit status failed",
					"repository", repository, "pr_number", req.PRNumber, "error", err)
			}
		} else {
			desc := truncateBuckbotMemoryText(fmt.Sprintf("buckbot review failed: %v", runErr), 180)
			if err := postBuckbotCommitStatus(ctx, b.ForgeClient, ref, strings.TrimSpace(req.HeadSHA), forge.CommitStateFailure, desc); err != nil {
				b.logger().Warn("buckbot webhook failure commit status failed",
					"repository", repository, "pr_number", req.PRNumber, "error", err)
			}
		}
	}
	if runErr != nil {
		return fmt.Errorf("buckbot webhook bridge: review %s: %w", target, runErr)
	}
	return nil
}

// RespondToComment implements PRCommentResponder. It deduplicates against
// already-posted replies, builds a grounded prompt from the stored review,
// routes the parsed mention command (review, status, dismiss, confirm,
// question/explain), and posts the marker-formatted reply when Post is set.
func (b buckbotPRWebhookBridge) RespondToComment(ctx context.Context, req PRCommentRequest) error {
	if ctx == nil {
		ctx = context.Background()
	}
	_, ref, err := parseBuckbotForgePRRef(req.Repository, req.PRNumber)
	if err != nil {
		return fmt.Errorf("buckbot webhook bridge: parse PR reference %q#%d: %w", strings.TrimSpace(req.Repository), req.PRNumber, err)
	}

	if b.ForgeClient != nil {
		comments, err := b.ForgeClient.ListComments(ctx, ref)
		if err != nil {
			return fmt.Errorf("buckbot webhook bridge: list comments for %s#%d: %w", ref.FullName(), ref.Number, err)
		}
		bodies := make([]string, 0, len(comments))
		for _, comment := range comments {
			bodies = append(bodies, comment.Body)
		}
		if reviewstate.HasReplyMarker(bodies, req.CommentID) {
			b.logger().Info("buckbot webhook comment reply already posted; skipping",
				"repository", strings.TrimSpace(req.Repository),
				"pr_number", req.PRNumber,
				"comment_id", strings.TrimSpace(req.CommentID),
			)
			return nil
		}
	}

	commentBody := req.CommentBody
	if strings.TrimSpace(commentBody) == "" {
		commentBody = req.Question
	}
	cmd, qaPrompt, ok, err := buildBuckbotThreadQAPrompt(
		ctx,
		b.Store,
		req.Repository,
		req.PRNumber,
		commentBody,
		b.effectiveBotHandle(),
		"",
		nil,
	)
	if err != nil {
		return fmt.Errorf("buckbot webhook bridge: build thread Q&A prompt for %s#%d: %w", strings.TrimSpace(req.Repository), req.PRNumber, err)
	}
	if !ok || cmd == nil {
		return nil
	}

	var reply string
	var replyErr error
	switch cmd.Command {
	case reviewstate.CommandReview, reviewstate.CommandReReview:
		reply, replyErr = b.reviewCommandReply(ctx, req)
	case reviewstate.CommandDismiss, reviewstate.CommandConfirm:
		reply, replyErr = b.triageCommandReply(ctx, req, cmd)
	case reviewstate.CommandStatus:
		reply, replyErr = b.statusCommandReply(ctx, req)
	case reviewstate.CommandQuestion, reviewstate.CommandExplain:
		reply, replyErr = b.questionCommandReply(ctx, req, cmd, qaPrompt)
	default:
		reply = reviewstate.FormatThreadReply(req.CommentID, fmt.Sprintf(
			"Unsupported buckbot command `%s`. Use `/buckbot review`, `/buckbot status`, `/buckbot explain <question>`, `/buckbot dismiss <finding-id> [reason]`, or `/buckbot confirm <finding-id> [reason]`.",
			cmd.Command,
		))
	}

	if b.Post && b.ForgeClient != nil && strings.TrimSpace(reply) != "" {
		if _, err := b.ForgeClient.PostComment(ctx, ref, reply); err != nil {
			if replyErr != nil {
				return fmt.Errorf("buckbot webhook bridge: post reply to %s#%d: %w (command error: %v)", ref.FullName(), ref.Number, err, replyErr)
			}
			return fmt.Errorf("buckbot webhook bridge: post reply to %s#%d: %w", ref.FullName(), ref.Number, err)
		}
	}
	return replyErr
}

func (b buckbotPRWebhookBridge) reviewCommandReply(ctx context.Context, req PRCommentRequest) (string, error) {
	repository := strings.TrimSpace(req.Repository)
	target := fmt.Sprintf("%s#%d", repository, req.PRNumber)
	triggerReq := PRReviewRequest{
		Forge:      b.forgeKindFor(req.Forge),
		Repository: repository,
		PRNumber:   req.PRNumber,
		DeliveryID: strings.TrimSpace(req.DeliveryID),
	}
	if err := b.TriggerReview(ctx, triggerReq); err != nil {
		reply := reviewstate.FormatThreadReply(req.CommentID, fmt.Sprintf(
			"Failed to trigger a review for %s: %v\nPlease retry with `/buckbot review`.",
			target, err,
		))
		return reply, fmt.Errorf("buckbot webhook bridge: trigger review for %s: %w", target, err)
	}
	var text string
	if b.DryRun {
		text = fmt.Sprintf("Dry run: would trigger a review for %s. No review was started.", target)
	} else {
		text = fmt.Sprintf("Review triggered for %s. Buckbot will post its findings on this PR when the review completes.", target)
	}
	return reviewstate.FormatThreadReply(req.CommentID, text), nil
}

func (b buckbotPRWebhookBridge) triageCommandReply(ctx context.Context, req PRCommentRequest, cmd *reviewstate.MentionCommand) (string, error) {
	verb := strings.TrimSpace(cmd.Command)
	findingID, reason := reviewstate.ParseTriageArgument(cmd.Argument)
	if findingID == "" {
		text := fmt.Sprintf("Usage: `/buckbot %s <finding-id> [reason]`.", verb)
		return reviewstate.FormatThreadReply(req.CommentID, text), nil
	}

	outcome := embeddings.ReviewOutcomeConfirmed
	emphasis := "Confirmed"
	if verb == reviewstate.CommandDismiss {
		outcome = embeddings.ReviewOutcomeDismissedFalsePositive
		emphasis = "Dismissed"
	}

	finding, err := triageBuckbotFinding(ctx, b.Store, b.Memory, findingID, outcome, reason)
	if err != nil {
		text := fmt.Sprintf("Could not %s finding `%s`: %v.", verb, findingID, err)
		return reviewstate.FormatThreadReply(req.CommentID, text), fmt.Errorf("buckbot webhook bridge: triage finding %q: %w", findingID, err)
	}

	var text strings.Builder
	fmt.Fprintf(&text, "%s finding `%s` (outcome: %s).", emphasis, finding.ID, outcome)
	if title := collapseBuckbotMemoryWhitespace(finding.Title); title != "" {
		fmt.Fprintf(&text, " %s", title)
	}
	if strings.TrimSpace(reason) != "" {
		fmt.Fprintf(&text, " Reason: %s", collapseBuckbotMemoryWhitespace(reason))
	}
	return reviewstate.FormatThreadReply(req.CommentID, text.String()), nil
}

func (b buckbotPRWebhookBridge) statusCommandReply(ctx context.Context, req PRCommentRequest) (string, error) {
	repository := strings.TrimSpace(req.Repository)
	target := fmt.Sprintf("%s#%d", repository, req.PRNumber)

	if b.Store == nil {
		text := fmt.Sprintf("No review history is available for %s: no review store is configured.", target)
		return reviewstate.FormatThreadReply(req.CommentID, text), nil
	}

	rec, _, err := b.Store.LatestPRReview(ctx, repository, req.PRNumber)
	if err != nil {
		if errors.Is(err, reviewstate.ErrNotFound) {
			text := fmt.Sprintf("No stored review for %s yet. Use `/buckbot review` to run one.", target)
			return reviewstate.FormatThreadReply(req.CommentID, text), nil
		}
		text := fmt.Sprintf("Could not load the stored review status for %s: %v.", target, err)
		return reviewstate.FormatThreadReply(req.CommentID, text), fmt.Errorf("buckbot webhook bridge: latest review for %s: %w", target, err)
	}

	openFindings, err := b.Store.ListFindings(ctx, reviewstate.FindingFilter{
		Repository: repository,
		PRNumber:   req.PRNumber,
		Status:     reviewstate.FindingStatusOpen,
	})
	if err != nil {
		text := fmt.Sprintf("Could not load open findings for %s: %v.", target, err)
		return reviewstate.FormatThreadReply(req.CommentID, text), fmt.Errorf("buckbot webhook bridge: open findings for %s: %w", target, err)
	}

	// Deterministic 0-LLM-token status straight from the stored record.
	var text strings.Builder
	fmt.Fprintf(&text, "**Buckbot status for %s**\n", target)
	fmt.Fprintf(&text, "- Verdict: %s\n", buckbotWebhookFallbackText(rec.Verdict, "UNKNOWN"))
	fmt.Fprintf(&text, "- Head SHA: `%s`\n", buckbotWebhookFallbackText(rec.HeadSHA, "unknown"))
	fmt.Fprintf(&text, "- Verification: %s\n", buckbotWebhookFallbackText(rec.VerificationStatus, "UNKNOWN"))
	fmt.Fprintf(&text, "- Open findings: %d\n", len(openFindings))
	fmt.Fprintf(&text, "- Review ID: `%s`", rec.ID)
	if summary := collapseBuckbotMemoryWhitespace(rec.Summary); summary != "" {
		fmt.Fprintf(&text, "\n- Summary: %s", summary)
	}
	return reviewstate.FormatThreadReply(req.CommentID, text.String()), nil
}

func (b buckbotPRWebhookBridge) questionCommandReply(ctx context.Context, req PRCommentRequest, cmd *reviewstate.MentionCommand, qaPrompt string) (string, error) {
	if b.AnswerQA == nil {
		text := fmt.Sprintf(
			"No Q&A model is configured, so I can't answer from the stored review context yet. Question: %s\nUse `/buckbot status` for a deterministic status summary, or configure a model for this webhook bridge.",
			collapseBuckbotMemoryWhitespace(cmd.Argument),
		)
		return reviewstate.FormatThreadReply(req.CommentID, text), nil
	}

	answer, err := b.AnswerQA(ctx, qaPrompt)
	if err != nil {
		text := fmt.Sprintf("Failed to answer this question from the stored review context: %v.", err)
		return reviewstate.FormatThreadReply(req.CommentID, text), fmt.Errorf("buckbot webhook bridge: answer buckbot question: %w", err)
	}
	if strings.TrimSpace(answer) == "" {
		text := fmt.Sprintf(
			"The Q&A model returned an empty answer, so I can't answer from the stored review context yet. Question: %s\nUse `/buckbot status` for a deterministic status summary.",
			collapseBuckbotMemoryWhitespace(cmd.Argument),
		)
		return reviewstate.FormatThreadReply(req.CommentID, text), nil
	}
	return reviewstate.FormatThreadReply(req.CommentID, answer), nil
}

func (b buckbotPRWebhookBridge) runReviewPR(ctx context.Context, args []string) error {
	if b.RunReviewPR != nil {
		return b.RunReviewPR(ctx, args)
	}
	return errBuckbotPRWebhookRunnerNotConfigured
}

func (b buckbotPRWebhookBridge) logger() *slog.Logger {
	if b.Logger != nil {
		return b.Logger
	}
	return slog.Default()
}

func (b buckbotPRWebhookBridge) effectiveBotHandle() string {
	if handle := strings.TrimSpace(b.BotHandle); handle != "" {
		return handle
	}
	return defaultWebhookBotHandle
}

func (b buckbotPRWebhookBridge) forgeKindFor(reqForge string) string {
	if kind := strings.TrimSpace(string(b.Forge)); kind != "" {
		return kind
	}
	return strings.TrimSpace(reqForge)
}

func (b buckbotPRWebhookBridge) commitStatusRef(req PRReviewRequest) (forge.PRRef, bool) {
	if b.ForgeClient == nil || strings.TrimSpace(req.HeadSHA) == "" {
		return forge.PRRef{}, false
	}
	_, ref, err := parseBuckbotForgePRRef(req.Repository, req.PRNumber)
	if err != nil {
		b.logger().Warn("buckbot webhook commit status ref parse failed; skipping commit statuses",
			"repository", strings.TrimSpace(req.Repository), "pr_number", req.PRNumber, "error", err)
		return forge.PRRef{}, false
	}
	return ref, true
}

func buckbotWebhookFallbackText(value, fallback string) string {
	if trimmed := strings.TrimSpace(value); trimmed != "" {
		return trimmed
	}
	return fallback
}
