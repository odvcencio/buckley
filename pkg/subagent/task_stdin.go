package subagent

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

const ChildTaskStdinEnv = "BUCKLEY_SUBAGENT_TASK_STDIN_V1"
const ChildTaskStdinMarker = "1"
const MaxChildTaskBytes = 256 * 1024
const childTaskSentinelPrefix = "buckley-stdin-task:v1:"

func ChildTaskSentinel(task string) string {
	sum := sha256.Sum256([]byte(task))
	return childTaskSentinelPrefix + hex.EncodeToString(sum[:])
}

func ParseChildTaskSentinel(arg string) (string, bool) {
	if !strings.HasPrefix(arg, childTaskSentinelPrefix) {
		return "", false
	}
	hash := strings.TrimPrefix(arg, childTaskSentinelPrefix)
	if len(hash) != 64 {
		return "", false
	}
	if _, err := hex.DecodeString(hash); err != nil {
		return "", false
	}
	return hash, true
}

func ResolveChildTaskFromStdin(taskArg, marker string, r io.Reader) (string, error) {
	hash, ok := ParseChildTaskSentinel(taskArg)
	if !ok {
		return taskArg, nil
	}
	if marker != ChildTaskStdinMarker {
		return "", fmt.Errorf("subagent stdin task marker missing or invalid")
	}
	if r == nil {
		return "", fmt.Errorf("subagent stdin task reader missing")
	}
	data, err := io.ReadAll(io.LimitReader(r, MaxChildTaskBytes+1))
	if err != nil {
		return "", fmt.Errorf("read subagent stdin task: %w", err)
	}
	if len(data) > MaxChildTaskBytes {
		return "", fmt.Errorf("subagent stdin task exceeds %d bytes", MaxChildTaskBytes)
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("subagent stdin task is not valid UTF-8")
	}
	sum := sha256.Sum256(data)
	if !strings.EqualFold(hex.EncodeToString(sum[:]), hash) {
		return "", fmt.Errorf("subagent stdin task hash mismatch")
	}
	return string(data), nil
}
