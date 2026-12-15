package lsp

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"m31labs.dev/buckley/pkg/acp/partialresult"
	pb "m31labs.dev/buckley/pkg/acp/proto"
	buckleyversion "m31labs.dev/buckley/pkg/version"
)

// Bridge implements LSP server that bridges to ACP coordinator
type Bridge struct {
	config *BridgeConfig

	mu           sync.RWMutex
	initializing bool
	initialized  bool
	shutdown     bool

	// gRPC connection to coordinator
	grpcConn   *grpc.ClientConn
	grpcClient pb.AgentCommunicationClient
}

type safeBridgeError string

func (e safeBridgeError) Error() string { return string(e) }

type safeBridgeStatusError struct {
	code    codes.Code
	message string
}

func (e safeBridgeStatusError) Error() string { return e.message }

func (e safeBridgeStatusError) GRPCStatus() *status.Status {
	code := e.code
	if code == codes.OK {
		code = codes.Internal
	}
	return status.New(code, e.message)
}

func bridgePartialError(err error, safeMessage string) (*partialresult.IncompleteError, bool) {
	result, ok := partialresult.Extract(err)
	if !ok {
		return nil, false
	}
	return &partialresult.IncompleteError{
		Result: result,
		Cause:  bridgeSafeStatusCause(err, safeMessage),
	}, true
}

func bridgeSafeStatusCause(err error, safeMessage string) error {
	code := status.Code(err)
	if code == codes.OK {
		code = codes.Internal
	}
	return safeBridgeStatusError{code: code, message: safeMessage}
}

func bridgeSafeRPCError(err error, safeMessage string) error {
	if err == nil {
		return safeBridgeError(safeMessage)
	}
	if err == context.Canceled || err == context.DeadlineExceeded {
		return err
	}
	if status.Code(err) != codes.Unknown {
		return bridgeSafeStatusCause(err, safeMessage)
	}
	return safeBridgeError(safeMessage)
}

// BridgeConfig holds LSP bridge configuration
type BridgeConfig struct {
	// CoordinatorAddr is the endpoint for gRPC connection
	CoordinatorAddr string

	// AgentID for this bridge instance
	AgentID string

	// Capabilities to advertise
	Capabilities []string

	// Optional TLS configuration for the ACP coordinator gRPC connection.
	// When any TLS field is set, TLS is used instead of plaintext credentials.
	TLSEnabled            bool
	TLSCAFile             string
	TLSClientCertFile     string
	TLSClientKeyFile      string
	TLSServerName         string
	TLSInsecureSkipVerify bool
	TLSConfig             *tls.Config
}

// NewBridge creates a new LSP bridge instance
func NewBridge(config *BridgeConfig) (*Bridge, error) {
	if config == nil {
		return nil, fmt.Errorf("config is required")
	}

	return &Bridge{
		config: config,
	}, nil
}

// Initialize handles LSP initialize request
func (b *Bridge) Initialize(ctx context.Context, params InitializeParams) (*InitializeResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.initializing || b.initialized {
		return nil, fmt.Errorf("already initialized")
	}

	// Build server capabilities based on config
	capabilities := b.buildServerCapabilities()

	result := &InitializeResult{
		Capabilities: capabilities,
		ServerInfo: &ServerInfo{
			Name:    "buckley-acp-bridge",
			Version: buckleyversion.Release,
		},
	}

	// Mark as initializing after successful initialize request
	// Will be marked fully initialized on Initialized notification
	b.initializing = true

	return result, nil
}

// Initialized handles LSP initialized notification
func (b *Bridge) Initialized(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if !b.initializing {
		return fmt.Errorf("not initializing")
	}

	b.initializing = false
	b.initialized = true
	return nil
}

// Shutdown handles LSP shutdown request
func (b *Bridge) Shutdown(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if !b.initialized {
		return fmt.Errorf("not initialized")
	}

	b.shutdown = true
	return nil
}

// Exit handles LSP exit notification
func (b *Bridge) Exit(ctx context.Context) error {
	// Clean exit - no error
	return nil
}

// ServeStdio starts the LSP server on stdio
func (b *Bridge) ServeStdio(ctx context.Context, reader io.Reader, writer io.Writer) error {
	bufReader, ok := reader.(*bufio.Reader)
	if !ok {
		bufReader = bufio.NewReader(reader)
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		// Read message
		msg, err := ReadMessage(bufReader)
		if err != nil {
			if err == io.EOF {
				return nil // Clean shutdown
			}
			return fmt.Errorf("failed to read message: %w", err)
		}

		// Handle message
		response := b.HandleMessage(ctx, msg)

		// Write response (if any)
		if response != nil {
			if err := WriteMessage(writer, response); err != nil {
				return fmt.Errorf("failed to write response: %w", err)
			}
		}
	}
}

