package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRemoteShare_RequestsUseSeparateCredentials(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BUCKLEY_IPC_TOKEN", "principal")
	t.Setenv("BUCKLEY_BASIC_AUTH_USER", "")
	t.Setenv("BUCKLEY_BASIC_AUTH_PASSWORD", "")
	t.Setenv("BUCKLEY_SHARE_TOKEN", "invitation")
	for _, tc := range []struct {
		args                []string
		method, path, token string
	}{
		{[]string{"create", "--recipient", "guest", "--ttl", "10m"}, "POST", "", ""},
		{[]string{"view", "--id", "code"}, "GET", "/code/messages", "invitation"},
		{[]string{"send", "--id", "code", "--message", "go"}, "POST", "/code/commands", "invitation"},
		{[]string{"revoke", "--id", "code"}, "DELETE", "/code", ""},
	} {
		t.Run(tc.args[0], func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != tc.method || r.URL.Path != "/api/sessions/demo/shares"+tc.path || r.URL.RawQuery != "" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
				}
				if r.Header.Get("Authorization") != "Bearer principal" || r.Header.Get("X-Buckley-Session-Token") != tc.token {
					t.Error("missing or misdirected credentials")
				}
				if r.Method == "POST" {
					var body struct {
						Recipient, Access, Content string
						TTLSeconds                 int
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if tc.args[0] == "create" && (body.Recipient != "guest" || body.Access != "view" || body.TTLSeconds != 600) {
						t.Errorf("bad grant request: %+v", body)
					}
					if tc.args[0] == "send" && body.Content != "go" {
						t.Errorf("bad message: %+v", body)
					}
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer srv.Close()
			args := append([]string{"share"}, tc.args...)
			if err := runRemoteCommand(append(args, "--url", srv.URL, "--session", "demo")); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, id := range []string{"..", "x/../y", "x?bad", "%2f", ""} {
		if validShareID(id) {
			t.Errorf("accepted %q", id)
		}
	}
	t.Setenv("BUCKLEY_SHARE_TOKEN", "")
	if err := runRemoteShare([]string{"view", "--url", "https://example.test", "--session", "demo", "--id", "code"}); err == nil || !strings.Contains(err.Error(), "BUCKLEY_SHARE_TOKEN") {
		t.Fatalf("missing invite token: %v", err)
	}
}
