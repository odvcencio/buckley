package giturl

import (
	"context"
	"net"
	"testing"
)

func TestValidateCloneURLWithContext_AllowedLiteralIP(t *testing.T) {
	policy := ClonePolicy{
		DenyPrivateNetworks: true,
		AllowedHosts:        []string{"127.0.0.1"},
	}
	if err := ValidateCloneURLWithContext(context.Background(), policy, "https://127.0.0.1/org/repo.git"); err != nil {
		t.Fatalf("expected allowed literal IP, got %v", err)
	}
}

func TestValidateCloneURLWithContext_AllowedHostnameResolvingToPrivateIP(t *testing.T) {
	previous := lookupIPAddr
	lookupIPAddr = func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("10.0.0.1")}}, nil
	}
	t.Cleanup(func() { lookupIPAddr = previous })

	policy := ClonePolicy{
		DenyPrivateNetworks: true,
		ResolveDNS:          true,
		AllowedHosts:        []string{"github.example.com"},
	}
	err := ValidateCloneURLWithContext(context.Background(), policy, "https://github.example.com/org/repo.git")
	if err == nil {
		t.Fatal("expected hostname resolving to private IP to be rejected")
	}
}
