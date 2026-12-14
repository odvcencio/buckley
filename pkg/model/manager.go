package model

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/telemetry"
)

const catalogFetchTimeout = 30 * time.Second

// Manager manages provider routing and model metadata.
type Manager struct {
	catalogMu          sync.RWMutex
	config             *config.Config
	providers          map[string]Provider
	providerOrder      []string
	catalog            map[string]ModelInfo
	providerModels     map[string][]string
	modelProviders     map[string]string
	routingHooks       *RoutingHooks
	privacyFallback    OpenRouterPrivacyFallback
	openRouterBYOK     map[string]string
	launchAdmissionNow func() time.Time
}

// ModelRoute is one authoritative model/provider routing decision. Callers
// that govern provider-specific request policy can resolve once, audit that
// exact route, and require ChatCompletionForRoute to fail before dispatch if a
// concurrent hook or routing change would select anything else.
type ModelRoute struct {
	RequestedModel string
	SelectedModel  string
	ProviderID     string
}

// ProviderThreadStore persists native provider conversation identifiers so a
// Buckley session can resume the same provider thread after a process restart.
type ProviderThreadStore interface {
	LoadProviderThread(sessionID, providerID string) (string, error)
	SaveProviderThread(sessionID, providerID, threadID string) error
	DeleteProviderThread(sessionID, providerID string) error
}

// EnableTelemetry wires live native-provider events into Buckley's telemetry hub.
func (m *Manager) EnableTelemetry(hub *telemetry.Hub) {
	if m == nil {
		return
	}
	for _, provider := range m.providers {
		if setter, ok := provider.(interface{ SetTelemetry(*telemetry.Hub) }); ok {
			setter.SetTelemetry(hub)
		}
	}
}

// SetProviderThreadStore wires durable native-provider conversation state.
func (m *Manager) SetProviderThreadStore(store ProviderThreadStore) {
	if m == nil {
		return
	}
	for _, provider := range m.providers {
		if setter, ok := provider.(interface{ SetProviderThreadStore(ProviderThreadStore) }); ok {
			setter.SetProviderThreadStore(store)
		}
	}
}

// NewManager creates a new model manager
func NewManager(cfg *config.Config) (*Manager, error) {
	providers, err := providerFactory(cfg)
	if err != nil {
		return nil, err
	}

	order := make([]string, 0, len(providers))
	for id := range providers {
		order = append(order, id)
	}
	sort.Strings(order)

	var byokPins map[string]string
	if cfg != nil {
		byokPins = normalizeOpenRouterBYOKPins(cfg.Providers.OpenRouter.BYOKProviders)
	}

	return &Manager{
		config:         cfg,
		providers:      providers,
		providerOrder:  order,
		catalog:        make(map[string]ModelInfo),
		providerModels: make(map[string][]string),
		modelProviders: make(map[string]string),
		routingHooks:   NewRoutingHooks(),
		openRouterBYOK: byokPins,
	}, nil
}

// Initialize fetches provider catalogs and validates configuration
func (m *Manager) Initialize() error {
	aggregated := make(map[string]ModelInfo)
	providerModels := make(map[string][]string)
	modelProviders := make(map[string]string)
	var mu sync.Mutex
	var wg sync.WaitGroup
	errCh := make(chan error, len(m.providers))

	for _, provider := range m.providers {
		provider := provider
		wg.Add(1)
		go func() {
			defer wg.Done()
			cat, err := fetchCatalogWithTimeout(provider, catalogFetchTimeout)
			if err != nil {
				errCh <- fmt.Errorf("%s catalog: %w", provider.ID(), err)
				return
			}
			mu.Lock()
			for _, info := range cat.Data {
				aggregated[info.ID] = info
				providerID := provider.ID()
				providerModels[providerID] = append(providerModels[providerID], info.ID)
				modelProviders[info.ID] = providerID
			}
			mu.Unlock()
		}()
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			return fmt.Errorf("initializing provider catalog: %w", err)
		}
	}

	m.catalogMu.Lock()
	m.catalog = aggregated
	m.providerModels = providerModels
	m.modelProviders = modelProviders
	m.catalogMu.Unlock()

	if err := m.ensureConfiguredModels(); err != nil {
		return fmt.Errorf("ensuring configured models: %w", err)
	}
	return nil
}

// InitializeForModels fetches catalogs only for the providers referenced by
// modelIDs, leaving unrelated providers untouched. An empty list, or a
// modelID that resolves to no provider, falls back to Initialize() (which
// fetches every configured provider).
func (m *Manager) InitializeForModels(modelIDs []string) error {
	if m == nil {
		return fmt.Errorf("model manager unavailable")
	}
	if len(modelIDs) == 0 {
		return m.Initialize()
	}

	matched := make(map[string]Provider)
	for _, raw := range modelIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		provider := m.providerForModel(id)
		if provider == nil {
			return m.Initialize()
		}
		matched[provider.ID()] = provider
	}
	if len(matched) == 0 {
		return m.Initialize()
	}

	fetched := make(map[string]*ModelCatalog, len(matched))
	var mu sync.Mutex
	var wg sync.WaitGroup
	errCh := make(chan error, len(matched))
	for providerID, provider := range matched {
		providerID, provider := providerID, provider
		wg.Add(1)
		go func() {
			defer wg.Done()
			cat, err := fetchCatalogWithTimeout(provider, catalogFetchTimeout)
			if err != nil {
				errCh <- fmt.Errorf("%s catalog: %w", providerID, err)
				return
			}
			mu.Lock()
			fetched[providerID] = cat
			mu.Unlock()
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			return fmt.Errorf("initializing provider catalog: %w", err)
		}
	}

	m.catalogMu.Lock()
	defer m.catalogMu.Unlock()
	if m.catalog == nil {
		m.catalog = make(map[string]ModelInfo)
	}
	if m.providerModels == nil {
		m.providerModels = make(map[string][]string)
	}
	if m.modelProviders == nil {
		m.modelProviders = make(map[string]string)
	}
	for providerID, cat := range fetched {
		for _, modelID := range m.providerModels[providerID] {
			if m.modelProviders[modelID] == providerID {
				delete(m.catalog, modelID)
				delete(m.modelProviders, modelID)
			}
		}
		ids := make([]string, 0)
		if cat != nil {
			ids = make([]string, 0, len(cat.Data))
			for _, info := range cat.Data {
				m.catalog[info.ID] = info
				m.modelProviders[info.ID] = providerID
				ids = append(ids, info.ID)
			}
		}
		sort.Strings(ids)
		m.providerModels[providerID] = ids
	}
	return nil
}

// RefreshProviderCatalog fetches a provider's current catalog and atomically
// replaces only that provider's entries in the merged catalog.
func (m *Manager) RefreshProviderCatalog(providerID string) error {
	if m == nil {
		return fmt.Errorf("model manager unavailable")
	}
	providerID = strings.TrimSpace(providerID)
	provider, ok := m.providers[providerID]
	if !ok {
		return fmt.Errorf("provider not configured: %s", providerID)
	}

	var (
		catalog *ModelCatalog
		err     error
	)
	if refresher, ok := provider.(interface{ RefreshCatalog() (*ModelCatalog, error) }); ok {
		catalog, err = refreshCatalogWithTimeout(refresher, catalogFetchTimeout)
	} else {
		catalog, err = fetchCatalogWithTimeout(provider, catalogFetchTimeout)
	}
	if err != nil {
		return fmt.Errorf("refresh %s catalog: %w", providerID, err)
	}
	if catalog == nil {
		return fmt.Errorf("refresh %s catalog: empty response", providerID)
	}

	m.catalogMu.Lock()
	defer m.catalogMu.Unlock()
	for _, modelID := range m.providerModels[providerID] {
		if m.modelProviders[modelID] == providerID {
			delete(m.catalog, modelID)
			delete(m.modelProviders, modelID)
		}
	}
	modelIDs := make([]string, 0, len(catalog.Data))
	for _, info := range catalog.Data {
		m.catalog[info.ID] = info
		m.modelProviders[info.ID] = providerID
		modelIDs = append(modelIDs, info.ID)
	}
	sort.Strings(modelIDs)
	m.providerModels[providerID] = modelIDs
	return nil
}

