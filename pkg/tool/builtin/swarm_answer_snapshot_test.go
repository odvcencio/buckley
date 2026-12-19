package builtin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSwarmAnswerSnapshot_PreservesFullAnswer(t *testing.T) {
	controlDir := t.TempDir()
	answer := strings.Repeat("a", 40*1024)
	now := time.Now().UTC()
	ctrl := &swarmController{
		swarmID:    "snapshot-test",
		controlDir: controlDir,
		finishedAt: &now,
		records: []swarmRecord{{
			Index:   0,
			ID:      "worker-1",
			State:   "completed",
			Answer:  answer,
			Summary: answer,
		}},
	}

	ctrl.writeSnapshotLocked(ctrl.snapshotLocked())

	loaded, err := ReadSwarmStateFile(filepath.Join(controlDir, "state.json"))
	if err != nil {
		t.Fatalf("ReadSwarmStateFile: %v", err)
	}
	if got := loaded.Workers[0].Answer; got != answer {
		t.Fatalf("restored answer length = %d, want %d", len(got), len(answer))
	}
	answerPath := filepath.Join(controlDir, "answers", "worker-1.txt")
	if got, err := os.ReadFile(answerPath); err != nil {
		t.Fatalf("read answer file: %v", err)
	} else if string(got) != answer {
		t.Fatalf("answer file length = %d, want %d", len(got), len(answer))
	}
	info, err := os.Stat(answerPath)
	if err != nil {
		t.Fatalf("stat answer file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("answer file mode = %04o, want 0600", info.Mode().Perm())
	}
}

func TestSwarmAnswerSnapshot_StateJSONRemainsCompact(t *testing.T) {
	controlDir := t.TempDir()
	answer := strings.Repeat("b", 40*1024)
	now := time.Now().UTC()
	ctrl := &swarmController{
		swarmID:    "snapshot-test",
		controlDir: controlDir,
		finishedAt: &now,
		records: []swarmRecord{{
			Index:   0,
			ID:      "worker-1",
			State:   "completed",
			Answer:  answer,
			Summary: answer,
		}},
	}
	ctrl.writeSnapshotLocked(ctrl.snapshotLocked())

	data, err := os.ReadFile(filepath.Join(controlDir, "state.json"))
	if err != nil {
		t.Fatalf("read state.json: %v", err)
	}
	var onDisk SwarmStateSnapshot
	if err := json.Unmarshal(data, &onDisk); err != nil {
		t.Fatalf("decode state.json: %v", err)
	}
	storedAnswer := onDisk.Workers[0].Answer
	if len(storedAnswer) > swarmStateAnswerMaxBytes {
		t.Fatalf("state.json answer length = %d, want at most %d", len(storedAnswer), swarmStateAnswerMaxBytes)
	}
	if !strings.Contains(storedAnswer, "truncated in state snapshot") {
		t.Fatalf("state.json answer is missing truncation marker: %q", storedAnswer[len(storedAnswer)-min(len(storedAnswer), 100):])
	}
	if !strings.Contains(storedAnswer, "answers/") {
		t.Fatalf("state.json truncation marker does not point to answers directory: %q", storedAnswer[len(storedAnswer)-min(len(storedAnswer), 100):])
	}
}

func TestSwarmAnswerSnapshot_RejectsUnsafeWorkerIDs(t *testing.T) {
	for _, workerID := range []string{"..", "../escape"} {
		t.Run(workerID, func(t *testing.T) {
			controlDir := t.TempDir()
			now := time.Now().UTC()
			ctrl := &swarmController{
				swarmID:    "snapshot-test",
				controlDir: controlDir,
				finishedAt: &now,
				records: []swarmRecord{{
					Index:  0,
					ID:     workerID,
					State:  "completed",
					Answer: strings.Repeat("u", 40*1024),
				}},
			}
			ctrl.writeSnapshotLocked(ctrl.snapshotLocked())

			for _, path := range []string{
				filepath.Join(controlDir, ".txt"),
				filepath.Join(controlDir, "escape.txt"),
			} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("unsafe worker ID created a file outside answers directory at %q (err=%v)", path, err)
				}
			}
		})
	}
}
