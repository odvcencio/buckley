package commandoutput

import (
	"strings"
	"unicode/utf8"
)

// DefaultCaptureBytes is the default bound for command diagnostic previews.
const DefaultCaptureBytes = 2 << 10

// Capture retains the start and latest diagnostics while draining a command.
// A command must use a separate Capture for each independently written stream.
type Capture struct {
	max        int
	head, tail []byte
	// tail is a circular buffer of capacity max/2 (when nonzero).
	// tailPos is the next write index; tailLen is the number of valid
	// bytes (<= len(tail)). When tailLen == len(tail) the oldest byte
	// is at tailPos; otherwise the valid bytes are tail[:tailLen].
	tailPos int
	tailLen int
	total   int64
}

// NewCapture creates a bounded diagnostic capture; nonpositive limits use the default.
func NewCapture(limit int) *Capture {
	if limit <= 0 {
		limit = DefaultCaptureBytes
	}
	return &Capture{max: limit}
}

// Write drains p, retaining only a bounded prefix and suffix.
func (b *Capture) Write(p []byte) (int, error) {
	n := len(p)
	b.total += int64(n)
	if room := (b.max+1)/2 - len(b.head); room > 0 {
		take := min(room, len(p))
		b.head = append(b.head, p[:take]...)
		p = p[take:]
	}
	limit := b.max / 2
	if limit > 0 && len(p) > 0 {
		if len(b.tail) < limit {
			b.tail = make([]byte, limit)
		}
		// Write p into the ring in at most two contiguous spans
		// (plus whole wraps when len(p) >= limit, where only the
		// final limit bytes survive: start from those).
		if len(p) > limit {
			p = p[len(p)-limit:]
		}
		pos := b.tailPos
		first := min(limit-pos, len(p))
		copy(b.tail[pos:pos+first], p[:first])
		if rest := len(p) - first; rest > 0 {
			copy(b.tail[:rest], p[first:])
		}
		b.tailPos = (pos + len(p)) % limit
		if b.tailLen < limit {
			b.tailLen = min(limit, b.tailLen+len(p))
		}
	}
	return n, nil
}

// tailBytes returns the retained suffix in stream order.
func (b *Capture) tailBytes() []byte {
	limit := b.max / 2
	if limit <= 0 || b.tailLen == 0 {
		return nil
	}
	out := make([]byte, b.tailLen)
	if b.tailLen < limit {
		copy(out, b.tail[:b.tailLen])
		return out
	}
	start := b.tailPos
	first := copy(out, b.tail[start:])
	copy(out[first:], b.tail[:b.tailLen-first])
	return out
}

// Finish returns a valid UTF-8 preview and whether any output was omitted.
func (b *Capture) Finish() (string, bool) {
	tailOrdered := b.tailBytes()
	const marker = "\n... (output omitted) ...\n"
	if b.total > int64(b.max) && b.max > len(marker) {
		head := strings.ToValidUTF8(string(b.head), "�")
		tail := strings.ToValidUTF8(string(tailOrdered), "�")
		headBytes := (b.max - len(marker) + 1) / 2
		return capturePrefix(head, headBytes) + marker + captureSuffix(tail, b.max-len(marker)-headBytes), true
	}
	text := strings.ToValidUTF8(string(b.head)+string(tailOrdered), "�")
	if b.total <= int64(b.max) && len(text) <= b.max {
		return text, false
	}
	if b.max <= len(marker) {
		return captureSuffix(text, b.max), true
	}
	head := strings.ToValidUTF8(string(b.head), "�")
	tail := strings.ToValidUTF8(string(tailOrdered), "�")
	headBytes := (b.max - len(marker) + 1) / 2
	return capturePrefix(head, headBytes) + marker + captureSuffix(tail, b.max-len(marker)-headBytes), true
}

func capturePrefix(text string, limit int) string {
	limit = min(limit, len(text))
	for limit > 0 && limit < len(text) && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

func captureSuffix(text string, limit int) string {
	start := max(0, len(text)-limit)
	for start < len(text) && !utf8.RuneStart(text[start]) {
		start++
	}
	return text[start:]
}

// String returns the bounded preview, marking gaps when output was omitted.
func (b *Capture) String() string {
	text, _ := b.Finish()
	return text
}

// TotalBytes returns the number of bytes drained from the command.
func (b *Capture) TotalBytes() int64 { return b.total }
