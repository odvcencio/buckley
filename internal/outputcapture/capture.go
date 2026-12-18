// Package outputcapture bounds command output while continuing to drain pipes.
package outputcapture

import "bytes"

// Buffer retains the first Limit bytes. Nonpositive limits are unlimited.
// Keep the buffer private so io.Copy cannot bypass Write via ReadFrom.
type Buffer struct {
	Limit     int64
	buf       bytes.Buffer
	Truncated bool
}

func (b *Buffer) Write(p []byte) (int, error) {
	n := len(p)
	if b.Limit > 0 {
		remaining := b.Limit - int64(b.buf.Len())
		if int64(n) > remaining {
			p = p[:max(remaining, 0)]
			b.Truncated = true
		}
	}
	_, _ = b.buf.Write(p)
	return n, nil
}

func (b *Buffer) Bytes() []byte  { return b.buf.Bytes() }
func (b *Buffer) String() string { return b.buf.String() }
