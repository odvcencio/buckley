package containers

import "testing"

func TestFilterSecrets_SensitiveOverridesSafeSubstring(t *testing.T) {
	sm := NewSecretsManager(t.TempDir())
	tests := []struct {
		key       string
		wantKeep  bool
	}{
		{key: "PATH_SECRET"},
		{key: "HOME_TOKEN"},
		{key: "USER_APIKEY"},
		{key: "SHELL_AUTH"},
		{key: "MY_PASSWORD"},
		{key: "PATH", wantKeep: true},
		{key: "HOME", wantKeep: true},
		{key: "USER", wantKeep: true},
		{key: "SHELL", wantKeep: true},
		{key: "LANG", wantKeep: true},
		{key: "TERM", wantKeep: true},
		{key: "NORMAL_VAR", wantKeep: true},
	}

	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			filtered := sm.filterSecrets(map[string]string{tt.key: "value"})
			_, gotKeep := filtered[tt.key]
			if gotKeep != tt.wantKeep {
				t.Errorf("filterSecrets() kept %q = %t, want %t", tt.key, gotKeep, tt.wantKeep)
			}
		})
	}
}
