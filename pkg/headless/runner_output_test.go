package headless

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/storage"
	"m31labs.dev/buckley/pkg/tool"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

func TestRunner_ReadPageSurvivesToolDispatchAndReload(t *testing.T) {
	for _, useToon := range []bool{false, true} {
		t.Run(fmt.Sprintf("toon=%t", useToon), func(t *testing.T) {
			tool.SetResultEncoding(useToon)
			t.Cleanup(func() { tool.SetResultEncoding(true) })
			root := t.TempDir()
			lines := make([]string, 250)
			for i := range lines {
				lines[i] = fmt.Sprintf("line_%03d %s", i+1, strings.Repeat("x", 80))
			}
			if err := os.WriteFile(filepath.Join(root, "page.txt"), []byte(strings.Join(lines, "\n")), 0600); err != nil {
				t.Fatal(err)
			}
			store := newTestStore(t)
			session := &storage.Session{ID: "read-page", ProjectPath: root, CreatedAt: time.Now(), LastActive: time.Now(), Status: storage.SessionStatusActive}
			if err := store.CreateSession(session); err != nil {
				t.Fatal(err)
			}
			var bodies []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				bodies = append(bodies, string(body))
				w.Header().Set("Content-Type", "application/json")
				if len(bodies) == 1 {
					_, _ = io.WriteString(w, `{
						"id":"chatcmpl-1","model":"gpt-4o",
						"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"page-call","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"page.txt\",\"start_line\":101,\"end_line\":200,\"line_numbers\":true}"}}]},"finish_reason":"tool_calls"}],
						"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}
					}`)
					return
				}
				_, _ = io.WriteString(w, `{
					"id":"chatcmpl-2","model":"gpt-4o",
					"choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}],
					"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}
				}`)
			}))
			defer server.Close()
			cfg := config.DefaultConfig()
			cfg.Providers.OpenAI.Enabled = true
			cfg.Providers.OpenAI.APIKey = "test-key"
			cfg.Providers.OpenAI.BaseURL = server.URL
			cfg.Models.DefaultProvider = "openai"
			mgr, err := model.NewManager(cfg)
			if err != nil {
				t.Fatal(err)
			}
			reader := &builtin.ReadFileTool{}
			reader.SetWorkDir(root)
			registry := tool.NewEmptyRegistry()
			registry.Register(reader)
			runner := &Runner{sessionID: session.ID, session: session, conv: conversation.New(session.ID), store: store, config: cfg, modelManager: mgr, tools: registry, modelOverride: "gpt-4o", approvalChan: make(chan ApprovalResponse, 1)}
			if err := runner.processUserInput("read page.txt lines 101-200"); err != nil {
				t.Fatal(err)
			}
			loaded := conversation.New(session.ID)
			if err := loaded.LoadFromStorage(store); err != nil {
				t.Fatal(err)
			}
			messages := loaded.ToModelMessages()
			var output string
			found := false
			for _, msg := range messages {
				if msg.Role == "tool" && msg.ToolCallID == "page-call" {
					found = true
					output = model.ExtractTextContentOrEmpty(msg.Content)
					break
				}
			}
			if !found {
				t.Fatalf("persisted tool exchange = %+v", messages)
			}
			for _, want := range []string{"line_101", "line_200", "next_start_line", "201"} {
				if !strings.Contains(output, want) {
					t.Errorf("model output omitted %q", want)
				}
			}
			for _, absent := range []string{"line_001", "line_201", "line_250", "101: line_101"} {
				if strings.Contains(output, absent) {
					t.Errorf("model output contains unrequested or display-only content %q", absent)
				}
			}
			if len(output) > tool.DefaultModelOutputBytes {
				t.Fatalf("model output = %d bytes, limit = %d", len(output), tool.DefaultModelOutputBytes)
			}
			if !useToon && !json.Valid([]byte(output)) {
				t.Fatal("model output is not valid JSON")
			}
		})
	}
}

func TestRunner_ToolOutputIsBounded(t *testing.T) {
	for _, useToon := range []bool{false, true} {
		t.Run(fmt.Sprintf("toon=%t", useToon), func(t *testing.T) {
			tool.SetResultEncoding(useToon)
			t.Cleanup(func() { tool.SetResultEncoding(true) })
			result := &builtin.Result{Success: true, Data: map[string]any{
				"stdout":    "BEGIN_OUTPUT\n" + strings.Repeat("large output 行\n", 10000) + "END_OUTPUT",
				"exit_code": 0,
			}}
			output := (&Runner{}).formatToolResult(result)
			if len(output) > tool.DefaultModelOutputBytes {
				t.Errorf("model output = %d bytes, limit = %d", len(output), tool.DefaultModelOutputBytes)
			}
			for _, want := range []string{"truncated", "original_bytes", "BEGIN_OUTPUT", "END_OUTPUT"} {
				if !strings.Contains(output, want) {
					t.Errorf("bounded output omitted %q", want)
				}
			}
			if !useToon && !json.Valid([]byte(output)) {
				t.Fatal("bounded output is not valid JSON")
			}
		})
	}
}
