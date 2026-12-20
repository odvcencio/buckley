package server

import (
	"context"
	"sync"
	"testing"

	acppb "m31labs.dev/buckley/pkg/acp/proto"
	"github.com/stretchr/testify/require"
)

func TestCreateSessionConcurrent(t *testing.T) {
	srv, _ := newTestServer(t)
	const count = 100
	var wg sync.WaitGroup
	ids := make(chan string, count)
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sess, err := srv.CreateSession(context.Background(), &acppb.CreateSessionRequest{AgentId: "agent-1"})
			if err != nil {
				t.Errorf("CreateSession failed: %v", err)
				return
			}
			ids <- sess.SessionId
		}()
	}
	wg.Wait()
	close(ids)

	srv.sessionsMux.RLock()
	defer srv.sessionsMux.RUnlock()
	require.Len(t, srv.sessions, count)
	for id := range ids {
		require.Contains(t, srv.sessions, id)
	}
}

func TestCreateSessionConcurrentNilMap(t *testing.T) {
	srv, _ := newTestServer(t)
	srv.sessionsMux.Lock()
	srv.sessions = nil
	srv.sessionsMux.Unlock()

	const count = 25
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := srv.CreateSession(context.Background(), &acppb.CreateSessionRequest{AgentId: "agent-1"}); err != nil {
				t.Errorf("CreateSession failed: %v", err)
			}
		}()
	}
	wg.Wait()
	srv.sessionsMux.RLock()
	defer srv.sessionsMux.RUnlock()
	require.Len(t, srv.sessions, count)
}

var _ = require.NoError