// buildServerCapabilities constructs LSP server capabilities
func (b *Bridge) buildServerCapabilities() ServerCapabilities {
	return ServerCapabilities{
		TextDocumentSync: &TextDocumentSyncOptions{
			OpenClose: true,
			Change:    TextDocumentSyncKindFull,
		},
	}
}

// ConnectToCoordinator establishes gRPC connection to the ACP coordinator
func (b *Bridge) ConnectToCoordinator(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.grpcConn != nil {
		return fmt.Errorf("already connected")
	}

	creds, err := b.coordinatorTransportCredentials()
	if err != nil {
		return fmt.Errorf("configure coordinator TLS credentials: %w", err)
	}

	// Establish gRPC connection
	conn, err := grpc.DialContext(
		ctx,
		b.config.CoordinatorAddr,
		grpc.WithTransportCredentials(creds),
		grpc.WithBlock(),
	)
	if err != nil {
		return fmt.Errorf("failed to connect to coordinator: %w", err)
	}

	b.grpcConn = conn
	b.grpcClient = pb.NewAgentCommunicationClient(conn)

	return nil
}

func (b *Bridge) coordinatorTransportCredentials() (credentials.TransportCredentials, error) {
	if b.config == nil {
		return insecure.NewCredentials(), nil
	}
	if b.config.TLSConfig != nil {
		cfg := b.config.TLSConfig.Clone()
		if cfg.MinVersion == 0 {
			cfg.MinVersion = tls.VersionTLS12
		}
		return credentials.NewTLS(cfg), nil
	}

	caFile := strings.TrimSpace(b.config.TLSCAFile)
	clientCert := strings.TrimSpace(b.config.TLSClientCertFile)
	clientKey := strings.TrimSpace(b.config.TLSClientKeyFile)
	serverName := strings.TrimSpace(b.config.TLSServerName)

	usesTLS := b.config.TLSEnabled ||
		caFile != "" ||
		clientCert != "" ||
		clientKey != "" ||
		serverName != "" ||
		b.config.TLSInsecureSkipVerify
	if !usesTLS {
		return insecure.NewCredentials(), nil
	}

	rootCAs, _ := x509.SystemCertPool()
	if rootCAs == nil {
		rootCAs = x509.NewCertPool()
	}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("read TLS CA file: %w", err)
		}
		if !rootCAs.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("invalid TLS CA bundle in %s", caFile)
		}
	}

	var certs []tls.Certificate
	switch {
	case clientCert == "" && clientKey == "":
	case clientCert == "" || clientKey == "":
		return nil, fmt.Errorf("tls client cert and key must both be provided")
	default:
		cert, err := tls.LoadX509KeyPair(clientCert, clientKey)
		if err != nil {
			return nil, fmt.Errorf("load TLS client key pair: %w", err)
		}
		certs = []tls.Certificate{cert}
	}

	if serverName == "" {
		if host, _, err := net.SplitHostPort(strings.TrimSpace(b.config.CoordinatorAddr)); err == nil && host != "" {
			serverName = host
		}
	}

	return credentials.NewTLS(&tls.Config{
		MinVersion:         tls.VersionTLS12,
		Certificates:       certs,
		RootCAs:            rootCAs,
		ServerName:         serverName,
		InsecureSkipVerify: b.config.TLSInsecureSkipVerify,
	}), nil
}

// DisconnectFromCoordinator closes the gRPC connection
func (b *Bridge) DisconnectFromCoordinator() error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.grpcConn == nil {
		return nil
	}

	err := b.grpcConn.Close()
	b.grpcConn = nil
	b.grpcClient = nil

	return err
}

// HandleTextQuery processes a text query and returns a response
func (b *Bridge) HandleTextQuery(ctx context.Context, query string) (string, error) {
	b.mu.RLock()
	if !b.initialized {
		b.mu.RUnlock()
		return "", fmt.Errorf("bridge not initialized")
	}

	if b.grpcClient == nil {
		b.mu.RUnlock()
		return "", fmt.Errorf("not connected to coordinator")
	}

	client := b.grpcClient
	b.mu.RUnlock()

	// Validate query
	if strings.TrimSpace(query) == "" {
		return "", fmt.Errorf("query cannot be empty")
	}

	// Send query to coordinator via SendMessage RPC
	request := &pb.SendMessageRequest{
		AgentId: b.config.AgentID,
		Message: &pb.Message{
			Role:    "user",
			Content: query,
		},
	}

	response, err := client.SendMessage(ctx, request)
	if err != nil {
		if incomplete, ok := bridgePartialError(err, "ACP response incomplete"); ok {
			return "", incomplete
		}
		return "", bridgeSafeRPCError(err, "coordinator error")
	}

	if response == nil || response.Response == nil {
		return "", safeBridgeError("empty response from coordinator")
	}

	return response.Response.Content, nil
}
