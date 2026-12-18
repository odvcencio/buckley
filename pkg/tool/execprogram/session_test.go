package execprogram

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/evidence"
	"m31labs.dev/buckley/pkg/execmode"
	"m31labs.dev/buckley/pkg/runledger"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

func TestProgramSessions_LimitsAndExpiry(t *testing.T) {
	var store, other programSessions
	now := time.Now()
	for i := 0; i < maxProgramSessions; i++ {
		name := fmt.Sprint(i)
		if _, err := store.acquire(name, now); err != nil {
			t.Fatal(err)
		}
		store.release(name, programSession{stdout: "data", outputID: "id", expires: now.Add(programSessionTTL)})
	}
	if _, err := store.acquire("extra", now); err == nil {
		t.Fatal("session bound not enforced")
	}
	prior, err := store.acquire("0", now)
	if err != nil || prior.stdout != "data" {
		t.Fatalf("prior=%+v, %v", prior, err)
	}
	if _, err := store.acquire("0", now.Add(programSessionTTL)); err == nil {
		t.Fatal("active invocation was not protected against concurrent calls")
	}
	if entry, err := other.acquire("0", now); err != nil || entry.outputID != "" {
		t.Fatalf("cross-tool state: %+v %v", entry, err)
	}
	store.release("0", prior)
	if entry, err := store.acquire("0", now.Add(programSessionTTL)); err != nil || entry.outputID != "" {
		t.Fatalf("expired state: %+v %v", entry, err)
	}
	if _, err := store.acquire("extra", now.Add(programSessionTTL)); err != nil {
		t.Fatalf("expired slots not released: %v", err)
	}
}

func TestProgramTool_RejectsInvalidSessions(t *testing.T) {
	program := &ProgramTool{}
	for _, params := range []map[string]any{
		{"reset_session": true}, {"session": false}, {"session": "../path"}, {"session": strings.Repeat("a", 65)},
		{"session": "name", "reset_session": "yes"}, {"session": "name", "language": "fw"},
	} {
		result, err := program.Execute(params)
		if err != nil || result.Success || !strings.Contains(result.Error, "session") {
			t.Errorf("invalid session %+v: %+v %v", params, result, err)
		}
	}
}

func TestProgramTool_SessionSandbox(t *testing.T) {
	if execmode.DetectIsolation() != execmode.IsolationBwrap {
		t.Skip("bubblewrap not available")
	}
	ctx := context.Background()
	ev, err := evidence.New(filepath.Join(t.TempDir(), "evidence.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ev.Close() })
	ledger, err := runledger.NewWithDB(ev.DB())
	if err != nil {
		t.Fatal(err)
	}
	run, err := ledger.StartRun(ctx, runledger.AgentRun{SessionID: "session-test", Backend: "code-mode"})
	if err != nil {
		t.Fatal(err)
	}
	program, err := NewProgramTool(t.TempDir(), ledger, ev, run.RunID, "session-test", nil)
	if err != nil {
		t.Fatal(err)
	}
	const source = `package main
import ("fmt";"os";"io")
func main() {
    if _,err:=os.Stat("/tmp/previous");err==nil{panic("scratch leaked")}
    if err:=os.WriteFile("/tmp/previous",[]byte("test"),0600);err!=nil{panic(err)}
    data,err:=io.ReadAll(os.Stdin);if err!=nil{panic(err)}
    fmt.Printf("%s+",data)
}`
	call := func(params map[string]any, want string) *builtin.Result {
		t.Helper()
		result, err := program.ExecuteWithContext(ctx, params)
		if err != nil || result == nil || !result.Success || result.Data["stdout"] != want {
			t.Fatalf("expected stdout %q, got %+v, %v", want, result, err)
		}
		return result
	}
	first := call(map[string]any{"source": source, "session": "current"}, "+")
	call(map[string]any{"source": source, "session": "other"}, "+")
	call(map[string]any{"source": source}, "+")
	for _, invalid := range []string{
		"package main\nimport \"os\"\nfunc main(){os.Exit(3)}",
		"package main\nimport (\"fmt\";\"strings\")\nfunc main(){fmt.Print(strings.Repeat(\"x\",131073))}",
	} {
		result, err := program.Execute(map[string]any{"session": "current", "source": invalid, "reset_session": true})
		if err != nil || result.Success {
			t.Fatal("failure/truncation treated as successful session output")
		}
	}
	second := call(map[string]any{"reuse": first.Data["program_evidence"], "session": "current"}, "++")
	if second.Data["input_evidence"] != first.Data["output_evidence"] {
		t.Fatal("missing input evidence")
	}
	events, err := ledger.ListEvents(ctx, runledger.EventQuery{RunID: run.RunID})
	if err != nil {
		t.Fatal(err)
	}
	linked := 0
	for _, e := range events {
		if e.ID == second.Data["execution_id"] || e.Payload["execution_id"] == second.Data["execution_id"] {
			if e.Payload["input_evidence"] != first.Data["output_evidence"] || e.Payload["session"] != "current" || !slices.Contains(e.EvidenceIDs, first.Data["output_evidence"].(string)) {
				t.Fatalf("broken session provenance: %+v", e)
			}
			linked++
		}
	}
	if linked != 2 {
		t.Fatalf("expected linked start and finish, got %d", linked)
	}
	program.ledger = &failingExecutionLedger{Store: ledger, failType: "exec_program.finished"}
	if result, err := program.Execute(map[string]any{"source": source, "session": "current"}); err == nil || result != nil {
		t.Fatal("expected audit failure")
	}
	program.ledger = ledger
	call(map[string]any{"source": source, "session": "current"}, "+++")
	call(map[string]any{"source": source, "session": "current", "reset_session": true}, "+")
	if result, err := program.Execute(map[string]any{"session": "current", "reset_session": true}); err != nil || !result.Success {
		t.Fatalf("reset: %+v, %v", result, err)
	}
	call(map[string]any{"source": source, "session": "current"}, "+")
	if _, err := program.runner.RunWithInput(ctx, source, strings.Repeat("x", 131073)); err == nil {
		t.Fatal("oversized input accepted")
	}
}