func refreshCatalogWithTimeout(refresher interface{ RefreshCatalog() (*ModelCatalog, error) }, timeout time.Duration) (*ModelCatalog, error) {
	if timeout <= 0 {
		return refresher.RefreshCatalog()
	}
	type result struct {
		catalog *ModelCatalog
		err     error
	}
	resultCh := make(chan result, 1)
	go func() {
		catalog, err := refresher.RefreshCatalog()
		resultCh <- result{catalog: catalog, err: err}
	}()
	select {
	case result := <-resultCh:
		return result.catalog, result.err
	case <-time.After(timeout):
		return nil, fmt.Errorf("refresh timed out after %s", timeout)
	}
}

func fetchCatalogWithTimeout(provider Provider, timeout time.Duration) (*ModelCatalog, error) {
	if timeout <= 0 {
		return provider.FetchCatalog()
	}
	type result struct {
		cat *ModelCatalog
		err error
	}
	resCh := make(chan result, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				resCh <- result{cat: nil, err: fmt.Errorf("panic during catalog fetch: %v", r)}
			}
		}()
		cat, err := provider.FetchCatalog()
		resCh <- result{cat: cat, err: err}
	}()

	select {
	case res := <-resCh:
		return res.cat, res.err
	case <-time.After(timeout):
		return nil, fmt.Errorf("fetch timed out after %s", timeout)
	}
}

// GetModelInfo returns information about a model
func (m *Manager) GetModelInfo(modelID string) (*ModelInfo, error) {
	info, _, _, err := m.lookupModelInfo(modelID)
	return info, err
}

// GetModelInfoForRoute returns metadata for an already-selected provider/model
// route without re-running routing hooks. Callers that have governed a route
// must use this method rather than looking up the requested alias again.
func (m *Manager) GetModelInfoForRoute(route ModelRoute) (*ModelInfo, error) {
	providerID := strings.TrimSpace(route.ProviderID)
	selectedModel := strings.TrimSpace(route.SelectedModel)
	if m == nil {
		return nil, fmt.Errorf("model manager unavailable")
	}
	if providerID == "" || selectedModel == "" {
		return nil, fmt.Errorf("malformed model route: provider=%q selected_model=%q", providerID, selectedModel)
	}
	info, err := m.lookupModelInfoForRoute(route)
	if err != nil {
		return nil, fmt.Errorf("model metadata unavailable for route provider=%q selected_model=%q: %w", providerID, selectedModel, err)
	}
	return info, nil
}

func (m *Manager) lookupModelInfoForRoute(route ModelRoute) (*ModelInfo, error) {
	providerID := strings.TrimSpace(route.ProviderID)
	selectedModel := strings.TrimSpace(route.SelectedModel)
	if m == nil || providerID == "" || selectedModel == "" {
		return nil, fmt.Errorf("model metadata unavailable")
	}
	provider := m.providers[providerID]
	if provider == nil {
		return nil, fmt.Errorf("provider not configured: %s", providerID)
	}
	candidates := m.modelInfoCandidatesForRoute(providerID, selectedModel)
	info, _ := m.lookupModelInfoCandidates(providerID, provider, candidates)
	if info == nil {
		return nil, fmt.Errorf("model metadata unavailable")
	}
	return info, nil
}

func (m *Manager) lookupModelInfoCandidates(providerID string, provider Provider, candidates []string) (*ModelInfo, string) {
	for _, candidate := range candidates {
		m.catalogMu.RLock()
		info, ok := m.catalog[candidate]
		owner := m.modelProviders[candidate]
		m.catalogMu.RUnlock()
		if ok && (owner == "" || owner == providerID) {
			return &info, "catalog"
		}
	}
	if provider == nil {
		return nil, "metadata_unavailable"
	}
	for _, candidate := range candidates {
		info, err := provider.GetModelInfo(candidate)
		if err == nil && info != nil {
			return info, "provider"
		}
	}
	return nil, "metadata_unavailable"
}

func (m *Manager) lookupModelInfo(modelID string) (*ModelInfo, string, string, error) {
	selected, provider := m.resolveModel(modelID)
	return m.lookupModelInfoResolved(selected, provider, modelID)
}

func (m *Manager) lookupModelInfoResolved(selected string, provider Provider, modelID string) (*ModelInfo, string, string, error) {
	providerID := ""
	if provider != nil {
		providerID = provider.ID()
	}
	candidates := m.modelInfoCandidatesForProvider(providerID, selected)
	info, source := m.lookupModelInfoCandidates(providerID, provider, candidates)
	if info != nil {
		return info, providerID, source, nil
	}
	if provider == nil {
		return nil, providerID, "metadata_unavailable", fmt.Errorf("no provider configured for model %s", modelID)
	}
	return nil, providerID, "metadata_unavailable", fmt.Errorf("model not found: %s", modelID)
}

// GetCatalog returns the merged model catalog
func (m *Manager) GetCatalog() *ModelCatalog {
	m.catalogMu.RLock()
	defer m.catalogMu.RUnlock()
	var models []ModelInfo
	for _, info := range m.catalog {
		models = append(models, info)
	}
	sort.Slice(models, func(i, j int) bool {
		return models[i].ID < models[j].ID
	})
	return &ModelCatalog{Data: models}
}

// ProviderIDForModel returns the provider ID Buckley will use for a model.
func (m *Manager) ProviderIDForModel(modelID string) string {
	if m == nil || strings.TrimSpace(modelID) == "" {
		return ""
	}
	if provider := m.providerForModel(modelID); provider != nil {
		return provider.ID()
	}
	return ""
}

// RoutingHooks exposes the model routing hook registry.
func (m *Manager) RoutingHooks() *RoutingHooks {
	if m == nil {
		return nil
	}
	if m.routingHooks == nil {
		m.routingHooks = NewRoutingHooks()
	}
	return m.routingHooks
}

// SetRequestTimeout updates provider HTTP request timeouts when supported.
func (m *Manager) SetRequestTimeout(timeout time.Duration) {
	for _, provider := range m.providers {
		if configurer, ok := provider.(TimeoutConfigurer); ok {
			configurer.SetTimeout(timeout)
		}
	}
}

// SetRateLimit updates per-provider QPS and burst across all providers that
// support rate-limit configuration.
func (m *Manager) SetRateLimit(qps float64, burst int) error {
	if m == nil {
		return fmt.Errorf("model manager is nil")
	}
	if !finiteNonNegative(qps) || qps <= 0 {
		return fmt.Errorf("rate limit QPS must be finite and positive, got %v", qps)
	}
	for _, provider := range m.providers {
		if configurer, ok := provider.(RateLimitConfigurer); ok {
			configurer.SetRateLimit(qps, burst)
		}
	}
	return nil
}

// SetProviderRateLimit updates QPS and burst for a single named provider.
func (m *Manager) SetProviderRateLimit(providerID string, qps float64, burst int) error {
	if m == nil {
		return fmt.Errorf("model manager is nil")
	}
	if !finiteNonNegative(qps) || qps <= 0 {
		return fmt.Errorf("rate limit QPS must be finite and positive, got %v", qps)
	}
	providerID = strings.TrimSpace(providerID)
	provider, ok := m.providers[providerID]
	if !ok {
		return fmt.Errorf("provider not configured: %s", providerID)
	}
	configurer, ok := provider.(RateLimitConfigurer)
	if !ok {
		return fmt.Errorf("provider %s does not support rate limit configuration", providerID)
	}
	configurer.SetRateLimit(qps, burst)
	return nil
}

