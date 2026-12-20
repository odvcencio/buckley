package model

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

// streamIdleTimeout ends a stream that has sent no bytes for this long.
// Providers send events or keep-alive comments well inside it, so it only
// catches dead connections, which a whole-request deadline would otherwise
// have to catch by also killing long healthy streams.
var streamIdleTimeout = 2 * time.Minute

// streamResponseHeaderTimeout bounds how long a streaming request waits for
// HTTP response headers before cancelling and retrying the attempt.
var streamResponseHeaderTimeout = 90 * time.Second

// errStreamIdle is retryable: a stream that stalls before its first event
// is replayed.
var errStreamIdle = errors.New("provider stream idle timeout")

// errStreamHeaderTimeout is retryable: a provider that never responds with
// headers fails fast so the caller can retry or fail over instead of stalling
// the entire worker budget.
var errStreamHeaderTimeout = errors.New("provider stream response header timeout")

type cancelOnCloseReadCloser struct {
	io.ReadCloser
	cancel context.CancelFunc
	once   sync.Once
}

func (c *cancelOnCloseReadCloser) Close() error {
	err := c.ReadCloser.Close()
	c.once.Do(func() {
		if c.cancel != nil {
			c.cancel()
		}
	})
	return err
}

// streamingClient drops the whole-request deadline for streams, whose length
// is bounded by the idle timeout and the caller's context instead.
func streamingClient(client *http.Client) *http.Client {
	if client == nil || client.Timeout == 0 {
		return client
	}
	copied := *client
	copied.Timeout = 0
	return &copied
}

// idleTimeoutBody closes the body when no read completes within timeout.
type idleTimeoutBody struct {
	body    io.ReadCloser
	timeout time.Duration
	timer   *time.Timer

	mu      sync.Mutex
	expired bool
}

func newIdleTimeoutBody(body io.ReadCloser, timeout time.Duration) *idleTimeoutBody {
	b := &idleTimeoutBody{body: body, timeout: timeout}
	b.timer = time.AfterFunc(timeout, b.expire)
	return b
}

func (b *idleTimeoutBody) expire() {
	b.mu.Lock()
	b.expired = true
	b.mu.Unlock()
	_ = b.body.Close()
}

func (b *idleTimeoutBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	if n > 0 {
		b.timer.Reset(b.timeout)
	}
	if err != nil && err != io.EOF {
		b.mu.Lock()
		expired := b.expired
		b.mu.Unlock()
		if expired {
			return n, fmt.Errorf("%w after %s", errStreamIdle, b.timeout)
		}
	}
	return n, err
}

func (b *idleTimeoutBody) Close() error {
	b.timer.Stop()
	return b.body.Close()
}
