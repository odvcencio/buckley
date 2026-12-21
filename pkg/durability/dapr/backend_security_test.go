//go:build !buckley_slim

package dapr

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func generateTestTLSFiles(t *testing.T) (certPath, keyPath string, tlsCert tls.Certificate) {
	t.Helper()

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "localhost"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	keyBytes, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyBytes})

	dir := t.TempDir()
	certPath = filepath.Join(dir, "cert.pem")
	keyPath = filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}

	tlsCert, err = tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("load keypair: %v", err)
	}
	return certPath, keyPath, tlsCert
}

func startMetadataCapturingGRPCServer(t *testing.T, serverOpts ...grpc.ServerOption) (string, func() metadata.MD) {
	t.Helper()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = lis.Close() })

	var mu sync.Mutex
	var captured metadata.MD

	opts := append([]grpc.ServerOption{
		grpc.UnknownServiceHandler(func(_ any, stream grpc.ServerStream) error {
			if md, ok := metadata.FromIncomingContext(stream.Context()); ok {
				mu.Lock()
				captured = md.Copy()
				mu.Unlock()
			}
			return status.Error(codes.Unimplemented, "probe captured")
		}),
	}, serverOpts...)

	srv := grpc.NewServer(opts...)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	return lis.Addr().String(), func() metadata.MD {
		mu.Lock()
		defer mu.Unlock()
		return captured
	}
}

func TestResolveAPIToken_Precedence(t *testing.T) {
	t.Setenv("DAPR_API_TOKEN", "env-token")
	if got := ResolveAPIToken("explicit-token"); got != "explicit-token" {
		t.Fatalf("ResolveAPIToken(explicit) = %q, want explicit-token", got)
	}
	if got := ResolveAPIToken(""); got != "env-token" {
		t.Fatalf("ResolveAPIToken(env) = %q, want env-token", got)
	}
	t.Setenv("DAPR_API_TOKEN", "")
	if got := ResolveAPIToken(""); got != "" {
		t.Fatalf("ResolveAPIToken(empty) = %q, want empty", got)
	}
}

func TestBuildTransportCredentials_Modes(t *testing.T) {
	certPath, keyPath, _ := generateTestTLSFiles(t)
	badPEM := filepath.Join(t.TempDir(), "bad.pem")
	if err := os.WriteFile(badPEM, []byte("not-a-pem"), 0o600); err != nil {
		t.Fatalf("write bad pem: %v", err)
	}

	tests := []struct {
		name         string
		endpoint     string
		cfg          Config
		wantProtocol string
		wantErr      bool
	}{
		{
			name:         "loopback defaults to insecure",
			endpoint:     "localhost:50001",
			wantProtocol: "insecure",
		},
		{
			name:         "explicit insecure on remote",
			endpoint:     "dapr.prod.svc:50001",
			cfg:          Config{Insecure: true},
			wantProtocol: "insecure",
		},
		{
			name:         "remote defaults to tls",
			endpoint:     "dapr.prod.svc:50001",
			wantProtocol: "tls",
		},
		{
			name:         "loopback with CA uses tls",
			endpoint:     "127.0.0.1:50001",
			cfg:          Config{TLSCAFile: certPath},
			wantProtocol: "tls",
		},
		{
			name:         "loopback with cert and key uses mTLS",
			endpoint:     "127.0.0.1:50001",
			cfg:          Config{TLSCertFile: certPath, TLSKeyFile: keyPath, TLSCAFile: certPath},
			wantProtocol: "tls",
		},
		{
			name:     "key without cert fails",
			endpoint: "127.0.0.1:50001",
			cfg:      Config{TLSKeyFile: keyPath},
			wantErr:  true,
		},
		{
			name:     "missing CA file fails",
			endpoint: "127.0.0.1:50001",
			cfg:      Config{TLSCAFile: filepath.Join(t.TempDir(), "missing.pem")},
			wantErr:  true,
		},
		{
			name:     "invalid CA PEM fails",
			endpoint: "127.0.0.1:50001",
			cfg:      Config{TLSCAFile: badPEM},
			wantErr:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DAPR_TLS_CA_FILE", "")
			t.Setenv("DAPR_TLS_CERT_FILE", "")
			t.Setenv("DAPR_TLS_KEY_FILE", "")
			t.Setenv("DAPR_TLS_ENABLED", "")

			creds, err := buildTransportCredentials(tc.endpoint, tc.cfg)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got creds=%v", creds)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := creds.Info().SecurityProtocol; got != tc.wantProtocol {
				t.Fatalf("SecurityProtocol = %q, want %q", got, tc.wantProtocol)
			}
		})
	}
}

func TestBackend_TLSAndAPITokenRoundTrip(t *testing.T) {
	certPath, _, serverCert := generateTestTLSFiles(t)
	addr, getMD := startMetadataCapturingGRPCServer(t,
		grpc.Creds(credentials.NewServerTLSFromCert(&serverCert)),
	)

	// Connecting over TLS with trusted CA and explicit API token succeeds and forwards headers.
	backend, err := NewWithConfig(Config{
		Endpoint:  addr,
		AppID:     "buckley-prod",
		APIToken:  "secret-api-token",
		TLSCAFile: certPath,
	})
	if err != nil {
		t.Fatalf("NewWithConfig(TLS): %v", err)
	}
	t.Cleanup(func() { _ = backend.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := backend.Health(ctx); err != nil {
		t.Fatalf("Health over TLS failed: %v", err)
	}

	md := getMD()
	if got := md.Get("dapr-app-id"); len(got) != 1 || got[0] != "buckley-prod" {
		t.Fatalf("dapr-app-id = %v, want [buckley-prod]", got)
	}
	if got := md.Get("dapr-api-token"); len(got) != 1 || got[0] != "secret-api-token" {
		t.Fatalf("dapr-api-token = %v, want [secret-api-token]", got)
	}

	// Connecting with Insecure=true against a TLS server must fail.
	insecureBackend, err := NewWithConfig(Config{Endpoint: addr, Insecure: true})
	if err != nil {
		t.Fatalf("NewWithConfig(insecure): %v", err)
	}
	t.Cleanup(func() { _ = insecureBackend.Close() })

	failCtx, failCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer failCancel()
	if err := insecureBackend.Health(failCtx); err == nil {
		t.Fatal("expected insecure client to fail against TLS server")
	}
}

func TestBackend_LocalDefaultPlaintextAndEnvToken(t *testing.T) {
	t.Setenv("DAPR_API_TOKEN", "env-secret-token")
	t.Setenv("DAPR_TLS_CA_FILE", "")
	t.Setenv("DAPR_TLS_CERT_FILE", "")
	t.Setenv("DAPR_TLS_KEY_FILE", "")
	t.Setenv("DAPR_TLS_ENABLED", "")

	addr, getMD := startMetadataCapturingGRPCServer(t)

	backend, err := New(addr)
	if err != nil {
		t.Fatalf("New(local): %v", err)
	}
	t.Cleanup(func() { _ = backend.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := backend.Health(ctx); err != nil {
		t.Fatalf("Health on local plaintext server failed: %v", err)
	}

	md := getMD()
	if got := md.Get("dapr-api-token"); len(got) != 1 || got[0] != "env-secret-token" {
		t.Fatalf("dapr-api-token = %v, want [env-secret-token]", got)
	}
}
