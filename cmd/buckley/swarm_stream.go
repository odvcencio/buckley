package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

func readSwarmStream(r io.Reader, id string, onWorker func(json.RawMessage)) ([]byte, error) {
	return readSwarmStreamLimit(r, id, onWorker, maxTailnetStdout)
}
func readSwarmStreamLimit(r io.Reader, id string, onWorker func(json.RawMessage), limit int) ([]byte, error) {
	if r == nil {
		err := errors.New("swarm stream: nil reader")
		return swarmPartial(nil, err), err
	}
	var workers []json.RawMessage
	seen := map[int]bool{}
	total := 0
	fail := func(err error) ([]byte, error) {
		return swarmPartial(workers, err), err
	}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 4096), limit+1)
	for scanner.Scan() {
		line := scanner.Bytes()
		var rec swarmReceiptLine
		if err := json.Unmarshal(line, &rec); err != nil {
			return fail(fmt.Errorf("swarm stream: invalid record: %w", err))
		}
		if rec.V != 1 {
			return fail(fmt.Errorf("swarm stream: unsupported version %d", rec.V))
		}
		if rec.ID != id {
			return fail(fmt.Errorf("swarm stream: id mismatch"))
		}
		if len(rec.Data) == 0 {
			return fail(errors.New("swarm stream: missing data"))
		}
		sum := sha256.Sum256(rec.Data)
		if !strings.EqualFold(rec.SHA256, hex.EncodeToString(sum[:])) {
			return fail(errors.New("swarm stream: sha256 mismatch"))
		}
		switch rec.Kind {
		case "worker":
			idx, err := swarmWorkerIndex(rec.Data)
			if err != nil {
				return fail(err)
			}
			if seen[idx] {
				return fail(fmt.Errorf("swarm stream: duplicate worker index %d", idx))
			}
			seen[idx] = true
			total += len(rec.Data)
			if total > limit {
				return fail(errors.New("swarm stream: worker data exceeds limit"))
			}
			raw := rec.Data
			workers = append(workers, raw)
			if onWorker != nil {
				onWorker(append(json.RawMessage(nil), raw...))
			}
		case "final":
			var manifest struct {
				Success bool                       `json:"success"`
				Error   string                     `json:"error"`
				Data    map[string]json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(rec.Data, &manifest); err != nil || manifest.Data == nil {
				return fail(errors.New("swarm stream: invalid final manifest"))
			}
			if workers == nil {
				workers = []json.RawMessage{}
			}
			var expected int
			var incomplete error
			if json.Unmarshal(manifest.Data["receipt_count"], &expected) != nil || expected != len(workers) {
				incomplete = fmt.Errorf("swarm stream: incomplete manifest, received %d worker receipts, expected %d", len(workers), expected)
			} else {
				for i := 0; i < expected; i++ {
					if !seen[i] {
						incomplete = fmt.Errorf("swarm stream: missing worker %d", i)
						break
					}
				}
			}
			if incomplete != nil {
				manifest.Success = false
				manifest.Error = strings.TrimSpace(manifest.Error + " " + incomplete.Error())
			}
			manifest.Data["workers"], _ = json.Marshal(workers)
			out, err := json.Marshal(manifest)
			if err != nil {
				return fail(err)
			}
			return out, incomplete
		default:
			return fail(fmt.Errorf("swarm stream: unknown kind %q", rec.Kind))
		}
	}
	if err := scanner.Err(); err != nil {
		return fail(fmt.Errorf("swarm stream: %w", err))
	}
	return fail(errors.New("swarm stream: EOF without final record"))
}

func swarmWorkerIndex(data json.RawMessage) (int, error) {
	var obj struct {
		Index *int `json:"index"`
	}
	if err := json.Unmarshal(data, &obj); err != nil || obj.Index == nil || *obj.Index < 0 || *obj.Index >= 64 {
		return 0, errors.New("swarm stream: invalid worker index")
	}
	return *obj.Index, nil
}

func swarmPartial(workers []json.RawMessage, err error) []byte {
	if workers == nil {
		workers = []json.RawMessage{}
	}
	payload := map[string]any{
		"success": false,
		"error":   err.Error(),
		"data":    map[string]any{"workers": workers},
	}
	b, _ := json.Marshal(payload)
	return b
}
