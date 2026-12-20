package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"m31labs.dev/buckley/pkg/acp/partialresult"
	acppb "m31labs.dev/buckley/pkg/acp/proto"
)

// JSONRPCMessage represents a JSON-RPC 2.0 message
type JSONRPCMessage struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  json.RawMessage  `json:"params,omitempty"`
	Result  json.RawMessage  `json:"result,omitempty"`
	Error   *JSONRPCError    `json:"error,omitempty"`
}

// JSONRPCError represents a JSON-RPC error
type JSONRPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// JSON-RPC error codes
const (
	ParseError     = -32700
	InvalidRequest = -32600
	MethodNotFound = -32601
	InvalidParams  = -32602
	InternalError  = -32603
)

// MaxJSONRPCMessageBytes bounds the maximum Content-Length accepted by ReadMessage.
const MaxJSONRPCMessageBytes = 16 * 1024 * 1024 // 16 MiB

// MaxJSONRPCHeaderBytes bounds total header bytes accepted before the body separator.
const MaxJSONRPCHeaderBytes = 64 * 1024 // 64 KiB

// MaxJSONRPCHeaderCount bounds the maximum number of header lines per message.
const MaxJSONRPCHeaderCount = 64

func readBoundedHeaderLine(reader *bufio.Reader, remaining int) (string, int, error) {
	if remaining <= 0 {
		return "", 0, fmt.Errorf("JSON-RPC headers exceed maximum size of %d bytes", MaxJSONRPCHeaderBytes)
	}
	var buf []byte
	for {
		chunk, err := reader.ReadSlice('\n')
		if len(buf)+len(chunk) > remaining {
			return "", 0, fmt.Errorf("JSON-RPC headers exceed maximum size of %d bytes", MaxJSONRPCHeaderBytes)
		}
		buf = append(buf, chunk...)
		if err == nil {
			return string(buf), len(buf), nil
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		return "", 0, err
	}
}

// ReadMessage reads a JSON-RPC message from the reader
func ReadMessage(reader *bufio.Reader) (*JSONRPCMessage, error) {
	// Read headers
	headers := make(map[string]string)
	headerBytes := 0
	for headerCount := 0; ; headerCount++ {
		line, n, err := readBoundedHeaderLine(reader, MaxJSONRPCHeaderBytes-headerBytes)
		if err != nil {
			return nil, err
		}
		headerBytes += n

		line = strings.TrimSpace(line)
		if line == "" {
			break // End of headers
		}
		if headerCount >= MaxJSONRPCHeaderCount {
			return nil, fmt.Errorf("JSON-RPC header count exceeds maximum of %d", MaxJSONRPCHeaderCount)
		}

		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("invalid header: %s", line)
		}

		headerKey := strings.ToLower(strings.TrimSpace(parts[0]))
		if headerKey == "content-length" {
			if _, exists := headers[headerKey]; exists {
				return nil, fmt.Errorf("duplicate Content-Length header")
			}
		}
		headers[headerKey] = strings.TrimSpace(parts[1])
	}

	// Get content length
	contentLengthStr, ok := headers["content-length"]
	if !ok {
		return nil, fmt.Errorf("missing Content-Length header")
	}

	contentLength, err := strconv.Atoi(contentLengthStr)
	if err != nil {
		return nil, fmt.Errorf("invalid Content-Length: %w", err)
	}
	if contentLength < 0 {
		return nil, fmt.Errorf("invalid Content-Length %d: must be non-negative", contentLength)
	}
	if contentLength > MaxJSONRPCMessageBytes {
		return nil, fmt.Errorf("Content-Length %d exceeds maximum allowed size %d", contentLength, MaxJSONRPCMessageBytes)
	}

	// Read body
	body := make([]byte, contentLength)
	_, err = io.ReadFull(reader, body)
	if err != nil {
		return nil, fmt.Errorf("failed to read message body: %w", err)
	}

	// Parse JSON
	var msg JSONRPCMessage
	if err := json.Unmarshal(body, &msg); err != nil {
		return nil, fmt.Errorf("failed to parse JSON: %w", err)
	}

	return &msg, nil
}

// WriteMessage writes a JSON-RPC message to the writer
func WriteMessage(writer io.Writer, msg *JSONRPCMessage) error {
	// Ensure JSONRPC version is set
	if msg.JSONRPC == "" {
		msg.JSONRPC = "2.0"
	}

	// Marshal to JSON
	body, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("failed to marshal JSON: %w", err)
	}

	// Write headers and body
	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(body))
	if err := writeAll(writer, []byte(header)); err != nil {
		return err
	}

	return writeAll(writer, body)
}

