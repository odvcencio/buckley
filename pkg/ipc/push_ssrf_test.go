package ipc

import (
	"context"
	"testing"

	"m31labs.dev/buckley/pkg/ipc/push"
)

func TestValidateEndpointURL(t *testing.T) {
	tests := []struct {
		name    string
		endpoint string
		wantErr bool
	}{
		{name: "http scheme", endpoint: "http://8.8.8.8/push", wantErr: true},
		{name: "loopback", endpoint: "https://127.0.0.1/push", wantErr: true},
		{name: "private", endpoint: "https://192.168.1.10/push", wantErr: true},
		{name: "metadata address", endpoint: "https://169.254.169.254/latest/meta-data/", wantErr: true},
		{name: "ipv6 loopback", endpoint: "https://[::1]/push", wantErr: true},
		{name: "public IP", endpoint: "https://8.8.8.8/push", wantErr: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := push.ValidateEndpointURL(context.Background(), tt.endpoint)
			if (err != nil) != tt.wantErr {
				t.Fatalf("push.ValidateEndpointURL() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestValidateEndpointURLRejectsMissingHost(t *testing.T) {
	if err := push.ValidateEndpointURL(context.Background(), "https:///push"); err == nil {
		t.Fatal("expected endpoint without host to be rejected")
	}
}

func TestValidateEndpointURLRejectsDNSResolvingToPrivateAddress(t *testing.T) {
	// localhost is guaranteed to resolve to a loopback address on supported systems.
	if err := push.ValidateEndpointURL(context.Background(), "https://localhost/push"); err == nil {
		t.Fatal("expected localhost endpoint to be rejected")
	}
}
  