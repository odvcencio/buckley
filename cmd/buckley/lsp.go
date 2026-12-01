package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"m31labs.dev/buckley/pkg/acp/lsp"
)

func buildLSPBridgeConfig(args []string) (*lsp.BridgeConfig, time.Duration, error) {
	fs := flag.NewFlagSet("lsp", flag.ContinueOnError)
	coordinatorAddr := fs.String("coordinator", "", "ACP coordinator address (e.g., localhost:9090)")
	agentID := fs.String("agent-id", "", "Agent ID for ACP registration")
	timeout := fs.Duration("timeout", 30*time.Second, "Coordinator connection timeout")
	tlsEnabled := fs.Bool("tls", false, "Use TLS when connecting to the ACP coordinator")
	tlsCAFile := fs.String("tls-ca-file", "", "Path to PEM CA bundle for coordinator TLS")
	tlsClientCert := fs.String("tls-client-cert", "", "Path to PEM client certificate for coordinator mTLS")
	tlsClientKey := fs.String("tls-client-key", "", "Path to PEM client private key for coordinator mTLS")
	tlsServerName := fs.String("tls-server-name", "", "Override TLS server name for coordinator verification")
	tlsInsecureSkipVerify := fs.Bool("tls-insecure-skip-verify", false, "Skip TLS certificate verification (dev only)")

	if err := fs.Parse(args); err != nil {
		return nil, 0, err
	}

	// Advertise only capabilities actually implemented by the bridge (text document sync
	// and Buckley's custom ACP query methods); do not advertise unimplemented LSP
	// completion providers.
	cfg := &lsp.BridgeConfig{
		CoordinatorAddr:       *coordinatorAddr,
		AgentID:               *agentID,
		TLSEnabled:            *tlsEnabled,
		TLSCAFile:             *tlsCAFile,
		TLSClientCertFile:     *tlsClientCert,
		TLSClientKeyFile:      *tlsClientKey,
		TLSServerName:         *tlsServerName,
		TLSInsecureSkipVerify: *tlsInsecureSkipVerify,
	}
	return cfg, *timeout, nil
}

// runLSPCommand starts the LSP bridge server on stdio
func runLSPCommand(args []string) error {
	cfg, timeout, err := buildLSPBridgeConfig(args)
	if err != nil {
		return err
	}

	// Create bridge
	bridge, err := lsp.NewBridge(cfg)
	if err != nil {
		return fmt.Errorf("failed to create LSP bridge: %w", err)
	}

	// Connect to coordinator if specified
	if cfg.CoordinatorAddr != "" {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()

		if err := bridge.ConnectToCoordinator(ctx); err != nil {
			return fmt.Errorf("failed to connect to coordinator: %w", err)
		}
		defer bridge.DisconnectFromCoordinator()

		fmt.Fprintf(os.Stderr, "Connected to ACP coordinator at %s\n", cfg.CoordinatorAddr)
	}

	// Set up signal handling
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigChan
		cancel()
	}()

	// Serve LSP on stdio
	fmt.Fprintf(os.Stderr, "Starting LSP server on stdio...\n")
	return bridge.ServeStdio(ctx, os.Stdin, os.Stdout)
}
