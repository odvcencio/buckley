package model

import (
	"context"
	"time"
)

// OpenRouterProvider satisfies Provider using the OpenRouter API.
type OpenRouterProvider struct {
	client *Client
}

// ID returns provider identifier.
func (p *OpenRouterProvider) ID() string {
	return "openrouter"
}

// FetchCatalog fetches catalog via OpenRouter.
func (p *OpenRouterProvider) FetchCatalog() (*ModelCatalog, error) {
	return p.client.FetchCatalog()
}

// RefreshCatalog bypasses the OpenRouter client's in-memory catalog cache.
func (p *OpenRouterProvider) RefreshCatalog() (*ModelCatalog, error) {
	return p.client.RefreshCatalog()
}

func (p *OpenRouterProvider) CatalogSourceURL() string {
	if p == nil || p.client == nil {
		return ""
	}
	return p.client.CatalogSourceURL()
}

func (*OpenRouterProvider) openRouterCatalogAuthority() {}

func (p *OpenRouterProvider) refreshOfficialOpenRouterCatalog(ctx context.Context) (*officialCatalogObservation, error) {
	if p == nil || p.client == nil {
		return nil, context.Canceled
	}
	return p.client.refreshOfficialOpenRouterCatalog(ctx)
}

// GetModelInfo fetches info for the supplied model.
func (p *OpenRouterProvider) GetModelInfo(modelID string) (*ModelInfo, error) {
	return p.client.GetModelInfo(modelID)
}

// ChatCompletion executes a standard completion.
func (p *OpenRouterProvider) ChatCompletion(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	return p.client.ChatCompletion(ctx, req)
}

// ChatCompletionStream executes a streaming completion.
func (p *OpenRouterProvider) ChatCompletionStream(ctx context.Context, req ChatRequest) (<-chan StreamChunk, <-chan error) {
	return p.client.ChatCompletionStream(ctx, req)
}

// SetTimeout updates the OpenRouter client timeout (0 disables timeout).
func (p *OpenRouterProvider) SetTimeout(timeout time.Duration) {
	if p.client != nil {
		p.client.SetTimeout(timeout)
	}
}

// SetRateLimit updates the OpenRouter client rate limit (QPS) and burst size.
func (p *OpenRouterProvider) SetRateLimit(qps float64, burst int) {
	if p.client != nil {
		p.client.SetRateLimit(qps, burst)
	}
}