// SetOpenRouterPrivacyFallback enables an explicit, policy-aware retry for
// OpenRouter requests. The value must be one of the supported
// OpenRouterPrivacyFallback constants; unknown values fail closed.
func (m *Manager) SetOpenRouterPrivacyFallback(policy OpenRouterPrivacyFallback) error {
	if m == nil {
		return fmt.Errorf("model manager is nil")
	}
	parsed, err := ParseOpenRouterPrivacyFallback(string(policy))
	if err != nil {
		return err
	}
	m.privacyFallback = parsed
	return nil
}

// ChatCompletion performs a chat completion routed to the proper provider
func (m *Manager) ChatCompletion(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	requestedModel := strings.TrimSpace(req.Model)
	selectedModel, provider := m.resolveModel(req.Model)
	if provider == nil {
		return nil, fmt.Errorf("no provider configured for model %s", req.Model)
	}
	return m.chatCompletionResolved(ctx, req, requestedModel, selectedModel, provider)
}

// ResolveModelRoute returns the same route selection ChatCompletion uses,
// including configured prefix routing and routing hooks.
func (m *Manager) ResolveModelRoute(modelID string) (ModelRoute, error) {
	requested := strings.TrimSpace(modelID)
	selected, provider := m.resolveModel(requested)
	if provider == nil {
		return ModelRoute{}, fmt.Errorf("no provider configured for model %s", requested)
	}
	return ModelRoute{RequestedModel: requested, SelectedModel: selected, ProviderID: provider.ID()}, nil
}

// ChatCompletionForRoute dispatches only if the current authoritative route
// still exactly matches the previously governed decision.
func (m *Manager) ChatCompletionForRoute(ctx context.Context, req ChatRequest, expected ModelRoute) (*ChatResponse, error) {
	selected, provider := m.resolveModel(req.Model)
	if provider == nil {
		return nil, fmt.Errorf("no provider configured for model %s", req.Model)
	}
	if !routeMatchesRequest(req.Model, selected, provider.ID(), expected) {
		return nil, fmt.Errorf("model route changed before dispatch")
	}
	return m.chatCompletionResolved(ctx, req, strings.TrimSpace(req.Model), selected, provider)
}

func routeMatchesRequest(requestedModel, selectedModel, providerID string, expected ModelRoute) bool {
	return strings.TrimSpace(requestedModel) == expected.RequestedModel &&
		selectedModel == expected.SelectedModel &&
		providerID == expected.ProviderID
}

func (m *Manager) chatCompletionResolved(ctx context.Context, req ChatRequest, requestedModel, selectedModel string, provider Provider) (*ChatResponse, error) {
	req.Model = selectedModel
	req = m.applyFallbackChain(req, selectedModel, provider.ID())
	req = applyProviderTransformsWithOptions(req, provider.ID(), m.providerTransformOptions(provider, selectedModel))
	req = m.applyPromptCache(req, provider.ID())
	req.Model = normalizeModelForProvider(req.Model, provider.ID())
	privacyRetry := false
	if provider.ID() == "openrouter" {
		req, privacyRetry = openRouterPrivacyRequest(req, m.privacyFallback)
		req = openRouterBYOKRequest(req, m.openRouterBYOK)
	}
	if err := validateOpenRouterLaunchDispatch(req, selectedModel, provider); err != nil {
		return nil, err
	}
	resp, err := chatCompletionWithAffordableOutputRetry(ctx, provider, req)
	if err != nil && resp == nil && req.RetryMode == RequestRetryDefault && privacyRetry && shouldTryOpenRouterPrivacyFallback(err) {
		fallbackReq, ok := openRouterDataCollectionDenyRequest(req)
		if ok {
			resp, err = chatCompletionWithAffordableOutputRetry(ctx, provider, fallbackReq)
			if err != nil {
				err = fmt.Errorf("OpenRouter ZDR route failed; data_collection=deny fallback also failed: %w", err)
			}
		}
	}
	if err != nil {
		// Preserve a provider response returned alongside an error. Streaming
		// and some native adapters can have billable usage/content before a
		// transport or validation failure; Controller must persist/account it
		// instead of turning it into a bare retryable error.
		stampChatResponseExecutionIdentity(resp, requestedModel, selectedModel, provider.ID())
		return resp, err
	}
	if resp == nil {
		return nil, NilChatResponseError(req)
	}
	stampChatResponseExecutionIdentity(resp, requestedModel, selectedModel, provider.ID())
	if len(resp.Choices) == 0 {
		return resp, NoResponseChoicesError(req, resp)
	}
	return resp, nil
}

func chatCompletionWithAffordableOutputRetry(ctx context.Context, provider Provider, req ChatRequest) (*ChatResponse, error) {
	for attempt := 0; ; attempt++ {
		resp, err := provider.ChatCompletion(ctx, req)
		if err == nil || resp != nil || provider.ID() != "openrouter" || req.RetryMode != RequestRetryDefault || attempt >= maxAffordableOutputRetries {
			return resp, err
		}
		affordable, ok := affordableOutputTokenLimit(err)
		if !ok {
			return resp, err
		}
		next, lowered := lowerRequestOutputLimit(req, affordable)
		if !lowered {
			return resp, err
		}
		req = next
	}
}

// SupportsContinuation reports whether the provider selected for modelID
// offers provider-native continuation state (decision 0001).
func (m *Manager) SupportsContinuation(modelID string) bool {
	if m == nil {
		return false
	}
	selectedModel, provider := m.resolveModel(modelID)
	client, ok := provider.(ContinuationClient)
	if !ok {
		return false
	}
	return client.SupportsContinuation(selectedModel)
}

// SupportsContinuationForRoute reports continuation support for an exact
// pre-resolved route.
func (m *Manager) SupportsContinuationForRoute(route ModelRoute) bool {
	if m == nil || strings.TrimSpace(route.ProviderID) == "" || strings.TrimSpace(route.SelectedModel) == "" {
		return false
	}
	provider := m.providers[route.ProviderID]
	client, ok := provider.(ContinuationClient)
	if !ok {
		return false
	}
	return client.SupportsContinuation(route.SelectedModel)
}

// ChatCompletionWithContinuation performs a continuation-aware chat completion
// routed to the provider selected for the model, applying the same request
// transforms as ChatCompletion. It returns an error if the resolved provider
// does not implement ContinuationClient; callers should check
// SupportsContinuation first and fall back to ChatCompletion otherwise.
func (m *Manager) ChatCompletionWithContinuation(ctx context.Context, continuationReq ContinuationRequest) (*ContinuationResponse, error) {
	req := continuationReq.Request
	requestedModel := strings.TrimSpace(req.Model)
	selectedModel, provider := m.resolveModel(req.Model)
	if provider == nil {
		return nil, fmt.Errorf("no provider configured for model %s", req.Model)
	}
	return m.chatCompletionWithContinuationResolved(ctx, continuationReq, requestedModel, selectedModel, provider)
}

// ChatCompletionWithContinuationForRoute dispatches a continuation-aware turn
// only if the current authoritative route still matches the governed route.
func (m *Manager) ChatCompletionWithContinuationForRoute(ctx context.Context, continuationReq ContinuationRequest, expected ModelRoute) (*ContinuationResponse, error) {
	req := continuationReq.Request
	selectedModel, provider := m.resolveModel(req.Model)
	if provider == nil {
		return nil, fmt.Errorf("no provider configured for model %s", req.Model)
	}
	if !routeMatchesRequest(req.Model, selectedModel, provider.ID(), expected) {
		return nil, fmt.Errorf("model route changed before dispatch")
	}
	return m.chatCompletionWithContinuationResolved(ctx, continuationReq, strings.TrimSpace(req.Model), selectedModel, provider)
}

