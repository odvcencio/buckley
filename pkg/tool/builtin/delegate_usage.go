package builtin

import (
	"encoding/json"
	"io"
	"os"

	"m31labs.dev/buckley/pkg/agentcoord"
)

const childUsagePathEnv = "BUCKLEY_CHILD_USAGE_PATH"
const maxChildUsageBytes = 64 * 1024

func readChildUsageFile(path string) *agentcoord.WorkerUsage {
	if path == "" {
		return nil
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	openedInfo, err := f.Stat()
	if err != nil || !openedInfo.Mode().IsRegular() || openedInfo.Mode().Perm()&0o077 != 0 || !os.SameFile(info, openedInfo) {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, maxChildUsageBytes+1))
	if err != nil || len(data) > maxChildUsageBytes {
		return nil
	}
	usage := agentcoord.WorkerUsage{InputTokens: -1, OutputTokens: -1}
	if json.Unmarshal(data, &usage) != nil {
		return nil
	}
	if usage.InputTokens < 0 || usage.OutputTokens < 0 || usage.ModelRequests < 0 || usage.StreamRetries < 0 || usage.ToolCalls < 0 {
		return nil
	}
	return &usage
}
