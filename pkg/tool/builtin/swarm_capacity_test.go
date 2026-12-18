package builtin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/overlay"
)

func TestSwarmPressure_CgroupAndHostHeadroom(t *testing.T) {
	for _, raw := range []string{"", "MemFree: 32 kB", "MemAvailable:", "MemAvailable: -1 kB", "MemAvailable: abc"} {
		if _, ok := parseHostMemAvailableMB(raw); ok {
			t.Errorf("accepted %q", raw)
		}
	}
	if mb, ok := parseHostMemAvailableMB("MemFree: 2 kB\nMemAvailable:   2048 kB\n"); !ok || mb != 2 {
		t.Fatalf("available = %d, %v", mb, ok)
	}

	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "build"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(file, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, file), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("build/memory.max", "max")
	write("build/memory.current", "1048576")
	write("build/memory.high", "4194304")
	write("memory.current", "3145728")
	write("memory.max", "5242880")
	write("cpu.max", "600000 100000")
	write("build/cpu.max", "250000 100000")
	write("build/cpu.stat", "nr_periods 23\nnr_throttled 9\n")
	p := swarmPressure{cpus: 20}
	p.applyCgroup(root, "build")
	if !p.memKnown || p.freeMB != 2 || p.cpus != 2 || p.throttled != 9 {
		t.Fatalf("parent cap and child quota: %+v", p)
	}
	p = swarmPressure{cpus: 1, freeMB: 1, memKnown: true}
	p.applyCgroup(root, "build")
	if p.freeMB != 1 || p.cpus != 1 {
		t.Fatalf("host cap: %+v", p)
	}
	write("build/memory.current", "5242880")
	p.applyCgroup(root, "build")
	if !p.memKnown || p.freeMB != 0 {
		t.Fatalf("over memory.high: %+v", p)
	}
}

func TestSwarmElastic_ThrottleHoldsRecovery(t *testing.T) {
	clk := swarmElasticClock{t: time.Unix(1700000000, 0)}
	var throttled uint64
	samples := 0
	s := newSwarmElasticScaler(swarmElasticConfig{
		Enabled: true, MaxConcurrency: 8, InitialConcurrency: 2, NowFn: clk.now,
		ReadPressure: func() swarmPressure { samples++; return swarmPressure{throttled: throttled} },
	})
	s.EffectiveLimit()
	s.RecordCompletion(true, false, false, time.Second, 8)
	if samples != 1 {
		t.Fatalf("sampled %d times in same second", samples)
	}
	throttled++
	clk.advance(time.Second)
	if changed, _, _, _ := s.RecordCompletion(true, false, false, time.Second, 8); changed {
		t.Fatal("grew under CPU throttling")
	}
	clk.advance(time.Second)
	if changed, _, n, _ := s.RecordCompletion(true, false, false, time.Second, 8); !changed || n != 4 {
		t.Fatalf("recovery changed=%v limit=%d", changed, n)
	}
}

func TestSwarmControl_ReportsAdmissionLimitAtStartup(t *testing.T) {
	t.Setenv("BUCKLEY_SCRATCH_DISABLED", "1")
	clk := swarmElasticClock{t: time.Unix(1700000000, 0)}
	var free atomic.Int64
	free.Store(1024)
	cfg := swarmElasticConfig{
		Enabled: true, MaxConcurrency: 12, MinConcurrency: 2, InitialConcurrency: 8, MinFreeMemMB: 1024, NowFn: clk.now,
		ReadPressure: func() swarmPressure { return swarmPressure{memKnown: true, freeMB: int(free.Load())} },
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ctrl, err := newSwarmController("swarm_pressure", t.TempDir(), shortControlDirForTest(t), nil, nil, ctx, cancel, nil, nil, swarmDefaults{},
		false, false, false, false, 0, "", "", cfg, false, false, "all", nil, []swarmWorker{{id: "w1"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ctrl.close)
	cli, err := NewSwarmControlClientFromSocket(ctrl.socketPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mb   int64
		want int
	}{{1024, 8}, {1023, 4}, {512, 4}, {511, 2}, {1024, 8}} {
		free.Store(tc.mb)
		snap, err := cli.Status(ctx)
		if err != nil || snap.MaxConcurrency != 12 || snap.ActiveConcurrencyLimit != tc.want || ctrl.scaler.EffectiveLimit() != tc.want {
			t.Fatalf("free=%dMB, configured=%d, active=%d, want %d: %v", tc.mb, snap.MaxConcurrency, snap.ActiveConcurrencyLimit, tc.want, err)
		}
		clk.advance(time.Second)
	}
}

func TestRunCombinedVerification_BoundedOutputAndDescendants(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix shell")
	}
	for _, tc := range []struct {
		name, script string
		timeout      time.Duration
		wantErr      error
	}{
		{"noisy failure", "printf first; head -c 150000 /dev/zero; printf last >&2; exit 7", 6 * time.Second, nil},
		{"timeout", "sleep 15 & wait", 200 * time.Millisecond, context.DeadlineExceeded},
		{"inherited pipe", "sleep 15 & exit 0", 6 * time.Second, exec.ErrWaitDelay},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), tc.timeout)
			defer cancel()
			out, code, err := runCombinedVerification(ctx, exec.CommandContext(ctx, "sh", "-c", tc.script))
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("error = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err == nil || code != 7 || len(out) > combinedVerificationOutputLimit || !strings.HasPrefix(out, "first") || !strings.HasSuffix(out, "last") || !strings.Contains(out, "output omitted") {
				t.Fatalf("code=%d err=%v bytes=%d", code, err, len(out))
			}
		})
	}
}

