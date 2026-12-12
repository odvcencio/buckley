//go:build !windows

package builtin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"sync"
	"syscall"
	"time"
)

// A keeper keeps an unwritten pipe open until the test command finishes.
type testReportCapture struct {
	path           string
	reader, keeper *os.File
	retry          *retryReader
	buffer         reportBuffer
	done           chan struct{}
	err            error
}

// retryReader absorbs transient EAGAIN/EINTR from O_NONBLOCK pipes (seen on Darwin)
// instead of surfacing them through io.Copy. Close interrupts the backoff sleep.
type retryReader struct {
	r         io.Reader
	done      chan struct{}
	closeOnce sync.Once
}

func newRetryReader(r io.Reader) *retryReader {
	return &retryReader{r: r, done: make(chan struct{})}
}

func (r *retryReader) Read(p []byte) (int, error) {
	for {
		n, err := r.r.Read(p)
		if n > 0 || err == nil {
			return n, err
		}
		if !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EINTR) {
			return n, err
		}
		select {
		case <-r.done:
			return 0, io.ErrClosedPipe
		case <-time.After(time.Millisecond):
		}
	}
}

func (r *retryReader) Close() {
	r.closeOnce.Do(func() { close(r.done) })
}

// Segments avoid geometric buffer growth without reserving the full budget for small reports.
type reportBuffer struct {
	limit, size int
	chunks      [][]byte
	data        []byte
	truncated   bool
}

func (b *reportBuffer) Write(p []byte) (int, error) {
	n := len(p)
	keep := min(n, b.limit-b.size)
	p = p[:keep]
	for len(p) > 0 {
		if len(b.chunks) == 0 || len(b.chunks[len(b.chunks)-1]) == cap(b.chunks[len(b.chunks)-1]) {
			capacity := 32 << 10
			if len(b.chunks) == 0 {
				capacity = 4 << 10
			}
			b.chunks = append(b.chunks, make([]byte, 0, min(capacity, b.limit-b.size)))
		}
		last := len(b.chunks) - 1
		take := min(len(p), cap(b.chunks[last])-len(b.chunks[last]))
		b.chunks[last] = append(b.chunks[last], p[:take]...)
		b.size += take
		p = p[take:]
	}
	b.truncated = b.truncated || keep < n
	return n, nil
}
func (b *reportBuffer) bytes() []byte {
	if b.data != nil {
		return b.data
	}
	if len(b.chunks) == 1 {
		b.data = b.chunks[0]
	} else {
		b.data = make([]byte, b.size)
		offset := 0
		for _, chunk := range b.chunks {
			offset += copy(b.data[offset:], chunk)
		}
	}
	b.chunks = nil
	return b.data
}

func newTestReportCapture(path string, limit int64) (*testReportCapture, error) {
	if err := syscall.Mkfifo(path, 0600); err != nil {
		return nil, fmt.Errorf("create test report pipe: %w", err)
	}
	reader, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	keeper, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		reader.Close()
		return nil, err
	}
	var retry *retryReader
	var stream io.Reader = reader
	if runtime.GOOS == "darwin" {
		retry = newRetryReader(reader)
		stream = retry
	}
	c := &testReportCapture{path: path, reader: reader, keeper: keeper, retry: retry, buffer: reportBuffer{limit: int(limit)}, done: make(chan struct{})}
	go func() { _, c.err = io.Copy(&c.buffer, stream); close(c.done) }()
	return c, nil
}
func (c *testReportCapture) bytes(ctx context.Context) ([]byte, bool, error) {
	_ = c.keeper.Close()
	if err := ctx.Err(); err != nil {
		c.close()
		return nil, false, err
	}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-c.done:
	case <-ctx.Done():
		c.close()
		return nil, false, ctx.Err()
	case <-timer.C:
		c.close()
		return nil, false, fmt.Errorf("test report stream did not close after the command exited")
	}
	if c.err != nil {
		return nil, false, fmt.Errorf("read test report stream: %w", c.err)
	}
	info, err := os.Lstat(c.path)
	if err != nil {
		return nil, false, err
	}
	if info.Mode()&os.ModeNamedPipe == 0 {
		return nil, false, fmt.Errorf("test report pipe was replaced")
	}
	return c.buffer.bytes(), c.buffer.truncated, nil
}
func (c *testReportCapture) close() {
	_ = c.keeper.Close()
	if c.retry != nil {
		c.retry.Close()
	}
	_ = c.reader.Close()
	<-c.done
}
