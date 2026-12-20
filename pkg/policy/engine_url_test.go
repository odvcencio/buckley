package policy

import "testing"

func TestMatchesConditionExternalNetworkURLLocalhost(t *testing.T) {
	tests := []struct {
		name     string
		url      string
		expected bool
	}{
		{name: "localhost", url: "https://localhost/api", expected: false},
		{name: "localhost is case insensitive", url: "https://LOCALHOST/api", expected: false},
		{name: "IPv4 loopback", url: "http://127.0.0.1:8080/api", expected: false},
		{name: "IPv6 loopback", url: "http://[::1]:8080/api", expected: false},
		{name: "localhost in path is external", url: "https://attacker.example/localhost", expected: true},
		{name: "localhost suffix is external", url: "https://localhost.evil.com/", expected: true},
		{name: "loopback address suffix is external", url: "https://127.0.0.1.evil.com/", expected: true},
		{name: "malformed URL is external", url: "http://[::1", expected: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			call := ToolCall{Input: map[string]any{"url": tt.url}}
			if got := matchesCondition(call, nil, string(RiskExternalNetwork)); got != tt.expected {
				t.Errorf("matchesCondition(%q) = %t, want %t", tt.url, got, tt.expected)
			}
		})
	}
}
