package builtin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/overlay"
)

func TestSwarmArtifacts_CompressionAndLegacyFallback(t *testing.T) {
	ctlDir := t.TempDir()

	// Resume snapshot zstd round-trip replaces legacy resume.json.
	legacyResume := filepath.Join(ctlDir, "resume.json")
	if err := os.WriteFile(legacyResume, []byte(`{"version":1,"swarm_id":"legacy","work_dir":"/tmp/w"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctrl := &swarmController{
		swarmID:    "swarm-zst",
		workDir:    t.TempDir(),
		controlDir: ctlDir,
		workers:    []swarmWorker{{id: "w0"}, {id: "w1"}},
		records:    []swarmRecord{{Index: 0, ID: "w0", RunID: "run-0"}, {Index: 1, ID: "w1"}},
		succeeded:  []bool{true, false},
	}
	ctrl.writeResumeSnapshot("worker 1 failed")

	if _, err := os.Stat(legacyResume); !os.IsNotExist(err) {
		t.Fatalf("expected legacy resume.json removed after zstd write, err=%v", err)
	}
	gotResume, err := ReadSwarmResumeFile(ctlDir)
	if err != nil {
		t.Fatalf("ReadSwarmResumeFile(.zst): %v", err)
	}
	if gotResume.SwarmID != "swarm-zst" || len(gotResume.RemainingIndices) != 1 || gotResume.RemainingIndices[0] != 1 {
		t.Fatalf("unexpected resume snapshot: %+v", gotResume)
	}

	// Legacy resume.json fallback when .zst does not exist.
	legacyDir := t.TempDir()
	legacyBytes, _ := json.Marshal(swarmResumeSnapshot{Version: 1, SwarmID: "legacy-only", RemainingIndices: []int{0}})
	if err := os.WriteFile(filepath.Join(legacyDir, "resume.json"), legacyBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	gotLegacy, err := ReadSwarmResumeFile(legacyDir)
	if err != nil || gotLegacy.SwarmID != "legacy-only" {
		t.Fatalf("legacy ReadSwarmResumeFile failed: snap=%+v err=%v", gotLegacy, err)
	}

	// Partial overlay zstd write, legacy cleanup, and legacy read fallback.
	partial := []overlay.FileChange{{
		RelPath:    "pkg/a.go",
		Base:       []byte("package a\n"),
		BaseExists: true,
		After:      []byte(strings.Repeat("package a\n// line\n", 100)),
	}}
	legacyPartial := filepath.Join(ctlDir, "partials", "w1.json")
	if err := os.MkdirAll(filepath.Dir(legacyPartial), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPartial, []byte(`[]`), 0o600); err != nil {
		t.Fatal(err)
	}
	persistPartialOverlay(ctlDir, "w1", partial)
	if _, err := os.Stat(legacyPartial); !os.IsNotExist(err) {
		t.Fatalf("expected legacy partial w1.json removed, err=%v", err)
	}
	loaded := loadPersistedPartialOverlays(ctlDir, []swarmWorker{{id: "w1"}})
	if len(loaded[0]) != 1 || loaded[0][0].RelPath != "pkg/a.go" {
		t.Fatalf("loaded zst partials mismatch: %+v", loaded)
	}
	removePartialOverlay(ctlDir, "w1")
	if _, err := os.Stat(filepath.Join(ctlDir, "partials", "w1.json.zst")); !os.IsNotExist(err) {
		t.Fatalf("removePartialOverlay left zst file behind: %v", err)
	}

	// Legacy uncompressed partial fallback.
	legacyPartialDir := t.TempDir()
	rawPartial, _ := json.Marshal(partial)
	if err := os.MkdirAll(filepath.Join(legacyPartialDir, "partials"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyPartialDir, "partials", "w0.json"), rawPartial, 0o600); err != nil {
		t.Fatal(err)
	}
	loadedLegacy := loadPersistedPartialOverlays(legacyPartialDir, []swarmWorker{{id: "w0"}})
	if len(loadedLegacy[0]) != 1 || loadedLegacy[0][0].RelPath != "pkg/a.go" {
		t.Fatalf("legacy partial fallback mismatch: %+v", loadedLegacy)
	}
}

func TestSwarmArtifacts_StateCompactionAndCloseCleanup(t *testing.T) {
	base := t.TempDir()
	cleanDir := filepath.Join(base, "swarm_clean")
	if err := os.MkdirAll(filepath.Join(cleanDir, "partials"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cleanDir, "scratch.csdb"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cleanDir, "partials", "w0.json.zst"), []byte("zst"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cleanDir, "scratch.csdb", "data"), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cleanDir, "resume.json.zst"), []byte("res"), 0o600); err != nil {
		t.Fatal(err)
	}

	longText := strings.Repeat("x", swarmStateAnswerMaxBytes+500)
	now := time.Now().UTC()
	ctrl := &swarmController{
		swarmID:    "swarm_clean",
		controlDir: cleanDir,
		finishedAt: &now,
		records: []swarmRecord{{
			Index:   0,
			Answer:  "identical short answer",
			Summary: "identical short answer",
		}, {
			Index:   1,
			Answer:  longText,
			Summary: "distinct summary",
		}},
	}
	ctrl.writeSnapshotLocked(ctrl.snapshotLocked())
	// Caller slice must stay untouched.
	if ctrl.records[0].Summary != "identical short answer" || len(ctrl.records[1].Answer) != len(longText) {
		t.Fatalf("writeSnapshotLocked mutated caller records")
	}

	loaded, err := ReadSwarmStateFile(filepath.Join(cleanDir, "state.json"))
	if err != nil {
		t.Fatalf("ReadSwarmStateFile: %v", err)
	}
	if loaded.Workers[0].Summary != "identical short answer" {
		t.Fatalf("expected Summary restored from Answer, got %q", loaded.Workers[0].Summary)
	}
	if len(loaded.Workers[1].Answer) > swarmStateAnswerMaxBytes || !strings.Contains(loaded.Workers[1].Answer, "truncated in state snapshot") {
		t.Fatalf("expected truncated Answer <= %d, got len=%d", swarmStateAnswerMaxBytes, len(loaded.Workers[1].Answer))
	}

	ctrl.close()
	for _, rel := range []string{"partials", "scratch.csdb", "resume.json.zst"} {
		if _, err := os.Stat(filepath.Join(cleanDir, rel)); !os.IsNotExist(err) {
			t.Fatalf("expected %s cleaned up on clean close, err=%v", rel, err)
		}
	}
	if _, err := os.Stat(filepath.Join(cleanDir, "state.json")); err != nil {
		t.Fatalf("expected state.json retained on clean close: %v", err)
	}

	// Failed swarm keeps resume/partials so user can --resume.
	failedDir := filepath.Join(base, "swarm_failed")
	if err := os.MkdirAll(filepath.Join(failedDir, "partials"), 0o700); err != nil {
		t.Fatal(err)
	}
	persistPartialOverlay(failedDir, "w0", []overlay.FileChange{{RelPath: "f.go", After: []byte("pkg")}})
	failedCtrl := &swarmController{
		swarmID:    "swarm_failed",
		controlDir: failedDir,
		finishedAt: &now,
		groupErr:   "worker failed",
		workers:    []swarmWorker{{id: "w0"}},
		records:    []swarmRecord{{Index: 0, ID: "w0"}},
		succeeded:  []bool{false},
	}
	failedCtrl.writeResumeSnapshot("worker failed")
	failedCtrl.close()
	if _, err := os.Stat(filepath.Join(failedDir, "resume.json.zst")); err != nil {
		t.Fatalf("failed swarm dropped resume.json.zst: %v", err)
	}
	if _, err := os.Stat(filepath.Join(failedDir, "partials", "w0.json.zst")); err != nil {
		t.Fatalf("failed swarm dropped partial overlay: %v", err)
	}
}

func TestPruneSwarmControlDirs_RetentionAndLiveProtection(t *testing.T) {
	cacheBase := t.TempDir()
	repoDir := filepath.Join(cacheBase, "repo1")
	now := time.Now().UTC()

	writeState := func(id, state string, pid int, updated time.Time, payloadBytes int) string {
		dir := filepath.Join(repoDir, id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		snap := SwarmStateSnapshot{
			SwarmID:   id,
			State:     state,
			PID:       pid,
			UpdatedAt: updated,
		}
		raw, _ := json.Marshal(snap)
		if err := os.WriteFile(filepath.Join(dir, "state.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if payloadBytes > 0 {
			if err := os.WriteFile(filepath.Join(dir, "extra.bin"), make([]byte, payloadBytes), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}

	// Active running swarm owned by this live process must NEVER be pruned even with old timestamp.
	liveDir := writeState("swarm_live", "running", os.Getpid(), now.Add(-30*24*time.Hour), 1024)
	// Dead-PID "running" swarm CAN be pruned.
	deadStaleDir := writeState("swarm_dead_stale", "running", 99999999, now.Add(-10*24*time.Hour), 2048)
	// Recent finished swarms: keep newest 2, prune older #3 by count and old by age.
	keep1 := writeState("swarm_new_1", "completed", os.Getpid(), now.Add(-1*time.Hour), 512)
	keep2 := writeState("swarm_new_2", "completed", os.Getpid(), now.Add(-2*time.Hour), 512)
	excess3 := writeState("swarm_old_3", "completed", os.Getpid(), now.Add(-3*time.Hour), 4096)

	dry, err := PruneAllSwarmControlDirs(cacheBase, 2, 7*24*time.Hour, true)
	if err != nil {
		t.Fatalf("PruneAllSwarmControlDirs(dryRun): %v", err)
	}
	if dry.ReposScanned != 1 || dry.DirsRemoved != 2 || dry.BytesReclaimed <= 6144 {
		t.Fatalf("unexpected dry prune report: %+v", dry)
	}
	for _, d := range []string{liveDir, deadStaleDir, keep1, keep2, excess3} {
		if _, err := os.Stat(d); err != nil {
			t.Fatalf("dry run modified %s: %v", d, err)
		}
	}

	realReport, err := PruneAllSwarmControlDirs(cacheBase, 2, 7*24*time.Hour, false)
	if err != nil {
		t.Fatalf("PruneAllSwarmControlDirs(real): %v", err)
	}
	if realReport.DirsRemoved != 2 || realReport.BytesReclaimed != dry.BytesReclaimed {
		t.Fatalf("unexpected real prune report: %+v (dry=%+v)", realReport, dry)
	}
	for _, mustKeep := range []string{liveDir, keep1, keep2} {
		if _, err := os.Stat(mustKeep); err != nil {
			t.Fatalf("expected %s preserved, err=%v", fmt.Sprint(mustKeep), err)
		}
	}
	for _, mustDrop := range []string{deadStaleDir, excess3} {
		if _, err := os.Stat(mustDrop); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed, err=%v", mustDrop, err)
		}
	}

	// Orphaned workspace swarm dir is pruned even when fresh and within maxKeep; empty repo root is cleaned up.
	orphanRepoDir := filepath.Join(cacheBase, "repo_orphan")
	orphanSwarmDir := filepath.Join(orphanRepoDir, "swarm_orphan")
	if err := os.MkdirAll(orphanSwarmDir, 0o700); err != nil {
		t.Fatal(err)
	}
	missingWS := filepath.Join(t.TempDir(), "deleted-workspace")
	orphanRaw, _ := json.Marshal(SwarmStateSnapshot{
		SwarmID:   "swarm_orphan",
		WorkDir:   missingWS,
		State:     "completed",
		PID:       os.Getpid(),
		UpdatedAt: now,
	})
	if err := os.WriteFile(filepath.Join(orphanSwarmDir, "state.json"), orphanRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	orphanReport, err := PruneAllSwarmControlDirs(cacheBase, 10, 7*24*time.Hour, false)
	if err != nil {
		t.Fatalf("PruneAllSwarmControlDirs(orphan): %v", err)
	}
	if orphanReport.DirsRemoved != 1 {
		t.Fatalf("expected 1 orphaned dir removed, got %+v", orphanReport)
	}
	if _, err := os.Stat(orphanRepoDir); !os.IsNotExist(err) {
		t.Fatalf("expected empty orphan repo dir removed, got err=%v", err)
	}
}
