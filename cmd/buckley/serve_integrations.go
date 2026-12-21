package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/forge"
	"m31labs.dev/buckley/pkg/ipc"
	"m31labs.dev/buckley/pkg/ipc/gosxui"
	"m31labs.dev/buckley/pkg/mcp"
	"m31labs.dev/buckley/pkg/reviewstate"
	"m31labs.dev/buckley/pkg/rules"
	"m31labs.dev/buckley/pkg/storage"
)

// reviewHistoryAdapter bridges pkg/reviewstate.Store to Mission Control's
// narrow ipc.ReviewHistoryProvider port.
type reviewHistoryAdapter struct {
	store *reviewstate.Store
}

func newReviewHistoryAdapter(store *reviewstate.Store) *reviewHistoryAdapter {
	if store == nil {
		return nil
	}
	return &reviewHistoryAdapter{store: store}
}

func (a *reviewHistoryAdapter) ListRecentReviews(ctx context.Context, limit int) ([]gosxui.ReviewView, error) {
	if a == nil || a.store == nil {
		return nil, nil
	}
	records, err := a.store.ListReviews(ctx, reviewstate.ReviewFilter{Limit: limit})
	if err != nil {
		return nil, err
	}
	counts, err := a.store.CountFindingsByReview(ctx, records)
	if err != nil {
		return nil, err
	}
	views := make([]gosxui.ReviewView, 0, len(records))
	for _, rec := range records {
		count := counts[rec.ID]
		views = append(views, gosxui.ReviewView{
			ID:                 rec.ID,
			Repository:         rec.Repository,
			Forge:              rec.Forge,
			PRNumber:           rec.PRNumber,
			HeadSHA:            rec.HeadSHA,
			Incremental:        rec.Incremental,
			Model:              rec.Model,
			Verdict:            rec.Verdict,
			Confidence:         rec.ConfidenceScore,
			VerificationStatus: rec.VerificationStatus,
			OpenFindings:       count.Open,
			TotalFindings:      count.Total,
			Tokens:             rec.TokensUsed,
			CostUSD:            rec.CostUSD,
			DurationMS:         rec.DurationMS,
			CreatedAt:          rec.CreatedAt.UTC().Format(time.RFC3339),
		})
	}
	return views, nil
}

func (a *reviewHistoryAdapter) ReviewStats(ctx context.Context) (gosxui.ReviewStatsView, error) {
	if a == nil || a.store == nil {
		return gosxui.ReviewStatsView{}, nil
	}
	stats, err := a.store.AggregateStats(ctx)
	if err != nil {
		return gosxui.ReviewStatsView{}, err
	}
	return gosxui.ReviewStatsView{
		TotalReviews:  stats.TotalReviews,
		ApprovalRate:  stats.ApprovalRate,
		TotalCostUSD:  stats.TotalCostUSD,
		AvgDurationMS: int64(stats.AvgDurationMS),
		OpenFindings:  stats.OpenFindings,
	}, nil
}

// attachServeIntegrations wires Mission Control's Reviews & Decisions provider
// and the read-only Streamable HTTP MCP endpoint (/mcp) onto the IPC server.
func attachServeIntegrations(server any, store *storage.Store, appCfg *config.Config) (func(), error) {
	cleanup := func() {}
	if server == nil || store == nil || store.DB() == nil {
		return cleanup, nil
	}

	if reviewTarget, ok := server.(interface {
		SetReviewHistoryProvider(ipc.ReviewHistoryProvider)
	}); ok {
		reviewStore, err := reviewstate.NewStore(store.DB())
		if err != nil {
			return cleanup, fmt.Errorf("initialize review history store: %w", err)
		}
		reviewTarget.SetReviewHistoryProvider(newReviewHistoryAdapter(reviewStore))
	}

	if auditPath := defaultArbiterAuditPath(); auditPath != "" {
		rules.EnableAuditLog(auditPath)
	}
	if portholeTarget, ok := server.(interface {
		SetSystemTelemetryProvider(ipc.SystemTelemetryProvider)
	}); ok {
		portholeTarget.SetSystemTelemetryProvider(newSystemTelemetryAdapter(appCfg, ""))
	}

	if mcpTarget, ok := server.(interface {
		SetMCPHandler(http.Handler)
	}); ok {
		dbPath, err := serveDatabaseFilePath(store)
		if err == nil && strings.TrimSpace(dbPath) != "" {
			decPath := ""
			if appCfg != nil {
				decPath = decisionsLogPath(appCfg.Decisions.LogPath)
			} else {
				decPath = decisionsLogPath("")
			}
			stores, closeStores, err := openMCPReadOnlyStores(dbPath, decPath)
			if err != nil {
				return cleanup, fmt.Errorf("initialize read-only MCP stores: %w", err)
			}
			cleanup = closeStores
			mcpSrv := mcp.NewServer(
				mcp.WithServerInfo("buckley", version),
				mcp.WithReviewStore(stores.reviews),
				mcp.WithRunLedger(stores.runLedger),
				mcp.WithEvidenceReader(stores.evidence),
				mcp.WithDecisionLog(stores.decisions),
			)
			mcpTarget.SetMCPHandler(mcpSrv.HTTPHandler())
		}
	}

	return cleanup, nil
}

// forgeWebhookVerifier adapts pkg/forge webhook verification and event parsing
// to PRWebhookHandler's WebhookVerifier port across GitHub, Forgejo, Gitea, and GitLab.
type forgeWebhookVerifier struct {
	kind   forge.Kind
	secret string
}

func newForgeWebhookVerifier(kind forge.Kind, secret string) *forgeWebhookVerifier {
	return &forgeWebhookVerifier{
		kind:   kind,
		secret: secret,
	}
}

func (v *forgeWebhookVerifier) VerifyAndParse(headers http.Header, body []byte) (*NormalizedWebhookEvent, error) {
	if v == nil {
		return nil, ErrWebhookSignatureInvalid
	}
	if err := forge.VerifyWebhookSignature(v.kind, headers, body, v.secret); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrWebhookSignatureInvalid, err)
	}
	ev, err := forge.ParseWebhookEvent(v.kind, headers, body)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrWebhookPayloadInvalid, err)
	}
	if ev == nil {
		return nil, nil
	}
	repo := strings.TrimSpace(ev.Ref.Repo)
	if owner := strings.TrimSpace(ev.Ref.Owner); owner != "" {
		repo = owner + "/" + repo
	}
	deliveryID := firstNonEmptyHeader(headers,
		"X-GitHub-Delivery",
		"X-Forgejo-Delivery",
		"X-Gitea-Delivery",
		"X-Gitlab-Event-UUID",
	)
	return &NormalizedWebhookEvent{
		Forge:         string(ev.Kind),
		EventType:     WebhookEventType(ev.EventType),
		DeliveryID:    deliveryID,
		Repository:    repo,
		PRNumber:      ev.Ref.Number,
		HeadSHA:       ev.HeadSHA,
		BaseSHA:       ev.BaseSHA,
		CommentID:     ev.CommentID,
		CommentAuthor: ev.CommentAuthor,
		CommentBody:   ev.CommentBody,
		Mentions:      ev.Mentions,
	}, nil
}
