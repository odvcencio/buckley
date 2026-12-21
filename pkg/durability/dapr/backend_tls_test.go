//go:build !buckley_slim

package dapr

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildTransportCredentialsRejectsIncompleteClientCertificate(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
		want string
	}{
		{"cert without key", Config{TLSCertFile: "client.pem"}, "tls cert file requires tls key file"},
		{"key without cert", Config{TLSKeyFile: "client.key"}, "tls key file requires tls cert file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := buildTransportCredentials("dapr.example:50001", tt.cfg)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("buildTransportCredentials() error = %v, want containing %q", err, tt.want)
			}
		})
	}
}

func TestBuildTransportCredentialsLoadsCAFile(t *testing.T) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: bigOne, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	creds, err := buildTransportCredentials("dapr.example:50001", Config{TLSCAFile: caFile})
	if err != nil {
		t.Fatalf("buildTransportCredentials() error = %v", err)
	}
	if got := creds.Info().SecurityProtocol; got != "tls" {
		t.Fatalf("credential protocol = %q, want tls", got)
	}
}

var bigOne = big.NewInt(1)
