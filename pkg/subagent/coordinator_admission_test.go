package subagent

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/evidence"
	"m31labs.dev/buckley/pkg/runledger"
)

type admissionProbe struct {
	agentcoord.AttachmentStore
	attaching atomic.Bool
	preflight atomic.Int32
}

func (p *admissionProbe) Current(ctx context.Context, session, run string) (agentcoord.AttachmentLease, error) {
	if !p.attaching.Load() {
		p.preflight.Add(1)
	}
	return p.AttachmentStore.Current(ctx, session, run)
}

func (p *admissionProbe) Attach(ctx context.Context, request agentcoord.AttachmentRequest) (agentcoord.AttachmentLease, error) {
	p.attaching.Store(true)
	return p.AttachmentStore.Attach(ctx, request)
}

func TestCoordinator_FreshRunAdmission(t *testing.T) {
	for _, tc := range []struct {
		name, run, attempt string
		checks             int32
	}{
		{"generated", "", "", 0},
		{"explicit run", "given", "", 1},
		{"explicit attempt", "", "attempt", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := evidence.New(filepath.Join(t.TempDir(), "ledger.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			ledger, err := runledger.NewWithDB(store.DB())
			if err != nil {
				t.Fatal(err)
			}
			probe := &admissionProbe{AttachmentStore: ledger}
			m := NewManager(runnerFunc(func(_ context.Context, _ Request, started func(int)) (string, error) {
				started(42)
				return "done", nil
			}), 1)
			defer m.Close()
			c := NewCoordinator(m, WithRunLedger(ledger), WithEvidence(store), withTestAttachmentStore(probe))
			r, err := c.Spawn(t.Context(), agentcoord.TaskSpec{ParentSessionID: "s", ID: "task", RunID: tc.run, AttemptID: tc.attempt, Task: "inspect"})
			if err != nil {
				t.Fatal(err)
			}
			done, err := c.Wait(t.Context(), r.ID)
			if err != nil || done.State != agentcoord.RunCompleted || probe.preflight.Load() != tc.checks {
				t.Fatalf("state=%s, preflight=%d, err=%v", done.State, probe.preflight.Load(), err)
			}
		})
	}
}

type conflictProbe struct {
	agentcoord.AttachmentStore
	elected agentcoord.AttachmentLease
}

func (p conflictProbe) Current(context.Context, string, string) (agentcoord.AttachmentLease, error) {
	return p.elected, nil
}

func (p conflictProbe) Attach(context.Context, agentcoord.AttachmentRequest) (agentcoord.AttachmentLease, error) {
	return agentcoord.AttachmentLease{}, runledger.ErrAttachmentConflict
}

func TestCoordinator_AdmissionHonorsConcurrentWinner(t *testing.T) {
	winning := agentcoord.AttachmentLease{RunID: "r", AttemptID: "other", LeaseGeneration: 2}
	c := &Coordinator{attachments: conflictProbe{elected: winning}, attachmentLease: 30 * time.Second}
	for _, fresh := range []bool{true, false} {
		l, owned, err := c.ensureSpawnAttachment(t.Context(), agentcoord.AgentTaskSpec{RunID: "r", SessionID: "s"}, fresh)
		if err != nil || owned || l.AttemptID != winning.AttemptID || l.LeaseGeneration != winning.LeaseGeneration {
			t.Fatalf("fresh=%v, election=%+v owned=%v err=%v", fresh, l, owned, err)
		}
	}
}
