package push

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/storage"
)

func TestSendToSubscriptionsRedactsEndpoint(t *testing.T) {
	endpoint := "https://push.example.test/send/private-secret-token-123456789"
	hash := sha256.Sum256([]byte(endpoint))
	wantHash := hex.EncodeToString(hash[:])[:12]

	var logs bytes.Buffer
	originalOutput := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(originalOutput)

	worker := &Worker{}
	worker.sendFn = func(context.Context, *storage.PushSubscription, []byte) error {
		return context.DeadlineExceeded
	}
	if err := worker.sendToSubscriptions(context.Background(), []*storage.PushSubscription{{Endpoint: endpoint}}, &Payload{}); err == nil {
		t.Fatal("sendToSubscriptions() expected an error")
	}

	got := logs.String()
	if !strings.Contains(got, "endpoint_hash="+wantHash) {
		t.Errorf("log does not contain stable endpoint hash %q: %s", wantHash, got)
	}
	if strings.Contains(got, endpoint) || strings.Contains(got, "private-secret-token-123456789") {
		t.Errorf("log leaked endpoint URL or secret token: %s", got)
	}
}

func TestRedactedEndpointID(t *testing.T) {
	endpoint := "https://push.example.test/send/token"
	hash := sha256.Sum256([]byte(endpoint))
	want := hex.EncodeToString(hash[:])[:12]
	if got := redactedEndpointID(endpoint); got != want {
		t.Fatalf("redactedEndpointID() = %q, want %q", got, want)
	}
}

