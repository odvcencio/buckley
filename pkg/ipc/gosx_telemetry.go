package ipc

import (
	"context"
	"sync"

	"m31labs.dev/buckley/pkg/ipc/gosxui"
)

// SystemTelemetryProvider is an optional narrow port supplying cross-system
// Swarm, Eusocia (.eus), Arbiter (.arb), and host-isolation telemetry to
// Mission Control without coupling pkg/ipc to pkg/tool/builtin, pkg/eusocia,
// pkg/rules, or pkg/overlay.
type SystemTelemetryProvider interface {
	SystemPulse(ctx context.Context, projectRoot string) gosxui.SystemPulseView
	ListSwarms(ctx context.Context, limit int) ([]gosxui.SwarmSummaryView, error)
	InspectSwarm(ctx context.Context, swarmID string) (*gosxui.SwarmDetailView, error)
	ControlSwarm(ctx context.Context, swarmID, action, reason string) (string, error)
	ListEusociaPipelines(ctx context.Context, projectRoot string) ([]gosxui.EusociaPipelineView, []gosxui.EusociaHistoryRunView, error)
	CheckEusocia(ctx context.Context, projectRoot, source string) (gosxui.EusociaCheckResultView, error)
	ListArbiter(ctx context.Context, domainFilter string, limit int) ([]gosxui.ArbiterDomainView, []gosxui.ArbiterEventView, error)
	EvalArbiter(ctx context.Context, domain, factsJSON string) (gosxui.ArbiterEvalResultView, error)
}

var (
	systemTelemetryProvidersMu sync.RWMutex
	systemTelemetryProviders   = make(map[*Server]SystemTelemetryProvider)
)

// SetSystemTelemetryProvider attaches an optional porthole telemetry provider
// to the server. Passing nil clears any previously registered provider.
func (s *Server) SetSystemTelemetryProvider(provider SystemTelemetryProvider) {
	if s == nil {
		return
	}
	systemTelemetryProvidersMu.Lock()
	defer systemTelemetryProvidersMu.Unlock()
	if provider == nil {
		delete(systemTelemetryProviders, s)
		return
	}
	systemTelemetryProviders[s] = provider
}

func (s *Server) systemTelemetryProvider() SystemTelemetryProvider {
	if s == nil {
		return nil
	}
	systemTelemetryProvidersMu.RLock()
	defer systemTelemetryProvidersMu.RUnlock()
	return systemTelemetryProviders[s]
}
