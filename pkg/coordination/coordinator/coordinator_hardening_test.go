package coordinator

import (
	"context"
	"errors"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
	"m31labs.dev/buckley/pkg/coordination/events"
)

type failingAppendStore struct {
	err error
}

func (s failingAppendStore) Append(context.Context, string, []events.Event) error { return s.err }
func (s failingAppendStore) Read(context.Context, string, int64) ([]events.Event, error) {
	return nil, nil
}
func (s failingAppendStore) Subscribe(context.Context, string, events.EventHandler) (events.Subscription, error) {
	return nil, nil
}
func (s failingAppendStore) Snapshot(context.Context, string, int64, any) error { return nil }
func (s failingAppendStore) LoadSnapshot(context.Context, string) (any, int64, error) {
	return nil, 0, nil
}

func TestUnregisterAgentAppendFailurePreservesAgent(t *testing.T) {
	appendErr := errors.New("append failed")
	coord, err := NewCoordinator(DefaultConfig(), failingAppendStore{err: appendErr})
	require.NoError(t, err)
	coord.agents["agent-1"] = &AgentInfo{ID: "agent-1"}

	err = coord.UnregisterAgent(context.Background(), "agent-1", "test")
	require.ErrorIs(t, err, appendErr)
	agent, getErr := coord.GetAgent(context.Background(), "agent-1")
	require.NoError(t, getErr)
	require.Equal(t, "agent-1", agent.ID)
}

func TestRegisterAgentTokenGenerationFailureLeavesStateUntouched(t *testing.T) {
	store := events.NewInMemoryStore()
	coord, err := NewCoordinator(DefaultConfig(), store)
	require.NoError(t, err)

	original := tokenRandom
	tokenRandom = failingReader{}
	t.Cleanup(func() { tokenRandom = original })

	_, err = coord.RegisterAgent(context.Background(), &AgentInfo{ID: "agent-1"})
	require.Error(t, err)
	require.Empty(t, coord.agents)

	events, readErr := store.Read(context.Background(), "coordinator", 0)
	require.NoError(t, readErr)
	require.Empty(t, events)
}

func TestGenerateToken(t *testing.T) {
	token, err := generateToken()
	require.NoError(t, err)
	require.Regexp(t, regexp.MustCompile(`^[0-9a-f]{32}$`), token)
}

func TestGenerateTokenRandomFailure(t *testing.T) {
	original := tokenRandom
	tokenRandom = failingReader{}
	t.Cleanup(func() { tokenRandom = original })

	token, err := generateToken()
	require.Empty(t, token)
	require.Error(t, err)
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("entropy unavailable") }

var _ events.EventStore = failingAppendStore{}