func writeAll(writer io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := writer.Write(p)
		if n > 0 {
			p = p[n:]
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

// HandleMessage processes a JSON-RPC message and returns a response
func (b *Bridge) HandleMessage(ctx context.Context, msg *JSONRPCMessage) *JSONRPCMessage {
	// Check for notification (no ID)
	if msg.ID == nil {
		// Notifications don't get responses
		b.handleNotification(ctx, msg)
		return nil
	}

	// Handle request
	return b.handleRequest(ctx, msg)
}

// handleRequest processes a JSON-RPC request
func (b *Bridge) handleRequest(ctx context.Context, msg *JSONRPCMessage) *JSONRPCMessage {
	response := &JSONRPCMessage{
		JSONRPC: "2.0",
		ID:      msg.ID,
	}

	switch msg.Method {
	case "initialize":
		var params InitializeParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			response.Error = &JSONRPCError{
				Code:    InvalidParams,
				Message: "invalid initialize params",
			}
			return response
		}

		result, err := b.Initialize(ctx, params)
		if err != nil {
			response.Error = &JSONRPCError{
				Code:    InternalError,
				Message: err.Error(),
			}
			return response
		}

		resultJSON, _ := json.Marshal(result)
		response.Result = resultJSON

	case "shutdown":
		if err := b.Shutdown(ctx); err != nil {
			response.Error = &JSONRPCError{
				Code:    InternalError,
				Message: err.Error(),
			}
			return response
		}

		response.Result = json.RawMessage("null")

	case "buckley/textQuery":
		var params TextQueryParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			response.Error = &JSONRPCError{
				Code:    InvalidParams,
				Message: "invalid textQuery params",
			}
			return response
		}

		responseText, err := b.HandleTextQuery(ctx, params.Query)
		if err != nil {
			var incomplete *partialresult.IncompleteError
			if errors.As(err, &incomplete) {
				response.Error = &JSONRPCError{
					Code:    InternalError,
					Message: incomplete.Error(),
					Data:    marshalPartialResultErrorData(incomplete.Result),
				}
				return response
			}
			response.Error = &JSONRPCError{
				Code:    InternalError,
				Message: "request failed: coordinator error",
			}
			return response
		}

		result := TextQueryResult{
			Response: responseText,
			AgentID:  b.config.AgentID,
		}
		resultJSON, _ := json.Marshal(result)
		response.Result = resultJSON

	case "buckley/streamQuery":
		var params StreamQueryParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			response.Error = &JSONRPCError{
				Code:    InvalidParams,
				Message: "invalid streamQuery params",
			}
			return response
		}

		// This will be handled asynchronously, so we need access to writer
		// For now, return error indicating this needs special handling
		response.Error = &JSONRPCError{
			Code:    InternalError,
			Message: "streamQuery requires async handling via ServeStdio",
		}

	default:
		response.Error = &JSONRPCError{
			Code:    MethodNotFound,
			Message: fmt.Sprintf("method not found: %s", msg.Method),
		}
	}

	return response
}

func marshalPartialResultErrorData(result *acppb.PartialResult) json.RawMessage {
	if result == nil {
		return nil
	}
	data := struct {
		SchemaVersion string `json:"schema_version"`
		Incomplete    bool   `json:"incomplete"`
		Status        string `json:"status,omitempty"`
		ReasonCode    string `json:"reason_code,omitempty"`
		SafeError     string `json:"safe_error,omitempty"`
		Partial       string `json:"partial_response,omitempty"`
		Truncated     bool   `json:"truncated,omitempty"`
		TaskResults   int    `json:"task_results,omitempty"`
	}{
		SchemaVersion: result.GetSchemaVersion(),
		Incomplete:    result.GetIncomplete(),
		Status:        result.GetStatus(),
		ReasonCode:    result.GetReasonCode(),
		SafeError:     result.GetSafeError(),
		Truncated:     result.GetTruncated(),
		TaskResults:   len(result.GetTaskResults()),
	}
	if result.GetPartialResponse() != nil {
		data.Partial = result.GetPartialResponse().GetContent()
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return nil
	}
	return encoded
}

// handleNotification processes a JSON-RPC notification
func (b *Bridge) handleNotification(ctx context.Context, msg *JSONRPCMessage) {
	switch msg.Method {
	case "initialized":
		b.Initialized(ctx)
	case "exit":
		b.Exit(ctx)
	case "$/cancelRequest":
		var params CancelParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			return
		}
		// Extract stream ID from the cancelled request
		// This is a simplified implementation
		// In production, you'd track request ID -> stream ID mapping
		// Silently ignore unknown notifications per JSON-RPC spec
	}
}