func (m *Manager) chatCompletionWithContinuationResolved(ctx context.Context, continuationReq ContinuationRequest, requestedModel, selectedModel string, provider Provider) (*ContinuationResponse, error) {
	req := continuationReq.Request
	client, ok := provider.(ContinuationClient)
	if !ok {
		return nil, fmt.Errorf("provider %s does not support continuation", provider.ID())
	}
	req.Model = selectedModel
	req = m.applyFallbackChain(req, selectedModel, provider.ID())
	req = applyProviderTransformsWithOptions(req, provider.ID(), m.providerTransformOptions(provider, selectedModel))
	req = m.applyPromptCache(req, provider.ID())
	req.Model = normalizeModelForProvider(req.Model, provider.ID())
	privacyRetry := false
	if provider.ID() == "openrouter" {
		req, privacyRetry = openRouterPrivacyRequest(req, m.privacyFallback)
		req = openRouterBYOKRequest(req, m.openRouterBYOK)
	}
	if err := validateOpenRouterLaunchDispatch(req, selectedModel, provider); err != nil {
		return nil, err
	}
	continuationReq.Request = req

	var (
		resp *ContinuationResponse
		err  error
	)
	for attempt := 0; ; attempt++ {
		resp, err = client.ChatCompletionWithContinuation(ctx, continuationReq)
		if err == nil || resp != nil || provider.ID() != "openrouter" || continuationReq.Request.RetryMode != RequestRetryDefault || attempt >= maxAffordableOutputRetries {
			break
		}
		affordable, ok := affordableOutputTokenLimit(err)
		if !ok {
			break
		}
		next, lowered := lowerRequestOutputLimit(continuationReq.Request, affordable)
		if !lowered {
			break
		}
		continuationReq.Request = next
	}
	if err != nil && resp == nil && continuationReq.Request.RetryMode == RequestRetryDefault && privacyRetry && shouldTryOpenRouterPrivacyFallback(err) {
		fallbackReq, ok := openRouterDataCollectionDenyRequest(continuationReq.Request)
		if ok {
			continuationReq.Request = fallbackReq
			resp, err = client.ChatCompletionWithContinuation(ctx, continuationReq)
		}
	}
	if err != nil {
		if resp != nil {
			stampChatResponseExecutionIdentity(resp.Response, requestedModel, selectedModel, provider.ID())
		}
		return resp, err
	}
	if resp == nil || resp.Response == nil {
		return nil, fmt.Errorf("empty continuation response for model %s", req.Model)
	}
	stampChatResponseExecutionIdentity(resp.Response, requestedModel, selectedModel, provider.ID())
	if len(resp.Response.Choices) == 0 {
		return resp, NoResponseChoicesError(req, resp.Response)
	}
	return resp, nil
}

// ChatCompletionStream performs a streaming chat completion
func (m *Manager) ChatCompletionStream(ctx context.Context, req ChatRequest) (<-chan StreamChunk, <-chan error) {
	requestedModel := strings.TrimSpace(req.Model)
	selectedModel, provider := m.resolveModel(req.Model)
	if provider == nil {
		chunkChan := make(chan StreamChunk)
		close(chunkChan)
		errChan := make(chan error, 1)
		errChan <- fmt.Errorf("no provider configured for model %s", req.Model)
		close(errChan)
		return chunkChan, errChan
	}
	return m.chatCompletionStreamResolved(ctx, req, requestedModel, selectedModel, provider)
}

// ChatCompletionStreamForRoute dispatches a streaming turn only if the current
// authoritative route still matches the governed route.
func (m *Manager) ChatCompletionStreamForRoute(ctx context.Context, req ChatRequest, expected ModelRoute) (<-chan StreamChunk, <-chan error) {
	requestedModel := strings.TrimSpace(req.Model)
	selectedModel, provider := m.resolveModel(req.Model)
	if provider == nil {
		chunkChan := make(chan StreamChunk)
		close(chunkChan)
		errChan := make(chan error, 1)
		errChan <- fmt.Errorf("no provider configured for model %s", req.Model)
		close(errChan)
		return chunkChan, errChan
	}
	if !routeMatchesRequest(req.Model, selectedModel, provider.ID(), expected) {
		chunkChan := make(chan StreamChunk)
		close(chunkChan)
		errChan := make(chan error, 1)
		errChan <- fmt.Errorf("model route changed before dispatch")
		close(errChan)
		return chunkChan, errChan
	}
	return m.chatCompletionStreamResolved(ctx, req, requestedModel, selectedModel, provider)
}

// chatCompletionStreamResolved dispatches a streaming turn for an already
// resolved model and provider.
func (m *Manager) chatCompletionStreamResolved(ctx context.Context, req ChatRequest, requestedModel, selectedModel string, provider Provider) (<-chan StreamChunk, <-chan error) {
	req.Model = selectedModel
	req = m.applyFallbackChain(req, selectedModel, provider.ID())
	req = applyProviderTransformsWithOptions(req, provider.ID(), m.providerTransformOptions(provider, selectedModel))
	req = m.applyPromptCache(req, provider.ID())
	req.Model = normalizeModelForProvider(req.Model, provider.ID())
	if err := validateOpenRouterLaunchDispatch(req, selectedModel, provider); err != nil {
		chunkChan := make(chan StreamChunk)
		close(chunkChan)
		errChan := make(chan error, 1)
		errChan <- err
		close(errChan)
		return chunkChan, errChan
	}
	if provider.ID() != "openrouter" {
		chunks, errs := provider.ChatCompletionStream(ctx, req)
		return stampStreamChunks(ctx, chunks, errs, requestedModel, selectedModel, provider.ID())
	}
	privacyRetry := false
	if provider.ID() == "openrouter" {
		req, privacyRetry = openRouterPrivacyRequest(req, m.privacyFallback)
		req = openRouterBYOKRequest(req, m.openRouterBYOK)
	}
	return chatCompletionStreamWithAffordableOutputRetry(ctx, provider, req, privacyRetry, requestedModel, selectedModel)
}

// chatCompletionStreamWithAffordableOutputRetry retries only a provider
// rejection that arrives before the first stream chunk. Once any content,
// reasoning, usage, or tool-call delta has been observed, replaying the request
// could duplicate externally visible work and the original error is final.
func chatCompletionStreamWithAffordableOutputRetry(ctx context.Context, provider Provider, req ChatRequest, privacyRetry bool, requestedModel, selectedModel string) (<-chan StreamChunk, <-chan error) {
	chunksOut := make(chan StreamChunk, 10)
	errorsOut := make(chan error, 1)

	go func() {
		defer close(chunksOut)
		defer close(errorsOut)

		privacyFallbackAttempted := false
		for attempt := 0; ; attempt++ {
			chunks, errStream := provider.ChatCompletionStream(ctx, req)
			sawChunk := false
			var terminalErr error
			for chunks != nil || errStream != nil {
				select {
				case <-ctx.Done():
					if terminalErr != nil {
						errorsOut <- errors.Join(ctx.Err(), terminalErr)
					} else {
						errorsOut <- ctx.Err()
					}
					return
				case chunk, ok := <-chunks:
					if !ok {
						chunks = nil
						continue
					}
					sawChunk = true
					stampStreamChunkExecutionIdentity(&chunk, requestedModel, selectedModel, provider.ID())
					select {
					case chunksOut <- chunk:
					case <-ctx.Done():
						errorsOut <- ctx.Err()
						return
					}
				case err, ok := <-errStream:
					if !ok {
						errStream = nil
						continue
					}
					if err != nil {
						terminalErr = err
					}
				}
			}

			if terminalErr == nil {
				return
			}
			if req.RetryMode != RequestRetryDefault {
				errorsOut <- terminalErr
				return
			}
			if !sawChunk && privacyRetry && !privacyFallbackAttempted && shouldTryOpenRouterPrivacyFallback(terminalErr) {
				if next, ok := openRouterDataCollectionDenyRequest(req); ok {
					req = next
					privacyFallbackAttempted = true
					continue
				}
			}
			if sawChunk || attempt >= maxAffordableOutputRetries {
				errorsOut <- terminalErr
				return
			}
			affordable, ok := affordableOutputTokenLimit(terminalErr)
			if !ok {
				errorsOut <- terminalErr
				return
			}
			next, lowered := lowerRequestOutputLimit(req, affordable)
			if !lowered {
				errorsOut <- terminalErr
				return
			}
			req = next
		}
	}()

	return chunksOut, errorsOut
}

