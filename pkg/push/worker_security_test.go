package push

import (
	"context"
	"net/http"
	"testing"

	"m31labs.dev/buckley/pkg/storage"
)

func TestSendRejectsNonHTTPSEndpoint(t *testing.T) {
	worker := &Worker{vapidKey: &VAPIDKeyPair{}}
	for _, endpoint := range []string{
		"http://push.example.test/endpoint",
		"file:///etc/passwd",
		"https:///missing-host",
	} {
		t.Run(endpoint, func(t *testing.T) {
			if err := worker.send(context.Background(), &storage.PushSubscription{Endpoint: endpoint}, nil); err == nil {
				t.Fatalf("send(%q) expected endpoint validation error", endpoint)
			}
		})
	}
}

func TestSSRFTransportRejectsNonPublicAddressesAndProxy(t *testing.T) {
	client := ssrfSafeHTTPClient()
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T, want *http.Transport", client.Transport)
	}
	if transport.Proxy != nil {
		t.Fatal("SSRF-safe transport must not use environment proxies")
	}

	for _, address := range []string{
		"127.0.0.1:443",
		"10.0.0.1:443",
		"169.254.1.1:443",
		"0.0.0.0:443",
		"224.0.0.1:443",
		"[::1]:443",
		"[fc00::1]:443",
		"[fe80::1]:443",
		"[ff02::1]:443",
	} {
		t.Run(address, func(t *testing.T) {
			conn, err := transport.DialContext(context.Background(), "tcp", address)
			if err == nil {
				conn.Close()
				t.Fatalf("DialContext(%q) unexpectedly connected", address)
			}
		})
	}
}

func TestHandleEventIgnoresStoppedWorker(t *testing.T) {
	worker := &Worker{}
	worker.handleEvent(context.Background(), storage.Event{Type: storage.EventApprovalExpired})
}

