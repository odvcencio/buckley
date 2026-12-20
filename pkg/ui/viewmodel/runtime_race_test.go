package viewmodel

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/telemetry"
)

func TestGetRuntimeStateConcurrentExpiredTouches(t *testing.T) {
	tracker := NewRuntimeStateTracker(nil)
	const sessionID = "race-test"

	update := func(i int, expiresAt time.Time) {
		tracker.handleEvent(telemetry.Event{
			Type:      telemetry.EventToolStarted,
			SessionID: sessionID,
			TaskID:    fmt.Sprintf("touch-%d", i%16),
			Timestamp: time.Now(),
			Data: map[string]any{
				"toolName":     "editor",
				"filePath":     fmt.Sprintf("file-%d", i%16),
				"operationType": "write",
				"expiresAt":    expiresAt,
			},
		})
	}
	update(0, time.Now().Add(-time.Second))

	var wg sync.WaitGroup
	for reader := 0; reader < 8; reader++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				tracker.GetRuntimeState(sessionID)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 500; i++ {
			expiresAt := time.Now().Add(-time.Second)
			if i%2 == 0 {
				expiresAt = time.Now().Add(time.Second)
			}
			update(i, expiresAt)
		}
	}()
	wg.Wait()
}
