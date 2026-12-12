package main

import (
	"encoding/json"
	"fmt"
	"os"

	"m31labs.dev/buckley/pkg/agentcoord"
)

const childUsagePathEnv = "BUCKLEY_CHILD_USAGE_PATH"

func takeChildUsagePath() string {
	path, ok := os.LookupEnv(childUsagePathEnv)
	if !ok {
		return ""
	}
	_ = os.Unsetenv(childUsagePathEnv)
	return path
}

func writeChildUsage(path string, usage *agentcoord.WorkerUsage) error {
	if path == "" || usage == nil {
		return nil
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("child usage path is not a regular file")
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("child usage file is not owner-only")
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	openedInfo, err := f.Stat()
	if err != nil {
		return err
	}
	if !openedInfo.Mode().IsRegular() || openedInfo.Mode().Perm()&0o077 != 0 || !os.SameFile(info, openedInfo) {
		return fmt.Errorf("child usage file is not a regular owner-only file")
	}
	if err := f.Truncate(0); err != nil {
		return err
	}
	return json.NewEncoder(f).Encode(usage)
}
