package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

const maxSharedCooldownDuration = 10 * time.Minute

type sharedCooldownRecord struct {
	UntilUnixNano int64 `json:"until_unix_nano"`
}

func sharedCooldownPath(key string) (string, bool) {
	dir, err := os.UserCacheDir()
	if err != nil || dir == "" {
		return "", false
	}
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(dir, "buckley", "cooldowns", hex.EncodeToString(sum[:8])+".json"), true
}

func readSharedCooldown(key string) time.Time {
	path, ok := sharedCooldownPath(key)
	if !ok {
		return time.Time{}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}
	}
	var rec sharedCooldownRecord
	if err := json.Unmarshal(data, &rec); err != nil || rec.UntilUnixNano <= 0 {
		return time.Time{}
	}
	until := time.Unix(0, rec.UntilUnixNano)
	now := time.Now()
	if !until.After(now) || until.Sub(now) > maxSharedCooldownDuration {
		return time.Time{}
	}
	return until
}

func writeSharedCooldown(key string, until time.Time) {
	now := time.Now()
	if !until.After(now) {
		return
	}
	if until.Sub(now) > maxSharedCooldownDuration {
		until = now.Add(maxSharedCooldownDuration)
	}
	path, ok := sharedCooldownPath(key)
	if !ok {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	if prev := readSharedCooldown(key); prev.After(until) {
		return
	}
	data, err := json.Marshal(sharedCooldownRecord{UntilUnixNano: until.UnixNano()})
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".cooldown-*")
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
	}
}