func (m *Manager) applyFallbackChain(req ChatRequest, selectedModel, providerID string) ChatRequest {
	if m == nil || m.config == nil || providerID != "openrouter" || len(req.Models) > 0 || requestDisablesFallbacks(req) {
		return req
	}

	chain := m.config.Models.FallbackChains[strings.TrimSpace(selectedModel)]
	if len(chain) == 0 {
		return req
	}

	seen := make(map[string]struct{}, len(chain)+1)
	models := make([]string, 0, len(chain)+1)
	add := func(modelID string) {
		const maxOpenRouterFallbackModels = 3
		if len(models) >= maxOpenRouterFallbackModels {
			return
		}
		modelID = strings.TrimSpace(modelID)
		if modelID == "" {
			return
		}
		if _, ok := seen[modelID]; ok {
			return
		}
		seen[modelID] = struct{}{}
		models = append(models, modelID)
	}
	add(selectedModel)
	for _, modelID := range chain {
		add(modelID)
	}
	if len(models) <= 1 {
		return req
	}

	req.Models = models
	if req.Provider == nil {
		req.Provider = map[string]any{}
	}
	if _, ok := req.Provider["allow_fallbacks"]; !ok {
		req.Provider["allow_fallbacks"] = true
	}
	return req
}

func requestDisablesFallbacks(req ChatRequest) bool {
	allowFallbacks, present := req.Provider["allow_fallbacks"]
	if !present {
		return false
	}
	enabled, ok := allowFallbacks.(bool)
	return ok && !enabled
}

func applyProviderTransformsWithOptions(req ChatRequest, providerID string, opts providerTransformOptions) ChatRequest {
	req = normalizeProviderChatRequestWithOptions(req, providerID, opts)
	if providerID == "openrouter" && len(req.Transforms) == 0 {
		req.Transforms = []string{"middle-out"}
	}
	return req
}

func (m *Manager) providerTransformOptions(provider Provider, selectedModel string) providerTransformOptions {
	return providerTransformOptions{
		PreserveReasoningMessages: providerSupportsParameter(provider, selectedModel, "reasoning_content"),
	}
}

func providerSupportsParameter(provider Provider, selectedModel, parameter string) bool {
	if provider == nil {
		return false
	}
	switch provider.ID() {
	case "openai_compatible", "litellm":
	default:
		return false
	}
	checker, ok := provider.(interface {
		supportsParameter(modelID, parameter string) bool
	})
	if !ok {
		return false
	}
	return checker.supportsParameter(selectedModel, parameter)
}

func (m *Manager) applyPromptCache(req ChatRequest, providerID string) ChatRequest {
	var cfg config.PromptCacheConfig
	if m != nil && m.config != nil {
		cfg = m.config.PromptCache
	}

	cache := req.PromptCache
	if cache != nil && cache.Disabled {
		return req
	}
	cacheEnabled := cache != nil && cache.Enabled
	if !cacheEnabled {
		if !cfg.Enabled {
			return req
		}
		if len(cfg.Providers) > 0 && !containsString(cfg.Providers, providerID) {
			return req
		}
		cache = &PromptCache{
			Enabled:        true,
			SystemMessages: cfg.SystemMessages,
			TailMessages:   cfg.TailMessages,
		}
		req.PromptCache = cache
		cacheEnabled = true
	}

	if !cacheEnabled {
		return req
	}
	copied := *cache
	cache = &copied
	if cache.TTL == "" {
		cache.TTL = m.promptCacheTTL(nil)
	}
	req.PromptCache = cache

	switch providerID {
	case "anthropic":
		// Explicit breakpoints (the system prompt, in the provider adapter, and
		// each marked stable prefix here) give a shared prefix a read point
		// that a varying question after it cannot invalidate. The automatic
		// top-level breakpoint caches the growing conversation tail.
		req.Messages = applyCacheBreakpoints(req.Messages, &CacheControl{Type: promptCacheControlType, TTL: cache.TTL})
		if _, claude5 := claudeRequestRules(normalizeModelForProvider(req.Model, "anthropic")); claude5 && req.CacheControl == nil {
			req.CacheControl = &CacheControl{Type: promptCacheControlType}
		}
	case "openrouter":
		// OpenRouter passes cache_control on content parts to the upstream
		// provider (openrouter.ai/docs/features/prompt-caching). Claude takes
		// up to four breakpoints and a 1-hour TTL, so the system prompt gets
		// one too. Gemini uses only the last breakpoint, with a fixed
		// 5-minute TTL, so it gets one plain breakpoint after the context.
		marker := &CacheControl{Type: promptCacheControlType}
		if strings.HasPrefix(req.Model, "anthropic/") {
			marker.TTL = cache.TTL
			req.Messages = applyLeadingSystemCacheBreakpoint(req.Messages, marker)
		}
		req.Messages = applyCacheBreakpoints(req.Messages, marker)
		if cache.SystemMessages > 0 || cache.TailMessages > 0 {
			req.Messages = applyOpenAICompatiblePromptCache(req.Messages, cache)
		}
	case "openai_compatible", "litellm":
		req.Messages = applyCacheBreakpoints(req.Messages, &CacheControl{Type: promptCacheControlType})
		if cache.SystemMessages > 0 || cache.TailMessages > 0 {
			req.Messages = applyOpenAICompatiblePromptCache(req.Messages, cache)
		}
	case "openai":
		// OpenAI caches long prefixes on its own; the key routes requests
		// that share a prefix to the same cache.
		if req.PromptCacheKey == "" {
			req.PromptCacheKey = strings.TrimSpace(cfg.Key)
		}
		if req.PromptCacheKey == "" {
			req.PromptCacheKey = stablePrefixCacheKey(req.Model, req.Messages)
		}
		if openAIExplicitCacheBreakpoints(req.Model) {
			req.Messages = applyOpenAICacheBreakpoints(req.Messages)
		}
		if req.PromptCacheRetention == "" {
			switch retention := strings.TrimSpace(cfg.Retention); retention {
			case "5m", "1h":
				// Anthropic lifetimes; OpenAI keeps its default.
			default:
				req.PromptCacheRetention = retention
			}
		}
	}

	return req
}

// promptCacheTTL returns the Anthropic lifetime for explicit cache
// breakpoints: "1h" when prompt_cache.retention asks for 1h or 24h, otherwise
// "" (the 5-minute default).
func (m *Manager) promptCacheTTL(req *ChatRequest) string {
	if req != nil && req.PromptCache != nil && req.PromptCache.TTL != "" {
		return req.PromptCache.TTL
	}
	if m == nil || m.config == nil {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(m.config.PromptCache.Retention)) {
	case "1h", "24h":
		return "1h"
	}
	return ""
}

func containsString(values []string, target string) bool {
	if len(values) == 0 {
		return false
	}
	target = strings.TrimSpace(target)
	for _, value := range values {
		if strings.TrimSpace(value) == target {
			return true
		}
	}
	return false
}

func (m *Manager) providerForModel(modelID string) Provider {
	_, provider := m.resolveModel(modelID)
	return provider
}

func (m *Manager) resolveModel(modelID string) (string, Provider) {
	if m == nil {
		return modelID, nil
	}
	requested := strings.TrimSpace(modelID)
	if requested == "" {
		return modelID, nil
	}

	providerID, routed := m.providerIDFromRouting(requested)
	reason := ""
	if routed {
		reason = "config"
	}

	selected := requested
	decision := &RoutingDecision{
		RequestedModel: requested,
		SelectedModel:  selected,
		Reason:         reason,
	}
	if m.routingHooks != nil {
		decision = m.routingHooks.Apply(decision)
		if decision != nil && strings.TrimSpace(decision.SelectedModel) != "" {
			selected = decision.SelectedModel
		}
	}

	if selected != requested {
		providerID, _ = m.providerIDFromRouting(selected)
	}

	return selected, m.providerFromIDOrFallback(providerID, selected)
}

