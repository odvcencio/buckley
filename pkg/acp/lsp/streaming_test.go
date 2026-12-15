package lsp

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"m31labs.dev/buckley/pkg/acp/partialresult"
	pb "m31labs.dev/buckley/pkg/acp/proto"
)

func TestHandleMessage_StreamQuery(t *testing.T) {
	config := &BridgeConfig{
		CoordinatorAddr: "localhost:50051",
		AgentID:         "test-agent",
	}
	bridge, err := NewBridge(config)
	require.NoError(t, err)

	// Initialize the bridge
	ctx := context.Background()
	_, err = bridge.Initialize(ctx, InitializeParams{})
	require.NoError(t, err)
	err = bridge.Initialized(ctx)
	require.NoError(t, err)

	// Create a buckley/streamQuery request
	params := StreamQueryParams{
		Query: "test streaming query",
	}
	paramsJSON, err := json.Marshal(params)
	require.NoError(t, err)

	id := json.RawMessage(`1`)
	msg := &JSONRPCMessage{
		JSONRPC: "2.0",
		ID:      &id,
		Method:  "buckley/streamQuery",
		Params:  paramsJSON,
	}

	// Handle the message (should indicate async handling needed)
	response := bridge.HandleMessage(ctx, msg)
	require.NotNil(t, response)
	assert.Equal(t, "2.0", response.JSONRPC)
	assert.Equal(t, &id, response.ID)

	// Current implementation should return error indicating async needed
	require.NotNil(t, response.Error)
	assert.Equal(t, InternalError, response.Error.Code)
	assert.Contains(t, response.Error.Message, "streamQuery requires async handling")
}

func TestHandleMessage_CancelRequest(t *testing.T) {
	config := &BridgeConfig{
		CoordinatorAddr: "localhost:50051",
		AgentID:         "test-agent",
	}
	bridge, err := NewBridge(config)
	require.NoError(t, err)

	// Create a $/cancelRequest notification
	params := CancelParams{
		ID: json.RawMessage(`1`),
	}
	paramsJSON, err := json.Marshal(params)
	require.NoError(t, err)

	msg := &JSONRPCMessage{
		JSONRPC: "2.0",
		Method:  "$/cancelRequest",
		Params:  paramsJSON,
	}

	// Handle the notification (should return nil for notifications)
	response := bridge.HandleMessage(context.Background(), msg)
	assert.Nil(t, response)
}

func typedPartialStatusError(t *testing.T, code codes.Code, statusMessage, draft string) error {
	t.Helper()
	detail, err := partialresult.Build(&pb.PartialResult{
		ReasonCode: "provider_error",
		SafeError:  "ACP response incomplete",
		PartialResponse: &pb.Message{
			Role:    "assistant",
			Content: draft,
		},
	})
	require.NoError(t, err)
	st, err := status.New(code, statusMessage).WithDetails(detail)
	require.NoError(t, err)
	return st.Err()
}
