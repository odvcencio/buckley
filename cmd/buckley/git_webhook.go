package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/forge"
	"m31labs.dev/buckley/pkg/gitwatcher"
	"m31labs.dev/buckley/pkg/regression"
)

var gitWebhookLoadConfigFn = config.Load
var gitWebhookListenFn = http.ListenAndServe

func runGitWebhookCommand(args []string) error {
	fs := flag.NewFlagSet("git-webhook", flag.ContinueOnError)
	bind := fs.String("bind", "", "address to bind the git webhook listener (default: git_events.webhook_bind or 127.0.0.1:8085)")
	secret := fs.String("secret", "", "shared secret for webhook validation (overrides config)")
	prReview := fs.Bool("pr-review", false, "mount forge-agnostic /webhooks/pr endpoint for incremental PR review and @buckbot Q&A")
	forgeKindFlag := fs.String("forge", string(forge.KindGitHub), "forge type for /webhooks/pr (github, forgejo, gitea, gitlab)")
	botHandle := fs.String("bot-handle", defaultWebhookBotHandle, "bot @mention handle for PR comment Q&A")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := gitWebhookLoadConfigFn()
	if err != nil {
		return withExitCode(err, 2)
	}
	if !cfg.GitEvents.Enabled {
		return withExitCode(fmt.Errorf("git events disabled in config; enable git_events.enabled to run this daemon"), 2)
	}

	addr := strings.TrimSpace(*bind)
	if addr == "" {
		addr = strings.TrimSpace(cfg.GitEvents.WebhookBind)
	}
	if addr == "" {
		addr = "127.0.0.1:8085"
	}

	webhookSecret := strings.TrimSpace(chooseSecret(*secret, cfg.GitEvents.Secret))
	if !isLoopbackAddress(addr) && webhookSecret == "" {
		return withExitCode(fmt.Errorf("refusing to bind git webhook listener to %q without a shared secret (set --secret or git_events.secret)", addr), 2)
	}

	pipeline := regression.NewPipeline(cfg.GitEvents)
	mergeHandler := gitwatcher.NewHandler(webhookSecret, pipeline.HandleMerge)
	var handler http.Handler = mergeHandler

	if *prReview {
		kind := forge.Kind(strings.ToLower(strings.TrimSpace(*forgeKindFlag)))
		switch kind {
		case forge.KindGitHub, forge.KindForgejo, forge.KindGitea, forge.KindGitLab:
		default:
			return withExitCode(fmt.Errorf("unsupported forge %q (use github, forgejo, gitea, or gitlab)", *forgeKindFlag), 2)
		}
		if webhookSecret == "" {
			return withExitCode(fmt.Errorf("--pr-review requires a webhook secret (set --secret or git_events.secret)"), 2)
		}
		prHandler, err := NewPRWebhookHandler(
			newForgeWebhookVerifier(kind, webhookSecret),
			loggingPRWebhookBridge{},
			loggingPRWebhookBridge{},
			WithWebhookBotHandles(strings.TrimSpace(*botHandle)),
		)
		if err != nil {
			return fmt.Errorf("initialize PR webhook handler: %w", err)
		}
		defer prHandler.Close()
		mux := http.NewServeMux()
		mux.Handle("/webhooks/pr", prHandler)
		mux.Handle("/", mergeHandler)
		handler = mux
		fmt.Printf("PR review webhook enabled at /webhooks/pr (forge=%s, bot=@%s)\n", kind, strings.TrimSpace(*botHandle))
	}

	fmt.Printf("Listening for git webhooks on %s\n", addr)
	return gitWebhookListenFn(addr, handler)
}

type loggingPRWebhookBridge struct{}

func (loggingPRWebhookBridge) TriggerReview(_ context.Context, req PRReviewRequest) error {
	slog.Info("pr review webhook accepted", "forge", req.Forge, "repo", req.Repository, "pr", req.PRNumber, "head_sha", req.HeadSHA)
	return nil
}

func (loggingPRWebhookBridge) RespondToComment(_ context.Context, req PRCommentRequest) error {
	slog.Info("pr mention webhook accepted", "forge", req.Forge, "repo", req.Repository, "pr", req.PRNumber, "comment_id", req.CommentID)
	return nil
}

func chooseSecret(flagValue, cfgValue string) string {
	if flagValue != "" {
		return flagValue
	}
	return cfgValue
}