func (m *Manager) providerIDFromRouting(modelID string) (string, bool) {
	if providerID, _, ok := m.explicitProviderQualifiedModel(modelID); ok {
		return providerID, true
	}
	if m.config == nil {
		return "", false
	}
	bestPrefix := ""
	bestProviderID := ""
	found := false
	for prefix, providerID := range m.config.Providers.ModelRouting {
		if strings.HasPrefix(modelID, prefix) && (!found || len(prefix) > len(bestPrefix)) {
			bestPrefix, bestProviderID, found = prefix, providerID, true
		}
	}
	return bestProviderID, found
}

// catalogOwnerForModel returns the provider ID the aggregated catalog
// recorded as modelID's source (see Initialize/RefreshProviderCatalog), or
// "" if modelID is not literally known to the catalog. Unlike
// providerFromIDOrFallback's last-resort guess (the alphabetically-first
// configured provider when nothing else decides), this is ground truth: it
// names the provider that actually advertised this exact model ID.
// providerFromIDOrFallback prefers it over that guess -- but only after an
// explicit provider prefix, a configured routing rule, and
// config.Models.DefaultProvider have all had a chance to apply, so a
// deliberately configured default still wins a same-ID catalog collision
// across providers (see
// TestCanonicalMetadataLookupRejectsCrossProviderCatalogCollision). This is
// the root cause of a codex-mode regression where a config-role model
// genuinely owned by, e.g., openrouter both hard-failed startup validation
// and, had it passed, would have dispatched through whichever other
// configured provider happened to sort first.
func (m *Manager) catalogOwnerForModel(modelID string) string {
	m.catalogMu.RLock()
	defer m.catalogMu.RUnlock()
	return m.modelProviders[modelID]
}

func (m *Manager) explicitProviderQualifiedModel(modelID string) (providerID, upstreamModelID string, ok bool) {
	if m == nil {
		return "", "", false
	}
	providerID, upstreamModelID, ok = strings.Cut(strings.TrimSpace(modelID), "/")
	providerID = strings.TrimSpace(providerID)
	upstreamModelID = strings.TrimSpace(upstreamModelID)
	if !ok || providerID == "" || upstreamModelID == "" {
		return "", "", false
	}
	if _, configured := m.providers[providerID]; !configured {
		return "", "", false
	}
	return providerID, upstreamModelID, true
}

// providerFromIDOrFallback resolves a provider in priority order: an
// already-decided providerID (explicit prefix or routing rule), then
// config.Models.DefaultProvider, then -- new -- the provider the
// aggregated catalog actually recorded as modelID's owner (see
// catalogOwnerForModel), and only then an arbitrary configured provider.
// Ground truth beats a guess: without the catalog-owner tier, a model
// belonging to a non-default provider fell through to whichever provider
// happened to sort first in providerOrder, silently dispatching to a
// provider that never advertised it.
func (m *Manager) providerFromIDOrFallback(providerID, modelID string) Provider {
	if providerID != "" {
		if provider, ok := m.providers[providerID]; ok {
			return provider
		}
	}

	if m.config != nil {
		if providerID := m.config.Models.DefaultProvider; providerID != "" {
			if provider, ok := m.providers[providerID]; ok {
				return provider
			}
		}
	}

	if ownerID := m.catalogOwnerForModel(modelID); ownerID != "" {
		if provider, ok := m.providers[ownerID]; ok {
			return provider
		}
	}

	for _, providerID := range m.providerOrder {
		if provider, ok := m.providers[providerID]; ok {
			return provider
		}
	}

	for _, provider := range m.providers {
		return provider
	}

	return nil
}

// GetPlanningModel returns the configured planning model
func (m *Manager) GetPlanningModel() string {
	return m.config.Models.Planning
}

// GetExecutionModel returns the configured execution model
func (m *Manager) GetExecutionModel() string {
	return m.config.Models.Execution
}

// GetReviewModel returns the configured review model
func (m *Manager) GetReviewModel() string {
	return m.config.Models.Review
}

// GetPricing returns pricing information for a model
func (m *Manager) GetPricing(modelID string) (*ModelPricing, error) {
	pricing, _, err := m.GetPricingWithProvider(modelID)
	return pricing, err
}

// GetPricingWithProvider returns pricing information for a model along with
// the ID of the provider that serves it, resolved in a single lookup.
func (m *Manager) GetPricingWithProvider(modelID string) (*ModelPricing, string, error) {
	pricing, providerID, _, err := m.pricingLookup(modelID)
	return pricing, providerID, err
}

// pricingLookup resolves modelID once (including routing hooks) and returns
// validated pricing, the serving provider ID, and the actual selected model ID.
func (m *Manager) pricingLookup(modelID string) (*ModelPricing, string, string, error) {
	selected, provider := m.resolveModel(modelID)
	info, providerID, _, err := m.lookupModelInfoResolved(selected, provider, modelID)
	if err != nil {
		return nil, providerID, "", err
	}
	if info == nil {
		return nil, providerID, "", fmt.Errorf("model pricing unavailable for %s", modelID)
	}
	pricing := info.Pricing
	if !finiteNonNegative(pricing.Prompt) || !finiteNonNegative(pricing.Completion) ||
		(!info.PricingKnown && (pricing.Prompt == 0 || pricing.Completion == 0)) {
		return nil, providerID, "", fmt.Errorf("model pricing unavailable for %s: prices must be finite, non-negative, and explicitly known when zero", modelID)
	}
	actual := info.ID
	if actual == "" {
		actual = selected
	}
	return &info.Pricing, providerID, actual, nil
}

func (m *Manager) ensureConfiguredModels() error {
	if len(m.catalog) == 0 {
		return fmt.Errorf("no models discovered from configured providers")
	}

	var warnings []string

	if warning, err := m.ensureModel("planning"); err != nil {
		return fmt.Errorf("planning model: %w", err)
	} else if warning != "" {
		warnings = append(warnings, warning)
	}

	if warning, err := m.ensureModel("execution"); err != nil {
		return fmt.Errorf("execution model: %w", err)
	} else if warning != "" {
		warnings = append(warnings, warning)
	}

	if warning, err := m.ensureModel("review"); err != nil {
		return fmt.Errorf("review model: %w", err)
	} else if warning != "" {
		warnings = append(warnings, warning)
	}

	for _, warning := range warnings {
		fmt.Fprintf(os.Stderr, "Warning: %s\n", warning)
	}
	return nil
}

// roleBuiltInDefaultModel returns the compiled-in default model ID for role,
// used by ensureModel to tell an implicit default (never explicitly
// configured, or still sitting at the value config.DefaultConfig() baked in)
// from an explicit request. This is the same "value equals the built-in
// default" idiom applyStartupModelOverride already uses to detect whether
// -m has overridden a role.
func roleBuiltInDefaultModel(role string) string {
	switch role {
	case "planning":
		return config.DefaultPlanningModel
	case "execution":
		return config.DefaultExecutionModel
	case "review":
		return config.DefaultReviewModel
	default:
		return ""
	}
}

func (m *Manager) ensureModel(role string) (string, error) {
	var field *string
	switch role {
	case "planning":
		field = &m.config.Models.Planning
	case "execution":
		field = &m.config.Models.Execution
	case "review":
		field = &m.config.Models.Review
	default:
		return "", nil
	}

	if *field != "" && m.modelAvailable(*field) {
		return "", nil
	}

	requested := *field
	// An explicitly requested model -- via -m/--model (which sets the
	// execution role) or a config role set to anything other than its
	// compiled-in default -- must never be silently replaced with a
	// different model or provider (H1). Only an implicit default (unset, or
	// still at its built-in value) may fall back automatically, and it must
	// say so loudly via the returned warning.
	if requested != "" && requested != roleBuiltInDefaultModel(role) {
		return "", m.unresolvedModelError(role, requested)
	}

	fallback, ok := m.selectFallbackModel()
	if !ok {
		if requested == "" {
			return "", fmt.Errorf("no available models to configure %s role", role)
		}
		return "", fmt.Errorf("%s model %q not found and no fallback models available", role, requested)
	}

	*field = fallback

	if requested == "" {
		return fmt.Sprintf("%s model not configured; defaulting to %s", role, fallback), nil
	}
	return fmt.Sprintf("%s model %q (built-in default) not found; defaulting to %s", role, requested, fallback), nil
}

