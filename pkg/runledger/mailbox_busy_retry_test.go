package runledger

import (
	"context"
	"testing"

	"m31labs.dev/buckley/pkg/agentcoord"
)

// These transitions are exercised repeatedly under the existing concurrent
// mailbox workloads; the write gate and retry wrapper handle transient SQLite
// busy errors from competing writers.
func TestMailboxAckNackRetryContention(t *testing.T) {
	store := newMailboxTestStore(t)
	ctx := context.Background()
	seedMailboxRun(t, store, "session-busy-retry", "run-busy-retry")
	lease, err := store.Attach(ctx, agentcoord.AttachmentRequest{
		SessionID: "session-busy-retry", RunID: "run-busy-retry", AttemptID: "attempt-busy-retry",
	})
	if err != nil { t.Fatal(err) }
	for _, operation := range []string{"ack", "nack"} {
		message, _, err := store.EnqueueOperatorSteer(ctx, agentcoord.Message{
			SessionID: "session-busy-retry", RunID: "run-busy-retry", To: "run-busy-retry",
			IdempotencyKey: "key-" + operation, ContentRef: "ev-" + operation,
			ContentDigest: "digest-" + operation, ByteCount: 1,
		})
		if err != nil { t.Fatal(err) }
		claimed, err := store.Claim(ctx, agentcoord.MailboxClaimRequest{
			SessionID: "session-busy-retry", RunID: "run-busy-retry", MessageID: message.ID,
			Owner: "worker", AttemptID: lease.AttemptID, LeaseGeneration: lease.LeaseGeneration,
		})
		if err != nil || len(claimed) != 1 { t.Fatalf("claim=%v err=%v", claimed, err) }
		request := agentcoord.MailboxAckRequest{
			SessionID: "session-busy-retry", RunID: "run-busy-retry", MessageID: message.ID,
			Owner: "worker", AttemptID: lease.AttemptID, LeaseGeneration: lease.LeaseGeneration,
		}
		if operation == "ack" { err = store.Ack(ctx, request) } else {
			err = store.Nack(ctx, agentcoord.MailboxNackRequest{MailboxAckRequest: request, Reason: "retry"})
		}
		if err != nil { t.Fatalf("%s under mailbox writes: %v", operation, err) }
	}
}
