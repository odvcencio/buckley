package events

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInMemoryEventStore(t *testing.T) {
	store := NewInMemoryStore()
	ctx := context.Background()

	t.Run("append and read events", func(t *testing.T) {
		streamID := "test-stream"
		events := []Event{
			{
				StreamID:  streamID,
				Type:      "test.event",
				Version:   1,
				Data:      map[string]interface{}{"key": "value1"},
				Timestamp: time.Now(),
			},
			{
				StreamID:  streamID,
				Type:      "test.event",
				Version:   2,
				Data:      map[string]interface{}{"key": "value2"},
				Timestamp: time.Now(),
			},
		}

		err := store.Append(ctx, streamID, events)
		require.NoError(t, err)

		read, err := store.Read(ctx, streamID, 0)
		require.NoError(t, err)
		assert.Len(t, read, 2)
		assert.Equal(t, "value1", read[0].Data["key"])
		assert.Equal(t, "value2", read[1].Data["key"])
	})

	t.Run("read from specific version", func(t *testing.T) {
		streamID := "test-stream-2"
		events := []Event{
			{StreamID: streamID, Type: "test", Version: 1, Data: map[string]interface{}{"n": 1}, Timestamp: time.Now()},
			{StreamID: streamID, Type: "test", Version: 2, Data: map[string]interface{}{"n": 2}, Timestamp: time.Now()},
			{StreamID: streamID, Type: "test", Version: 3, Data: map[string]interface{}{"n": 3}, Timestamp: time.Now()},
		}

		err := store.Append(ctx, streamID, events)
		require.NoError(t, err)

		read, err := store.Read(ctx, streamID, 2)
		require.NoError(t, err)
		assert.Len(t, read, 1)
		assert.Equal(t, 3, read[0].Data["n"])
	})
}

func TestInMemoryEventStoreSubscriberCanReadDuringAppend(t *testing.T) {
	store := NewInMemoryStore()
	ctx := context.Background()
	readResult := make(chan []Event, 1)
	subscription, err := store.Subscribe(ctx, "test-stream", func(ctx context.Context, event Event) error {
		events, err := store.Read(ctx, "test-stream", 0)
		if err != nil {
			return err
		}
		readResult <- events
		return nil
	})
	require.NoError(t, err)
	defer subscription.Unsubscribe()

	appendResult := make(chan error, 1)
	go func() {
		appendResult <- store.Append(ctx, "test-stream", []Event{{Type: "test.event"}})
	}()

	select {
	case err := <-appendResult:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("Append deadlocked while subscriber read from the store")
	}

	select {
	case events := <-readResult:
		require.Len(t, events, 1)
		assert.Equal(t, "test.event", events[0].Type)
	case <-time.After(time.Second):
		t.Fatal("subscriber did not read appended event")
	}
}