// unresolvedModelError reports that an explicitly requested model could not
// be resolved against any configured provider's catalog (H1). It names
// close matches from the aggregated catalog when any are within a
// reasonable edit distance, so the caller has something actionable instead
// of only a failure.
func (m *Manager) unresolvedModelError(role, requested string) error {
	matches := m.closestModelMatches(requested, maxModelSuggestions)
	if len(matches) == 0 {
		return fmt.Errorf("%s model %q not found in any configured provider's catalog; no similar model IDs were found -- check the model ID and configured providers (see `buckley models list`)", role, requested)
	}
	return fmt.Errorf("%s model %q not found in any configured provider's catalog; did you mean one of: %s", role, requested, strings.Join(matches, ", "))
}

func (m *Manager) selectFallbackModel() (string, bool) {
	var providersToTry []string
	if m.config.Models.DefaultProvider != "" {
		providersToTry = append(providersToTry, m.config.Models.DefaultProvider)
	}
	providersToTry = append(providersToTry, m.providerOrder...)

	seen := make(map[string]bool)
	for _, providerID := range providersToTry {
		if providerID == "" || seen[providerID] {
			continue
		}
		seen[providerID] = true

		if modelID, ok := m.firstModelForProvider(providerID); ok {
			return modelID, true
		}
	}

	m.catalogMu.RLock()
	defer m.catalogMu.RUnlock()
	for _, models := range m.providerModels {
		if len(models) > 0 {
			return models[0], true
		}
	}

	for modelID := range m.catalog {
		return modelID, true
	}

	return "", false
}

func (m *Manager) firstModelForProvider(providerID string) (string, bool) {
	m.catalogMu.RLock()
	defer m.catalogMu.RUnlock()
	models := m.providerModels[providerID]
	if len(models) == 0 {
		return "", false
	}
	return models[0], true
}

// modelAvailable reports whether modelID resolves to a model any configured
// provider's catalog actually advertises. The aggregated catalog
// (m.catalog) is built only from the catalogs of providers in m.providers
// (see Initialize), so a literal hit there is, by construction, already
// known to a configured provider; no further per-provider ownership check
// is needed or safe to add. A codex-mode regression did add one: it gated
// this literal-catalog check on providerForModel's guess of a default
// provider (e.g. the alphabetically-first configured provider when no
// prefix or routing rule decisively named one), which wrongly reported a
// role model unavailable when it was genuinely owned by a *different*
// configured provider (e.g. planning pinned to an OpenRouter model while
// codex sorted first). modelKnownToCatalog below intentionally does not
// take a providerID.
//
// A routing hook can also resolve modelID (an alias, e.g. a role-neutral
// name a caller pins before a provider is known) to a different, real
// catalog model ID at dispatch time; when that hook-resolved model is
// known, modelID is genuinely dispatchable even though it never appears in
// the catalog literally, so it is checked too before reporting modelID
// unavailable (H1: an alias with a working route must not be confused with
// a model that cannot resolve at all).
func (m *Manager) modelAvailable(modelID string) bool {
	if m.modelKnownToCatalog(modelID) {
		return true
	}

	selected, selectedProvider := m.resolveModel(modelID)
	if selected == "" || selected == modelID || selectedProvider == nil {
		return false
	}
	return m.modelKnownToCatalog(selected)
}

// modelKnownToCatalog reports whether modelID appears in the aggregated
// catalog. It is a direct, read-only literal membership check: it must
// never resolve routing (ProviderIDForModel/resolveModel) or invoke
// routing hooks, which could reroute the model being checked.
func (m *Manager) modelKnownToCatalog(modelID string) bool {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return false
	}
	m.catalogMu.RLock()
	defer m.catalogMu.RUnlock()
	if _, found := m.catalog[modelID]; found {
		return true
	}
	if _, upstreamModelID, ok := m.explicitProviderQualifiedModel(modelID); ok {
		_, found := m.catalog[upstreamModelID]
		return found
	}
	if strings.Contains(modelID, "/") {
		return false
	}
	for knownModelID := range m.catalog {
		if strings.HasSuffix(knownModelID, "/"+modelID) {
			return true
		}
	}
	return false
}

// GetContextLength returns the context length for a model
func (m *Manager) GetContextLength(modelID string) (int, error) {
	info, err := m.GetModelInfo(modelID)
	if err != nil {
		return 0, err
	}
	return info.ContextLength, nil
}

// GetContextLengthForRoute returns the context length for an already-selected
// provider/model route without re-running routing hooks.
func (m *Manager) GetContextLengthForRoute(route ModelRoute) (int, error) {
	providerID := strings.TrimSpace(route.ProviderID)
	selectedModel := strings.TrimSpace(route.SelectedModel)
	if m == nil {
		return 0, fmt.Errorf("model manager unavailable")
	}
	if providerID == "" || selectedModel == "" {
		return 0, fmt.Errorf("malformed model route: provider=%q selected_model=%q", providerID, selectedModel)
	}
	info, _, err := m.modelCapabilityInfoForRoute(route)
	if err != nil {
		return 0, fmt.Errorf("context length unavailable for route provider=%q selected_model=%q: %w", providerID, selectedModel, err)
	}
	return info.ContextLength, nil
}

// CalculateCost estimates the cost of an API call. Cache reads and writes are
// charged at the model's cache prices when it has them; otherwise every input
// token is charged at the input price.
func (m *Manager) CalculateCost(modelID string, usage Usage) (float64, error) {
	catalog, providerID, actualModelID, err := m.pricingLookup(modelID)
	if err != nil {
		return 0, err
	}
	if reported, ok := reportedOpenRouterCost(providerID, usage); ok {
		return reported, nil
	}
	pricing := tieredPricing(actualModelID, providerID, *catalog, usage.PromptTokens)
	reads := 0
	if usage.PromptTokensDetails != nil {
		reads = usage.PromptTokensDetails.CachedTokens
	}
	readPrice := pricing.CacheRead
	if readPrice == 0 {
		readPrice = pricing.Prompt
	}
	shortWritePrice, longWritePrice := pricing.CacheWrite, pricing.CacheWrite1h
	if shortWritePrice == 0 {
		shortWritePrice = pricing.Prompt
	}
	if longWritePrice == 0 {
		longWritePrice = shortWritePrice
	}
	writes := usage.CacheWrites()
	plain := max(0, usage.PromptTokens-reads-writes)
	shortWrites := max(0, writes-usage.CacheWrite1hTokens)
	return (float64(plain)*pricing.Prompt +
		float64(reads)*readPrice +
		float64(shortWrites)*shortWritePrice +
		float64(usage.CacheWrite1hTokens)*longWritePrice +
		float64(usage.CompletionTokens)*pricing.Completion) / 1_000_000, nil
}

// CalculateCostFromTokens calculates cost from token counts
func (m *Manager) CalculateCostFromTokens(modelID string, promptTokens, completionTokens int) (float64, error) {
	pricing, err := m.GetPricing(modelID)
	if err != nil {
		return 0, err
	}

	promptCost := (float64(promptTokens) / 1_000_000) * pricing.Prompt
	completionCost := (float64(completionTokens) / 1_000_000) * pricing.Completion

	return promptCost + completionCost, nil
}

// SupportsVision checks if a model supports vision/image inputs
func (m *Manager) SupportsVision(modelID string) bool {
	info, err := m.GetModelInfo(modelID)
	if err != nil {
		return false
	}

	return modalityAcceptsImageInput(info.Architecture.Modality)
}