func TestSwarmVerifyTrain_GroupAdmission(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		overlap, cancel, fail bool
	}{
		{name: "disjoint"}, {name: "overlap", overlap: true}, {name: "cancel", cancel: true}, {name: "failure", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			timeout, stop := context.WithTimeout(t.Context(), 4*time.Second)
			defer stop()
			ctx, cancel := context.WithCancel(timeout)
			defer cancel()
			sem := make(chan struct{}, 2)
			train := newSwarmVerifyTrain(t.TempDir(), "", sem, 2)
			var tickets []*swarmVerifyTrainTicket
			for group := range 3 {
				cmd, ok := parseGoTestTrainCmd(fmt.Sprintf("go test -count=%d ./pkg/a", group+1))
				if !ok {
					t.Fatal("failed to parse go test")
				}
				for i := range 2 {
					path := fmt.Sprintf("g%d/f%d.go", group, i)
					if tc.overlap && i == 0 {
						path = "shared.go"
					}
					tickets = append(tickets, &swarmVerifyTrainTicket{
						cmd: cmd, ctx: ctx, changes: []overlay.FileChange{{RelPath: path}}, paths: map[string]bool{path: true},
						done: make(chan swarmVerifyTrainResult, 1),
					})
				}
			}
			entered, release := make(chan struct{}, 3), make(chan struct{})
			var active atomic.Int32
			train.execCombined = func(ctx context.Context, _ string, _ []overlay.FileChange) (string, int, error) {
				n := active.Add(1)
				defer active.Add(-1)
				if n > 2 || (tc.overlap && n > 1) || len(sem) == 0 {
					t.Errorf("active=%d slots=%d", n, len(sem))
				}
				entered <- struct{}{}
				select {
				case <-ctx.Done():
					return "", -1, ctx.Err()
				case <-release:
				}
				if tc.fail {
					return "FAIL", 1, nil
				}
				return "PASS", 0, nil
			}
			done := make(chan struct{})
			go func() { train.dispatchBatch(tickets); close(done) }()
			want := 2
			if tc.overlap {
				want = 1
			}
			for range want {
				select {
				case <-entered:
				case <-timeout.Done():
					t.Fatal("verification group stalled")
				}
			}
			if tc.cancel {
				cancel()
			} else {
				close(release)
			}
			select {
			case <-done:
			case <-timeout.Done():
				t.Fatal("verification group did not exit")
			}
			if len(sem) != 0 {
				t.Fatalf("leaked %d slots", len(sem))
			}
			for i, tk := range tickets {
				select {
				case res := <-tk.done:
					if res.rode != (!tc.cancel && !tc.fail) {
						t.Errorf("ticket %d rode=%v", i, res.rode)
					}
				default:
					t.Fatalf("ticket %d missing result", i)
				}
			}
		})
	}
}

func TestBuildCombinedVerifyFn_FailureAndCPUShare(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix shell")
	}
	t.Setenv("GOMAXPROCS", "6")
	verify := buildCombinedVerifyFn(t.TempDir(), `printf 'cpu=%s' "$GOMAXPROCS"; exit 7`, "", 2, 2)
	err := verify(t.Context(), nil, overlay.StructuralDelta{})
	if err == nil || !strings.Contains(err.Error(), "cpu=2") || !strings.Contains(err.Error(), "exit status 7") {
		t.Fatalf("verification failure: %v", err)
	}
}
