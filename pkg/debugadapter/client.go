package debugadapter

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
)

const defaultMaxMessage = 4 << 20

// Client speaks DAP over a single duplex stream; sequence numbers correlate replies.
type Client struct {
	in        io.WriteCloser
	out       io.ReadCloser
	max       int
	timeout   time.Duration
	mu        sync.Mutex
	next      int
	pending   map[int]chan response
	events    chan Event
	done      chan struct{}
	writeMu   sync.Mutex
	closeOnce sync.Once
}

func NewClient(in io.WriteCloser, out io.ReadCloser, maxMessage int, timeout time.Duration) *Client {
	if maxMessage <= 0 {
		maxMessage = defaultMaxMessage
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	c := &Client{in: in, out: out, max: maxMessage, timeout: timeout, pending: make(map[int]chan response), events: make(chan Event, 64), done: make(chan struct{})}
	go c.readLoop()
	return c
}

func (c *Client) Events() <-chan Event { return c.events }

func (c *Client) close() {
	c.closeOnce.Do(func() {
		_ = c.in.Close()
		_ = c.out.Close()
	})
}

func (c *Client) readLoop() {
	defer close(c.done)
	defer close(c.events)
	defer c.close()
	r := bufio.NewReader(c.out)
	for {
		header := make([]byte, 0, 128)
		for {
			line, err := r.ReadSlice('\n')
			if err != nil {
				c.fail(err)
				return
			}
			header = append(header, line...)
			if len(header) > 4096 {
				c.fail(errors.New("DAP header too large"))
				return
			}
			if string(line) == "\r\n" {
				break
			}
		}
		n := -1
		for _, line := range strings.Split(string(header), "\r\n") {
			if strings.HasPrefix(strings.ToLower(line), "content-length:") {
				if n >= 0 {
					c.fail(errors.New("duplicate DAP content length"))
					return
				}
				var err error
				n, err = strconv.Atoi(strings.TrimSpace(strings.SplitN(line, ":", 2)[1]))
				if err != nil || n <= 0 {
					c.fail(errors.New("invalid DAP content length"))
					return
				}
			}
		}
		if n < 0 || n > c.max {
			c.fail(errors.New("invalid DAP content length"))
			return
		}
		body := make([]byte, n)
		if _, err := io.ReadFull(r, body); err != nil {
			c.fail(err)
			return
		}
		var p packet
		if err := json.Unmarshal(body, &p); err != nil {
			c.fail(err)
			return
		}
		if p.Type == "response" {
			c.mu.Lock()
			ch := c.pending[p.RequestSeq]
			delete(c.pending, p.RequestSeq)
			c.mu.Unlock()
			if ch != nil {
				ch <- response{Seq: p.Seq, Type: p.Type, RequestSeq: p.RequestSeq, Success: p.Success, Message: p.Message, Body: p.Body}
			}
		} else if p.Type == "event" {
			select {
			case c.events <- Event{Event: p.Event, Body: p.Body}:
			default:
				// A noisy output stream must not hide a terminal event.
				if p.Event == "terminated" || p.Event == "stopped" {
					select {
					case <-c.events:
					default:
					}
					c.events <- Event{Event: p.Event, Body: p.Body}
				}
			}
		}
	}
}

func (c *Client) fail(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for seq, ch := range c.pending {
		delete(c.pending, seq)
		ch <- response{Message: err.Error()}
	}
}

func (c *Client) request(parent context.Context, command string, args any) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(parent, c.timeout)
	defer cancel()
	select {
	case <-c.done:
		return nil, io.EOF
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	c.mu.Lock()
	c.next++
	seq := c.next
	ch := make(chan response, 1)
	c.pending[seq] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, seq)
		c.mu.Unlock()
	}()
	b, err := json.Marshal(packet{Seq: seq, Type: "request", Command: command, Arguments: args})
	if err != nil {
		return nil, err
	}
	if len(b) > c.max {
		return nil, errors.New("DAP request too large")
	}
	frame := append([]byte(fmt.Sprintf("Content-Length: %d\r\n\r\n", len(b))), b...)
	c.writeMu.Lock()
	if err = ctx.Err(); err == nil {
		stop := context.AfterFunc(ctx, c.close)
		_, err = c.in.Write(frame)
		stop()
	}
	c.writeMu.Unlock()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	var reply response
	select {
	case reply = <-ch:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.done:
		// The peer may have closed immediately after its final response.
		select {
		case reply = <-ch:
		default:
			return nil, io.EOF
		}
	}
	if !reply.Success {
		if detail, ok := reply.Body["error"].(map[string]any); ok {
			if format, ok := detail["format"].(string); ok && format != "" {
				return nil, fmt.Errorf("%.2048s", format)
			}
		}
		if reply.Message == "" {
			reply.Message = "DAP request failed"
		}
		return nil, errors.New(reply.Message)
	}
	return reply.Body, nil
}
