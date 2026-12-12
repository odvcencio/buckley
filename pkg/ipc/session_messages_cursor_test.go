package ipc

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/storage"
)

func TestHandleSessionMessages_CursorValidation(t *testing.T) {
	server, store := testServer(t)
	sess := &storage.Session{ID: "test-session", Principal: "test", CreatedAt: time.Now(), LastActive: time.Now(), Status: storage.SessionStatusActive}
	if err := store.CreateSession(sess); err != nil {
		t.Fatalf("failed to create session: %v", err)
	}
	tests := []struct {
		name   string
		query  string
		auth   bool
		status int
	}{
		{"unauthenticated before_id", "?before_id=10", false, http.StatusUnauthorized},
		{"both cursors", "?before_id=10&after_id=5", true, http.StatusBadRequest},
		{"before_id with offset", "?before_id=10&offset=1", true, http.StatusBadRequest},
		{"after_id with offset", "?after_id=10&offset=0", true, http.StatusBadRequest},
		{"before_id zero", "?before_id=0", true, http.StatusBadRequest},
		{"before_id negative", "?before_id=-1", true, http.StatusBadRequest},
		{"before_id non-numeric", "?before_id=abc", true, http.StatusBadRequest},
		{"after_id zero", "?after_id=0", true, http.StatusBadRequest},
		{"after_id negative", "?after_id=-2", true, http.StatusBadRequest},
		{"after_id non-numeric", "?after_id=xyz", true, http.StatusBadRequest},
		{"valid before_id", "?before_id=10&limit=5", true, http.StatusOK},
		{"valid after_id", "?after_id=10&limit=5", true, http.StatusOK},
		{"valid large limit clamped", "?after_id=1&limit=99999", true, http.StatusOK},
		{"default forward", "", true, http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/sessions/test-session/messages"+tt.query, nil)
			if tt.auth {
				req = withPrincipal(req, "test", storage.TokenScopeViewer)
			}
			req = withURLParam(req, "sessionID", "test-session")
			rr := httptest.NewRecorder()
			server.handleSessionMessages(rr, req)
			if rr.Code != tt.status {
				t.Fatalf("expected status %d, got %d: %s", tt.status, rr.Code, rr.Body.String())
			}
			if tt.status == http.StatusOK {
				var resp map[string]any
				if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
					t.Fatalf("failed to decode response: %v", err)
				}
				if resp["sessionId"] != "test-session" {
					t.Errorf("expected sessionId test-session, got %v", resp["sessionId"])
				}
				msgs, _ := resp["messages"].([]any)
				if len(msgs) == 0 {
					if _, ok := resp["firstId"]; ok {
						t.Errorf("firstId must be omitted for empty messages")
					}
					if _, ok := resp["lastId"]; ok {
						t.Errorf("lastId must be omitted for empty messages")
					}
				}
			}
		})
	}
}

func TestHandleSessionMessages_CursorGappedNonempty(t *testing.T) {
	server, store := testServer(t)
	now := time.Now()
	for _, id := range []string{"gapped-a", "gapped-b"} {
		sess := &storage.Session{ID: id, Principal: "test", CreatedAt: now, LastActive: now, Status: storage.SessionStatusActive}
		if err := store.CreateSession(sess); err != nil {
			t.Fatalf("create session %s: %v", id, err)
		}
	}
	save := func(sessionID, content string) storage.Message {
		t.Helper()
		msg := &storage.Message{SessionID: sessionID, Role: "user", Content: content, Timestamp: now, Tokens: 1}
		if err := store.SaveMessage(msg); err != nil {
			t.Fatalf("save %s: %v", content, err)
		}
		return *msg
	}
	// Interleave sessions so global IDs for gapped-a are non-contiguous.
	var a []storage.Message
	for i := 0; i < 5; i++ {
		a = append(a, save("gapped-a", "a"))
		save("gapped-b", "b")
	}
	for i := 1; i < len(a); i++ {
		if a[i].ID <= a[i-1].ID {
			t.Fatalf("expected increasing ids, got %+v", a)
		}
	}
	type respBody struct {
		SessionID string            `json:"sessionId"`
		Messages  []storage.Message `json:"messages"`
		FirstID   *int64            `json:"firstId"`
		LastID    *int64            `json:"lastId"`
	}
	get := func(sessionID, query, principal string) (int, respBody) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/messages"+query, nil)
		if principal != "" {
			req = withPrincipal(req, principal, storage.TokenScopeViewer)
		}
		req = withURLParam(req, "sessionID", sessionID)
		rr := httptest.NewRecorder()
		server.handleSessionMessages(rr, req)
		var body respBody
		if rr.Code == http.StatusOK {
			if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode %s: %v: %s", query, err, rr.Body.String())
			}
		}
		return rr.Code, body
	}
	check := func(name, query string, want []storage.Message) {
		t.Helper()
		code, body := get("gapped-a", query, "test")
		if code != http.StatusOK {
			t.Fatalf("%s: status=%d want 200", name, code)
		}
		if body.SessionID != "gapped-a" {
			t.Fatalf("%s: sessionId=%q want gapped-a", name, body.SessionID)
		}
		if len(body.Messages) != len(want) {
			t.Fatalf("%s: len=%d want %d: %+v", name, len(body.Messages), len(want), body.Messages)
		}
		for i, w := range want {
			if body.Messages[i].ID != w.ID || body.Messages[i].SessionID != "gapped-a" || body.Messages[i].Content != w.Content {
				t.Errorf("%s: messages[%d]=%+v want id=%d content=%q", name, i, body.Messages[i], w.ID, w.Content)
			}
		}
		if len(want) == 0 {
			if body.FirstID != nil || body.LastID != nil {
				t.Errorf("%s: firstId/lastId must be omitted for empty", name)
			}
			return
		}
		if body.FirstID == nil || *body.FirstID != want[0].ID {
			t.Errorf("%s: firstId=%v want %d", name, body.FirstID, want[0].ID)
		}
		if body.LastID == nil || *body.LastID != want[len(want)-1].ID {
			t.Errorf("%s: lastId=%v want %d", name, body.LastID, want[len(want)-1].ID)
		}
	}
	itoa64 := func(v int64) string { return strconv.FormatInt(v, 10) }
	check("before cursor", "?before_id="+itoa64(a[3].ID)+"&limit=2", a[1:3])
	check("after cursor", "?after_id="+itoa64(a[1].ID)+"&limit=2", a[2:4])
	check("before first", "?before_id="+itoa64(a[0].ID)+"&limit=2", nil)
	check("after last", "?after_id="+itoa64(a[4].ID)+"&limit=2", nil)
	check("offset unchanged", "?limit=2&offset=2", a[2:4])
	if code, _ := get("gapped-a", "?limit=2", "other"); code != http.StatusNotFound {
		t.Errorf("foreign principal: status=%d want %d", code, http.StatusNotFound)
	}
	if code, _ := get("gapped-b", "?after_id="+itoa64(a[0].ID)+"&limit=5", "other"); code != http.StatusNotFound {
		t.Errorf("foreign principal gapped-b: status=%d want %d", code, http.StatusNotFound)
	}
}
