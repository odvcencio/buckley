package language

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxMessage = 16 << 20

type response struct {
	ID     uint64          `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}
type envelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      uint64          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
}
type pending struct{ ch chan response }

// Client is a reusable JSON-RPC/LSP session over a gopls-compatible stdio stream.
type Client struct {
	in        io.WriteCloser
	out       io.Reader
	writeMu   sync.Mutex
	mu        sync.Mutex
	next      uint64
	calls     map[uint64]pending
	err       error
	handler   DiagnosticHandler
	closeOnce sync.Once
}

// New starts a session on the server's stdin/stdout streams and initializes LSP.
func New(ctx context.Context, serverIn io.WriteCloser, serverOut io.Reader, rootURI string) (*Client, error) {
	c := &Client{in: serverIn, out: serverOut, calls: map[uint64]pending{}}
	go c.readLoop()
	caps := map[string]any{
		"workspace": map[string]any{
			"workspaceEdit": map[string]bool{"documentChanges": true},
		},
		"textDocument": map[string]any{
			"codeAction": map[string]any{
				"codeActionLiteralSupport": map[string]any{
					"codeActionKind": map[string]any{"valueSet": []string{"", "quickfix", "refactor", "source"}},
				},
			},
		},
	}
	if err := c.call(ctx, "initialize", map[string]any{"processId": nil, "rootUri": rootURI, "capabilities": caps}, nil); err != nil {
		c.disconnect()
		return nil, err
	}
	if err := c.notify(ctx, "initialized", map[string]any{}); err != nil {
		c.disconnect()
		return nil, err
	}
	return c, nil
}

func (c *Client) SetDiagnosticHandler(h DiagnosticHandler) { c.mu.Lock(); c.handler = h; c.mu.Unlock() }

func (c *Client) readLoop() {
	r := bufio.NewReader(c.out)
	for {
		msg, e := readMessage(r)
		if e != nil {
			c.fail(e)
			return
		}
		var v struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(msg, &v); err != nil {
			c.fail(err)
			return
		}
		if v.Method != "" && len(v.ID) > 0 {
			if err := c.reply(v.ID, v.Method); err != nil {
				c.fail(err)
				return
			}
			continue
		}
		if v.Method != "" {
			if v.Method == "textDocument/publishDiagnostics" {
				var d DiagnosticNotification
				if json.Unmarshal(v.Params, &d) == nil {
					c.mu.Lock()
					h := c.handler
					c.mu.Unlock()
					if h != nil {
						h(d)
					}
				}
			}
			continue
		}
		var res response
		if json.Unmarshal(msg, &res) == nil {
			c.mu.Lock()
			p, ok := c.calls[res.ID]
			if ok {
				delete(c.calls, res.ID)
			}
			c.mu.Unlock()
			if ok {
				p.ch <- res
			}
		}
	}
}

func (c *Client) fail(err error) {
	c.mu.Lock()
	c.err = err
	pendingCalls := c.calls
	c.calls = map[uint64]pending{}
	c.mu.Unlock()
	for _, p := range pendingCalls {
		close(p.ch)
	}
}

func (c *Client) reply(id json.RawMessage, method string) error {
	reply := map[string]any{"jsonrpc": "2.0", "id": id}
	switch method {
	case "client/registerCapability", "client/unregisterCapability", "window/workDoneProgress/create", "window/showMessageRequest":
		reply["result"] = nil
	default:
		reply["error"] = map[string]any{"code": -32601, "message": "unsupported client method"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	return c.send(ctx, reply)
}

func (c *Client) send(ctx context.Context, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > maxMessage {
		return errors.New("LSP request too large")
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	// A partial frame cannot be reused. Interrupt blocked writes on cancellation.
	stop := context.AfterFunc(ctx, func() { _ = c.in.Close() })
	defer stop()
	if _, err = fmt.Fprintf(c.in, "Content-Length: %d\r\n\r\n", len(b)); err == nil {
		_, err = c.in.Write(b)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func (c *Client) notify(ctx context.Context, method string, params any) error {
	b, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return c.send(ctx, envelope{JSONRPC: "2.0", Method: method, Params: b})
}

func (c *Client) call(ctx context.Context, method string, params any, out any) error {
	c.mu.Lock()
	if c.err != nil {
		e := c.err
		c.mu.Unlock()
		return e
	}
	c.next++
	id := c.next
	p := pending{make(chan response, 1)}
	c.calls[id] = p
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.calls, id)
		c.mu.Unlock()
	}()
	b, e := json.Marshal(params)
	if e != nil {
		return e
	}
	if e = c.send(ctx, envelope{JSONRPC: "2.0", ID: id, Method: method, Params: b}); e != nil {
		return e
	}
	select {
	case res, ok := <-p.ch:
		if !ok {
			return fmt.Errorf("language server closed: %w", c.err)
		}
		if res.Error != nil {
			return fmt.Errorf("LSP %s: %s", method, res.Error.Message)
		}
		if out == nil {
			return nil
		}
		if len(res.Result) == 0 || string(res.Result) == "null" {
			return nil
		}
		return json.Unmarshal(res.Result, out)
	case <-ctx.Done():
		cancelCtx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_ = c.notify(cancelCtx, "$/cancelRequest", map[string]uint64{"id": id})
		return ctx.Err()
	}
}

func (c *Client) DidOpen(ctx context.Context, uri, languageID, text string) error {
	return c.notify(ctx, "textDocument/didOpen", map[string]any{"textDocument": TextDocumentItem{URI: uri, LanguageID: languageID, Version: 1, Text: text}})
}

func doc(uri string) TextDocumentIdentifier { return TextDocumentIdentifier{URI: uri} }

func (c *Client) Definition(ctx context.Context, uri string, pos Position) ([]Definition, error) {
	var raw json.RawMessage
	e := c.call(ctx, "textDocument/definition", TextDocumentPositionParams{doc(uri), pos}, &raw)
	if e != nil {
		return nil, e
	}
	return decodeLocations(raw)
}

func (c *Client) References(ctx context.Context, uri string, pos Position) ([]Location, error) {
	var v []Location
	e := c.call(ctx, "textDocument/references", map[string]any{"textDocument": doc(uri), "position": pos, "context": map[string]bool{"includeDeclaration": true}}, &v)
	return v, e
}

func (c *Client) Hover(ctx context.Context, uri string, pos Position) (*Hover, error) {
	var v *Hover
	e := c.call(ctx, "textDocument/hover", TextDocumentPositionParams{doc(uri), pos}, &v)
	return v, e
}

func (c *Client) CodeActions(ctx context.Context, uri string, r Range, diagnostics []Diagnostic) ([]CodeAction, error) {
	var v []CodeAction
	e := c.call(ctx, "textDocument/codeAction", CodeActionParams{doc(uri), r, CodeActionContext{Diagnostics: diagnostics}}, &v)
	return v, e
}

func (c *Client) Rename(ctx context.Context, uri string, pos Position, name string) (WorkspaceEdit, error) {
	var v WorkspaceEdit
	e := c.call(ctx, "textDocument/rename", map[string]any{"textDocument": doc(uri), "position": pos, "newName": name}, &v)
	return v, e
}

func (c *Client) Close() error {
	var err error
	c.closeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = c.call(ctx, "shutdown", map[string]any{}, nil)
		_ = c.notify(ctx, "exit", map[string]any{})
		err = c.disconnect()
	})
	return err
}

func (c *Client) disconnect() error {
	err := c.in.Close()
	if out, ok := c.out.(io.Closer); ok {
		_ = out.Close()
	}
	return err
}

func decodeLocations(raw json.RawMessage) ([]Definition, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var one Location
	if json.Unmarshal(raw, &one) == nil && one.URI != "" {
		return []Definition{{one.URI, one.Range}}, nil
	}
	var many []Location
	if e := json.Unmarshal(raw, &many); e != nil {
		return nil, e
	}
	out := make([]Definition, 0, len(many))
	for _, v := range many {
		out = append(out, Definition{v.URI, v.Range})
	}
	return out, nil
}

func readMessage(r *bufio.Reader) ([]byte, error) {
	length := -1
	for size := 0; ; {
		data, e := r.ReadSlice('\n')
		if e != nil {
			return nil, e
		}
		size += len(data)
		if size > 4096 {
			return nil, errors.New("LSP header too large")
		}
		line := strings.TrimRight(string(data), "\r\n")
		if line == "" {
			break
		}
		parts := strings.SplitN(line, ":", 2)
		if len(parts) == 2 && strings.EqualFold(strings.TrimSpace(parts[0]), "Content-Length") {
			if length >= 0 {
				return nil, errors.New("duplicate LSP content length")
			}
			length, e = strconv.Atoi(strings.TrimSpace(parts[1]))
			if e != nil {
				return nil, e
			}
		}
	}
	if length <= 0 || length > maxMessage {
		return nil, fmt.Errorf("invalid LSP message length %d", length)
	}
	b := make([]byte, length)
	_, e := io.ReadFull(r, b)
	return b, e
}

func FileURI(path string) string {
	path = filepath.ToSlash(path)
	if runtime.GOOS == "windows" && !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u := url.URL{Scheme: "file", Path: path}
	return u.String()
}
