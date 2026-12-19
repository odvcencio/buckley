package eusocia

import "testing"

func TestReadOnlyWorkerProfilesAllowGitHistoryTools(t *testing.T) {
	profiles := []string{"recon", "auditor", "debugger", "review"}
	gitTools := []string{"git_log", "git_blame", "git_status"}

	for _, name := range profiles {
		t.Run(name, func(t *testing.T) {
			profile, ok := ResolveWorkerProfile(name)
			if !ok {
				t.Fatalf("ResolveWorkerProfile(%q) did not find a profile", name)
			}

			allowed := make(map[string]bool, len(profile.AllowedTools))
			for _, tool := range profile.AllowedTools {
				allowed[tool] = true
			}
			for _, tool := range gitTools {
				if !allowed[tool] {
					t.Errorf("profile %q does not allow %q", name, tool)
				}
			}
		})
	}
}

func TestReadOnlyWorkerProfilesDoNotAllowWriteTools(t *testing.T) {
	writeTools := []string{"edit_file", "write_file", "apply_patch", "edit_decl", "edit_decls", "run_shell"}

	for _, profile := range ListWorkerProfiles() {
		if profile.WriteScope != ProfileWriteNone {
			continue
		}
		profile := profile
		t.Run(profile.Name, func(t *testing.T) {
			allowed := make(map[string]bool, len(profile.AllowedTools))
			for _, tool := range profile.AllowedTools {
				allowed[tool] = true
			}
			for _, tool := range writeTools {
				if allowed[tool] {
					t.Errorf("read-only profile %q allows write tool %q", profile.Name, tool)
				}
			}
		})
	}
}
