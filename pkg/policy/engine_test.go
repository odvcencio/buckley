package policy

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestCategorizeToolCall(t *testing.T) {
	tests := []struct {
		name     string
		call     ToolCall
		expected ToolCategory
	}{
		{
			name:     "read file",
			call:     ToolCall{Name: "read_file"},
			expected: CategoryFileRead,
		},
		{
			name:     "write file",
			call:     ToolCall{Name: "write_file"},
			expected: CategoryFileWrite,
		},
		{
			name:     "edit file",
			call:     ToolCall{Name: "edit_file"},
			expected: CategoryFileWrite,
		},
		{
			name:     "run shell",
			call:     ToolCall{Name: "run_shell"},
			expected: CategoryShell,
		},
		{
			name:     "bash command",
			call:     ToolCall{Name: "bash"},
			expected: CategoryShell,
		},
		{
			name:     "run code",
			call:     ToolCall{Name: "run_code"},
			expected: CategoryShell,
		},
		{
			name:     "git status",
			call:     ToolCall{Name: "git_status"},
			expected: CategoryGit,
		},
		{
			name:     "search files",
			call:     ToolCall{Name: "search_files"},
			expected: CategorySearch,
		},
		{
			name:     "grep content",
			call:     ToolCall{Name: "grep"},
			expected: CategorySearch,
		},
		{
			name:     "http fetch",
			call:     ToolCall{Name: "http_fetch"},
			expected: CategoryNetwork,
		},
		{
			name:     "unknown tool",
			call:     ToolCall{Name: "custom_tool"},
			expected: CategoryUnknown,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := categorizeToolCall(tt.call)
			if got != tt.expected {
				t.Errorf("categorizeToolCall() = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestMatchesCondition(t *testing.T) {
	tests := []struct {
		name      string
		call      ToolCall
		condition string
		expected  bool
	}{
		{
			name: "touches secrets - env file",
			call: ToolCall{
				Name:  "write_file",
				Input: map[string]any{"path": "/app/.env"},
			},
			condition: string(RiskTouchesSecrets),
			expected:  true,
		},
		{
			name: "touches secrets - credentials",
			call: ToolCall{
				Name:  "read_file",
				Input: map[string]any{"path": "/home/user/credentials.json"},
			},
			condition: string(RiskTouchesSecrets),
			expected:  true,
		},
		{
			name: "destructive - rm rf",
			call: ToolCall{
				Name:     "run_shell",
				Input:    map[string]any{"command": "rm -rf /tmp/build"},
				Category: CategoryShell,
			},
			condition: string(RiskDestructive),
			expected:  true,
		},
		{
			name: "destructive - DROP TABLE",
			call: ToolCall{
				Name:     "run_shell",
				Input:    map[string]any{"command": "sqlite3 db.sqlite 'DROP TABLE users'"},
				Category: CategoryShell,
			},
			condition: string(RiskDestructive),
			expected:  true,
		},
		{
			name: "external network - curl",
			call: ToolCall{
				Name:  "run_shell",
				Input: map[string]any{"command": "curl https://api.example.com/data"},
			},
			condition: string(RiskExternalNetwork),
			expected:  true,
		},
		{
			name: "external network - localhost allowed",
			call: ToolCall{
				Name:  "run_shell",
				Input: map[string]any{"command": "curl http://localhost:8080/health"},
			},
			condition: string(RiskExternalNetwork),
			expected:  false,
		},
		{
			name: "modifies git - commit",
			call: ToolCall{
				Name:  "run_shell",
				Input: map[string]any{"command": "git commit -m 'test'"},
			},
			condition: string(RiskModifiesGit),
			expected:  true,
		},
		{
			name: "modifies git - push",
			call: ToolCall{
				Name:  "run_shell",
				Input: map[string]any{"command": "git push origin main"},
			},
			condition: string(RiskModifiesGit),
			expected:  true,
		},
		{
			name: "installs package - npm",
			call: ToolCall{
				Name:  "run_shell",
				Input: map[string]any{"command": "npm install lodash"},
			},
			condition: string(RiskInstallsPackage),
			expected:  true,
		},
		{
			name: "installs package - go get",
			call: ToolCall{
				Name:  "run_shell",
				Input: map[string]any{"command": "go get github.com/pkg/errors"},
			},
			condition: string(RiskInstallsPackage),
			expected:  true,
		},
		{
			name: "safe command",
			call: ToolCall{
				Name:  "run_shell",
				Input: map[string]any{"command": "ls -la"},
			},
			condition: string(RiskDestructive),
			expected:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inputJSON, _ := json.Marshal(tt.call.Input)
			got := matchesCondition(tt.call, inputJSON, tt.condition)
			if got != tt.expected {
				t.Errorf("matchesCondition() = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestRiskWritesConfig_PathExtensions(t *testing.T) {
	tests := []struct {
		name     string
		call     ToolCall
		expected bool
	}{
		{name: "yaml path", call: ToolCall{Name: "write_file", Category: CategoryFileWrite, Input: map[string]any{"path": "/tmp/app.yaml", "content": "x"}}, expected: true},
		{name: "yml path", call: ToolCall{Name: "write_file", Category: CategoryFileWrite, Input: map[string]any{"file_path": "/tmp/app.yml"}}, expected: true},
		{name: "json uppercase path", call: ToolCall{Name: "write_file", Category: CategoryFileWrite, Input: map[string]any{"path": "/tmp/App.JSON"}}, expected: true},
		{name: "toml path", call: ToolCall{Name: "write_file", Category: CategoryFileWrite, Input: map[string]any{"path": "/tmp/app.toml"}}, expected: true},
		{name: "shell redirect yaml", call: ToolCall{Name: "run_shell", Category: CategoryShell, Input: map[string]any{"command": "echo hi > /tmp/app.yaml"}}, expected: true},
		{name: "json bak false positive", call: ToolCall{Name: "write_file", Category: CategoryFileWrite, Input: map[string]any{"path": "/tmp/foo.json.bak"}}, expected: false},
		{name: "json in body", call: ToolCall{Name: "write_file", Category: CategoryFileWrite, Input: map[string]any{"path": "/tmp/foo.txt", "content": "see data.json"}}, expected: false},
		{name: "json path read category", call: ToolCall{Name: "read_file", Category: CategoryFileRead, Input: map[string]any{"path": "/tmp/app.json"}}, expected: false},
		{name: "explicit config pattern", call: ToolCall{Name: "write_file", Category: CategoryFileWrite, Input: map[string]any{"path": "/tmp/myconfig.txt"}}, expected: true},
		{name: "explicit settings pattern", call: ToolCall{Name: "write_file", Category: CategoryFileWrite, Input: map[string]any{"path": "/tmp/settings.local"}}, expected: true},
		{name: "plain text path", call: ToolCall{Name: "write_file", Category: CategoryFileWrite, Input: map[string]any{"path": "/tmp/notes.txt", "content": "hello"}}, expected: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inputJSON, _ := json.Marshal(tt.call.Input)
			if got := matchesCondition(tt.call, inputJSON, string(RiskWritesConfig)); got != tt.expected {
				t.Errorf("matchesCondition(writes_config) = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestMatchGlob_DifferentialAgainstDotallRegex(t *testing.T) {
	oldMatchGlob := func(pattern, s string) bool {
		regexPattern := "(?s)^" + regexp.QuoteMeta(pattern) + "$"
		regexPattern = strings.ReplaceAll(regexPattern, "\\*", ".*")
		regexPattern = strings.ReplaceAll(regexPattern, "\\?", ".")
		matched, _ := regexp.MatchString(regexPattern, s)
		return matched
	}
	patterns := []string{"", " ", "git status", "go test *", "cat *", "*", "**", "a?b", "?", "*rm *", "a*b*c", "a**", "héllo *", "héllo", "\\?", "\\*", "a\\b", "[a]", "x\ty", "git * push"}
	values := []string{"", " ", "git status", "git statusx", "go test x\ny", "cat ", "cat", "anything\r\n\x00", "a\nb", "ab", "a\x00b", "rm -rf /", "aXbYc", "héllo world", "héllo", "é", string([]byte{0xff}), string([]byte{'a', 0xff, 'b'}), "?", "*", "a\\b", "[a]", "x\ty", "git push", "git x push", "\x00\xff\n"}
	for _, pattern := range patterns {
		for _, value := range values {
			if got, want := matchGlob(pattern, value), oldMatchGlob(pattern, value); got != want {
				t.Errorf("matchGlob(%q, %q) = %v, want %v", pattern, value, got, want)
			}
		}
	}
}

func BenchmarkEngineEvaluateRiskRules(b *testing.B) {
	engine := NewEngine(nil)
	if err := engine.LoadPolicy(); err != nil {
		b.Fatal(err)
	}
	call := ToolCall{Name: "run_shell", Category: CategoryShell, Input: map[string]any{"command": "curl https://example.com && npm install lodash && git push origin main && echo x > config.yaml"}}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = engine.Evaluate(call)
	}
}

func TestMatchesException(t *testing.T) {
	tests := []struct {
		name       string
		call       ToolCall
		exceptions []Exception
		expected   bool
	}{
		{
			name: "matches log file pattern",
			call: ToolCall{
				Name:  "write_file",
				Input: map[string]any{"path": "/var/log/app.log"},
			},
			exceptions: []Exception{{Pattern: "*.log"}},
			expected:   true,
		},
		{
			name: "matches tmp directory",
			call: ToolCall{
				Name:  "write_file",
				Input: map[string]any{"path": "/tmp/build/output.txt"},
			},
			exceptions: []Exception{{Pattern: "/tmp/*"}},
			expected:   true,
		},
		{
			name: "matches command exception",
			call: ToolCall{
				Name:  "run_shell",
				Input: map[string]any{"command": "go test ./..."},
			},
			exceptions: []Exception{{Command: "go test *"}},
			expected:   true,
		},
		{
			name: "no match",
			call: ToolCall{
				Name:  "write_file",
				Input: map[string]any{"path": "/app/config.yaml"},
			},
			exceptions: []Exception{{Pattern: "*.log"}},
			expected:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := matchesException(tt.call, tt.exceptions)
			if got != tt.expected {
				t.Errorf("matchesException() = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestEngineEvaluate(t *testing.T) {
	engine := NewEngine(nil)
	engine.policy = DefaultPolicy()

	tests := []struct {
		name           string
		call           ToolCall
		wantApproval   bool
		wantRiskScore  int
		minRiskReasons int
	}{
		{
			name: "file read - auto approve",
			call: ToolCall{
				Name:     "read_file",
				Input:    map[string]any{"path": "/app/main.go"},
				Category: CategoryFileRead,
			},
			wantApproval:  false,
			wantRiskScore: 0,
		},
		{
			name: "file write - requires approval",
			call: ToolCall{
				Name:     "write_file",
				Input:    map[string]any{"path": "/app/config.yaml"},
				Category: CategoryFileWrite,
			},
			wantApproval:   true,
			wantRiskScore:  20, // writes_config
			minRiskReasons: 1,
		},
		{
			name: "write log file - exception",
			call: ToolCall{
				Name:     "write_file",
				Input:    map[string]any{"path": "/var/log/app.log"},
				Category: CategoryFileWrite,
			},
			wantApproval:  false,
			wantRiskScore: 0,
		},
		{
			name: "shell rm -rf - high risk",
			call: ToolCall{
				Name:     "run_shell",
				Input:    map[string]any{"command": "rm -rf ./build"},
				Category: CategoryShell,
			},
			wantApproval:   true,
			wantRiskScore:  100, // destructive
			minRiskReasons: 1,
		},
		{
			name: "shell go test - exception",
			call: ToolCall{
				Name:     "run_shell",
				Input:    map[string]any{"command": "go test ./pkg/..."},
				Category: CategoryShell,
			},
			wantApproval:  false,
			wantRiskScore: 0,
		},
		{
			name: "secrets access - always approve",
			call: ToolCall{
				Name:     "read_file",
				Input:    map[string]any{"path": "/app/.env"},
				Category: CategoryFileRead,
			},
			wantApproval:   true,
			wantRiskScore:  100, // touches_secrets
			minRiskReasons: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := engine.Evaluate(tt.call)

			if result.RequiresApproval != tt.wantApproval {
				t.Errorf("RequiresApproval = %v, want %v", result.RequiresApproval, tt.wantApproval)
			}

			if result.RiskScore < tt.wantRiskScore {
				t.Errorf("RiskScore = %v, want >= %v", result.RiskScore, tt.wantRiskScore)
			}

			if len(result.RiskReasons) < tt.minRiskReasons {
				t.Errorf("RiskReasons count = %v, want >= %v", len(result.RiskReasons), tt.minRiskReasons)
			}

			if result.ExpiresAt.Before(time.Now()) {
				t.Error("ExpiresAt should be in the future")
			}
		})
	}
}

func TestEngineEvaluate_TimeWindowOverrides(t *testing.T) {
	engine := NewEngine(nil)
	policy := DefaultPolicy()
	policy.Config.TimeWindows = map[string]TimeWindow{
		"always_day": {
			Days: []string{
				"monday", "tuesday", "wednesday", "thursday",
				"friday", "saturday", "sunday",
			},
			Threshold: 0,
		},
		"always_hours": {
			Hours:     "00:00-23:59",
			Threshold: 50,
		},
	}
	engine.policy = policy

	call := ToolCall{
		Name:     "http_fetch",
		Input:    map[string]any{"url": "https://example.com"},
		Category: CategoryUnknown,
	}

	result := engine.Evaluate(call)
	if result.RequiresApproval {
		t.Fatalf("expected auto-approval when day window disables threshold, got approval (score=%d)", result.RiskScore)
	}
}

func TestInTimeRange(t *testing.T) {
	tests := []struct {
		name     string
		time     time.Time
		rangeStr string
		expected bool
	}{
		{
			name:     "within range",
			time:     time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC),
			rangeStr: "09:00-18:00",
			expected: true,
		},
		{
			name:     "before range",
			time:     time.Date(2024, 1, 1, 8, 0, 0, 0, time.UTC),
			rangeStr: "09:00-18:00",
			expected: false,
		},
		{
			name:     "after range",
			time:     time.Date(2024, 1, 1, 19, 0, 0, 0, time.UTC),
			rangeStr: "09:00-18:00",
			expected: false,
		},
		{
			name:     "overnight range - before midnight",
			time:     time.Date(2024, 1, 1, 23, 0, 0, 0, time.UTC),
			rangeStr: "22:00-06:00",
			expected: true,
		},
		{
			name:     "overnight range - after midnight",
			time:     time.Date(2024, 1, 1, 3, 0, 0, 0, time.UTC),
			rangeStr: "22:00-06:00",
			expected: true,
		},
		{
			name:     "overnight range - outside",
			time:     time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC),
			rangeStr: "22:00-06:00",
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := inTimeRange(tt.time, tt.rangeStr)
			if got != tt.expected {
				t.Errorf("inTimeRange() = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestDefaultPolicy(t *testing.T) {
	policy := DefaultPolicy()

	if policy.Name != "default" {
		t.Errorf("Name = %v, want default", policy.Name)
	}

	if !policy.IsActive {
		t.Error("IsActive should be true")
	}

	// Check categories exist
	expectedCategories := []string{"file_read", "file_write", "shell_command", "search", "git"}
	for _, cat := range expectedCategories {
		if _, ok := policy.Config.Categories[cat]; !ok {
			t.Errorf("Missing category: %s", cat)
		}
	}

	// Check risk rules exist
	if len(policy.Config.RiskRules) == 0 {
		t.Error("Should have risk rules")
	}

	// Check time windows exist
	if len(policy.Config.TimeWindows) == 0 {
		t.Error("Should have time windows")
	}
}
