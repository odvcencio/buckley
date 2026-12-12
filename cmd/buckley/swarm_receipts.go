package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

const maxSwarmJournalSize = 96 << 20

type swarmJournal struct {
	id     string
	f      *os.File
	mu     sync.Mutex
	closed bool
	size   int64
}

type swarmReceiptLine struct {
	V      int             `json:"v"`
	ID     string          `json:"id"`
	Kind   string          `json:"kind"`
	SHA256 string          `json:"sha256"`
	Data   json.RawMessage `json:"data"`
}

func validateSwarmJournalID(id string) error {
	if len(id) != 32 {
		return fmt.Errorf("invalid swarm journal id")
	}
	for _, c := range id {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return fmt.Errorf("invalid swarm journal id")
		}
	}
	return nil
}

func swarmJournalPath(id string) (string, error) {
	if err := validateSwarmJournalID(id); err != nil {
		return "", err
	}
	status, root, _, err := projectTrustStatusForPath(".")
	if err != nil {
		return "", err
	}
	if status != projectTrustTrusted {
		return "", fmt.Errorf("swarm receipts require trusted project")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	h := sha256.Sum256([]byte(abs))
	dir := filepath.Join(cacheDir, "buckley", "receipts", hex.EncodeToString(h[:]))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return "", fmt.Errorf("swarm receipts require a private directory")
	}
	return filepath.Join(dir, id+".jsonl"), nil
}

func openSwarmJournal(id string) (*swarmJournal, error) {
	path, err := swarmJournalPath(id)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, fmt.Errorf("open swarm journal: %w", err)
	}
	return &swarmJournal{id: id, f: f}, nil
}

func (j *swarmJournal) emit(kind string, data json.RawMessage) error {
	if j == nil || j.f == nil {
		return fmt.Errorf("swarm journal is closed")
	}
	if kind != "worker" && kind != "final" {
		return fmt.Errorf("invalid swarm receipt kind %q", kind)
	}
	if len(data) == 0 {
		return fmt.Errorf("swarm receipt data is empty")
	}
	compactBytes, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("swarm receipt data: %w", err)
	}
	h := sha256.Sum256(compactBytes)
	line, err := json.Marshal(swarmReceiptLine{V: 1, ID: j.id, Kind: kind, SHA256: hex.EncodeToString(h[:]), Data: json.RawMessage(compactBytes)})
	if err != nil {
		return err
	}
	line = append(line, '\n')
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return fmt.Errorf("swarm journal is closed")
	}
	if j.size+int64(len(line)) > maxSwarmJournalSize {
		return fmt.Errorf("swarm journal exceeds %d bytes", int64(maxSwarmJournalSize))
	}
	if _, err := j.f.Write(line); err != nil {
		return fmt.Errorf("write swarm journal: %w", err)
	}
	if err := j.f.Sync(); err != nil {
		return fmt.Errorf("sync swarm journal: %w", err)
	}
	j.size += int64(len(line))
	if _, err := os.Stdout.Write(line); err != nil {
		return fmt.Errorf("write swarm receipt to stdout: %w", err)
	}
	return nil
}

func (j *swarmJournal) Close() error {
	if j == nil || j.f == nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return nil
	}
	j.closed = true
	err := j.f.Close()
	j.f = nil
	return err
}

func recoverSwarmJournal(id string) error {
	path, err := swarmJournalPath(id)
	if err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("invalid swarm journal file")
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("recover swarm journal: %w", err)
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		return err
	}
	if info.Size() > maxSwarmJournalSize {
		return fmt.Errorf("swarm journal exceeds %d bytes", int64(maxSwarmJournalSize))
	}
	out, readErr := readSwarmStreamLimit(io.LimitReader(f, maxSwarmJournalSize), id, nil, maxSwarmJournalSize)
	if _, err := os.Stdout.Write(append(out, '\n')); err != nil {
		return err
	}
	return readErr
}