// modalityAcceptsImageInput reports whether an architecture modality string
// advertises image input. For "input->output" forms only the input side is
// inspected, so output-only forms such as "text->image" do not qualify.
func modalityAcceptsImageInput(modality string) bool {
	modality = strings.ToLower(strings.TrimSpace(modality))
	if modality == "" {
		return false
	}
	if modality == "multimodal" {
		return true
	}
	inputs := modality
	if idx := strings.Index(modality, "->"); idx >= 0 {
		inputs = modality[:idx]
	}
	for _, token := range strings.Split(inputs, "+") {
		if strings.TrimSpace(token) == "image" {
			return true
		}
	}
	return false
}

// SupportsReasoning checks if a model supports reasoning parameter
func (m *Manager) SupportsReasoning(modelID string) bool {
	return m.ResolveReasoningCapability(modelID).Supported()
}

// SupportsReasoningForRoute reports reasoning support for an exact
// pre-resolved route.
func (m *Manager) SupportsReasoningForRoute(route ModelRoute) bool {
	return m.ResolveReasoningCapabilityForRoute(route).Supported()
}

// SupportsTools checks if a model supports function/tool calling
func (m *Manager) SupportsTools(modelID string) bool {
	return m.SupportsParameter(modelID, "tools") || m.SupportsParameter(modelID, "functions")
}

// SupportsParameter reports whether the provider catalog advertises a request
// field for this model. Provider-specific optional fields must be gated by this
// method so a model that supports tools is not assumed to support every tool
// control field.
func (m *Manager) SupportsParameter(modelID, parameter string) bool {
	return m.ResolveParameterCapability(modelID, parameter).Supported()
}

// SupportsParameterForRoute reports selected-route parameter support without
// falling back to the requested alias.
func (m *Manager) SupportsParameterForRoute(route ModelRoute, parameter string) bool {
	return m.ResolveParameterCapabilityForRoute(route, parameter).Supported()
}

// GetVisionFallbackModel returns a fallback model for vision tasks
func (m *Manager) GetVisionFallbackModel() string {
	// Get configured vision fallback models
	fallbacks := m.config.Models.VisionFallback

	// If no fallbacks configured, use defaults
	if len(fallbacks) == 0 {
		fallbacks = []string{
			"openai/gpt-6-luna",
			"google/gemini-4-hydrogen",
		}
	}

	// Return first available model
	for _, modelID := range fallbacks {
		if m.modelAvailable(modelID) {
			return modelID
		}
	}

	// Return first preference even if not validated
	return fallbacks[0]
}

func (m *Manager) modelInfoCandidatesForProvider(providerID, modelID string) []string {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return nil
	}

	seen := map[string]struct{}{}
	candidates := make([]string, 0, 4)
	add := func(candidate string) {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" {
			return
		}
		if _, ok := seen[candidate]; ok {
			return
		}
		seen[candidate] = struct{}{}
		candidates = append(candidates, candidate)
	}

	add(modelID)
	if _, upstreamModelID, ok := m.explicitProviderQualifiedModel(modelID); ok {
		add(upstreamModelID)
		return candidates
	}
	if strings.Contains(modelID, "/") {
		return candidates
	}

	if providerID != "" {
		add(providerID + "/" + modelID)
	}

	m.catalogMu.RLock()
	defer m.catalogMu.RUnlock()
	for knownModelID := range m.catalog {
		if strings.HasSuffix(knownModelID, "/"+modelID) {
			add(knownModelID)
		}
	}

	return candidates
}

// DescribeImage uses a vision model to describe an image
func (m *Manager) DescribeImage(ctx context.Context, imageURL string) (string, error) {
	visionModel := m.GetVisionFallbackModel()

	// Create multimodal message
	req := ChatRequest{
		Model: visionModel,
		Messages: []Message{
			{
				Role: "user",
				Content: []ContentPart{
					{
						Type: "text",
						Text: "Describe this image in great detail. Include all visible elements, text, UI components, colors, layouts, and any other visual information that would be important for understanding the image completely. Be precise and comprehensive.",
					},
					{
						Type: "image_url",
						ImageURL: &ImageURL{
							URL:    imageURL,
							Detail: "high",
						},
					},
				},
			},
		},
		Temperature: 0.3, // Lower temperature for more consistent descriptions
		MaxTokens:   2000,
	}

	resp, err := m.ChatCompletion(ctx, req)
	if err != nil {
		return "", fmt.Errorf("vision fallback failed: %w", err)
	}

	if len(resp.Choices) == 0 {
		return "", fmt.Errorf("no response from vision model")
	}

	// Extract text content from response
	return ExtractTextContent(resp.Choices[0].Message.Content)
}

// ExtractTextContent extracts plain text from message content, handling both string and multimodal formats.
func ExtractTextContent(content any) (string, error) {
	switch v := content.(type) {
	case nil:
		return "", nil
	case string:
		return v, nil
	case []ContentPart:
		if text := extractTextFromContentParts(v); text != "" {
			return text, nil
		}
	case []any:
		// Try to extract text from content parts
		var textParts []string
		for _, part := range v {
			switch partVal := part.(type) {
			case map[string]any:
				if text := extractTextFromMap(partVal); text != "" {
					textParts = append(textParts, text)
				}
			case ContentPart:
				if text := extractTextFromContentParts([]ContentPart{partVal}); text != "" {
					textParts = append(textParts, text)
				}
			}
		}
		if len(textParts) > 0 {
			return strings.Join(textParts, "\n"), nil
		}
	case map[string]any:
		if text := extractTextFromMap(v); text != "" {
			return text, nil
		}
	}

	return "", fmt.Errorf("unexpected content format: %T", content)
}

func extractTextFromContentParts(parts []ContentPart) string {
	var textParts []string
	for _, part := range parts {
		if strings.TrimSpace(part.Type) == "text" && part.Text != "" {
			textParts = append(textParts, part.Text)
		}
	}
	return strings.Join(textParts, "\n")
}

func extractTextFromMap(part map[string]any) string {
	if part == nil {
		return ""
	}
	if text := extractTextValue(part["text"]); text != "" {
		return text
	}
	if text := extractTextValue(part["content"]); text != "" {
		return text
	}
	if text := extractTextValue(part["value"]); text != "" {
		return text
	}
	if text := extractTextValue(part["output_text"]); text != "" {
		return text
	}
	return ""
}

func extractTextValue(raw any) string {
	switch v := raw.(type) {
	case string:
		return v
	case map[string]any:
		if text := extractTextValue(v["text"]); text != "" {
			return text
		}
		if text := extractTextValue(v["content"]); text != "" {
			return text
		}
		if text := extractTextValue(v["value"]); text != "" {
			return text
		}
	}
	return ""
}

// ExtractTextContentOrEmpty extracts plain text from message content, returning empty string on error.
func ExtractTextContentOrEmpty(content any) string {
	text, _ := ExtractTextContent(content)
	return text
}

// thinkTagPattern matches <think>...</think> blocks in model output.
// Kimi K2 and other reasoning models embed thinking in these tags.
var thinkTagPattern = regexp.MustCompile(`(?s)<think>(.*?)</think>`)

// ExtractThinkingContent extracts thinking/reasoning text from message content parts.
func ExtractThinkingContent(text string) (thinking string, content string) {
	matches := thinkTagPattern.FindAllStringSubmatch(text, -1)
	openStart := strings.Index(strings.ToLower(text), "<think>")
	if len(matches) == 0 {
		if openStart >= 0 {
			return strings.TrimSpace(text[openStart+len("<think>"):]), strings.TrimSpace(text[:openStart])
		}
		return "", text
	}

	// Collect all thinking blocks
	var thinkingParts []string
	for _, match := range matches {
		if len(match) > 1 {
			thinkingParts = append(thinkingParts, strings.TrimSpace(match[1]))
		}
	}

	// Remove thinking tags from content
	content = thinkTagPattern.ReplaceAllString(text, "")
	if openStart := strings.Index(strings.ToLower(content), "<think>"); openStart >= 0 {
		thinkingParts = append(thinkingParts, strings.TrimSpace(content[openStart+len("<think>"):]))
		content = content[:openStart]
	}
	content = strings.TrimSpace(content)

	thinking = strings.Join(thinkingParts, "\n\n")
	return thinking, content
}
