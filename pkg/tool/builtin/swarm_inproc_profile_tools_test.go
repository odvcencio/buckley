package builtin

import (
	"testing"

	"m31labs.dev/buckley/pkg/eusocia"
)

func TestInProcReadOnlyProfilesHaveSupportedTools(t *testing.T) {
	for _, profile := range eusocia.ListWorkerProfiles() {
		if profile.WriteScope != eusocia.ProfileWriteNone {
			continue
		}
		t.Run(profile.Name, func(t *testing.T) {
			for _, name := range profile.AllowedTools {
				if !inProcSupportedTools[name] {
					t.Errorf("read-only profile %q tool %q is not marked in-process supported", profile.Name, name)
				}
				if tool := instantiateInProcTool(name); tool == nil {
					t.Errorf("read-only profile %q tool %q has no in-process factory", profile.Name, name)
				}
			}
		})
	}
}
