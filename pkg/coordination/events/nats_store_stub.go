//go:build buckley_slim

package events

import (
	"context"
	"errors"
	"time"
)

var errNATSUnsupported = errors.New("events: built with -tags buckley_slim without NATS support; rebuild without buckley_slim")

// Compile-time check that NATSEventStore implements EventStore.
var _ EventStore = (*NATSEventStore)(nil)

// NATSEventStore is the stub NATS event store used in buckley_slim builds.
type NATSEventStore struct{}

// NATSOptions configures the JetStream-backed event store.
type NATSOptions struct {
	URL            string
	Username       string
	Password       string
	Token          string
	TLS            bool
	StreamPrefix   string
	SnapshotBucket string
	ConnectTimeout time.Duration
	RequestTimeout time.Duration
}

func NewNATSEventStore(opts NATSOptions) (*NATSEventStore, error) {
	return nil, errNATSUnsupported
}

func (s *NATSEventStore) Close() {}

func (s *NATSEventStore) Append(ctx context.Context, streamID string, evts []Event) error {
	return errNATSUnsupported
}

func (s *NATSEventStore) Read(ctx context.Context, streamID string, fromVersion int64) ([]Event, error) {
	return nil, errNATSUnsupported
}

func (s *NATSEventStore) Subscribe(ctx context.Context, streamID string, handler EventHandler) (Subscription, error) {
	return nil, errNATSUnsupported
}

func (s *NATSEventStore) Snapshot(ctx context.Context, streamID string, version int64, state interface{}) error {
	return errNATSUnsupported
}

func (s *NATSEventStore) LoadSnapshot(ctx context.Context, streamID string) (state interface{}, version int64, err error) {
	return nil, 0, errNATSUnsupported
}
