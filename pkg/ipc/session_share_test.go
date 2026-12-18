package ipc

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"m31labs.dev/buckley/pkg/ipc/command"
	"m31labs.dev/buckley/pkg/storage"
)

func TestSessionShare_RecipientPermissionsAndRevocation(t *testing.T) {
	server, store := testServer(t)
	for _, id := range []string{"a", "b"} {
		if err := store.CreateSession(&storage.Session{ID: id, Principal: "owner", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SaveMessagesBatch([]*storage.Message{
		{SessionID: "a", Role: "user", Content: "question"},
		{SessionID: "a", Role: "tool", Content: "private tool"},
		{SessionID: "a", Role: "assistant", Content: "reply", Reasoning: "private reasoning"},
	}); err != nil {
		t.Fatal(err)
	}
	var sent []command.SessionCommand
	server.commandGW.Register(command.HandlerFunc(func(cmd command.SessionCommand) error { sent = append(sent, cmd); return nil }))
	api := chi.NewRouter()
	server.setupShareRoutes(api)
	request := func(method, path, name, scope, token, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/sessions/"+path, strings.NewReader(body))
		if name != "" {
			r = withPrincipal(r, name, scope)
		}
		r.Header.Set("X-Buckley-Session-Token", token)
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s as %s: got %d, want %d: %s", method, path, name, w.Code, want, w.Body.String())
		}
		return w
	}
	create := func(access string) (string, string) {
		t.Helper()
		resp := request(http.MethodPost, "a/shares", "owner", "member", "", `{"recipient":"guest","access":"`+access+`","ttlSeconds":120}`, 201)
		var grant struct{ ShareID, Token string }
		if err := json.Unmarshal(resp.Body.Bytes(), &grant); err != nil || grant.Token == "" || grant.ShareID == "" {
			t.Fatal("missing invitation")
		}
		return grant.ShareID, grant.Token
	}
	request("POST", "a/shares", "stranger", "member", "", "{}", 404)
	request("POST", "a/shares", "owner", "viewer", "", "{}", 403)
	request("POST", "a/shares", "owner", "member", "", `{"recipient":"anonymous","access":"control","ttlSeconds":60}`, 400)
	view, token := create("view")
	path := "a/shares/" + view
	request("GET", path+"/messages", "", "", token, "", 401)
	request("GET", path+"/messages", "other", "member", token, "", 404)
	request("GET", path+"/messages", "guest", "viewer", "invalid", "", 404)
	request("GET", "b/shares/"+view+"/messages", "guest", "viewer", token, "", 404)
	request("POST", path+"/commands", "guest", "member", token, `{"content":"prompt"}`, 404)
	got := request("GET", path+"/messages", "guest", "viewer", token, "", 200).Body.String()
	if !strings.Contains(got, "question") || !strings.Contains(got, "reply") || strings.Contains(got, "private") {
		t.Fatalf("shared transcript: %s", got)
	}
	if server.validateSessionTokenValue("a", token) {
		t.Fatal("invitation became an unrestricted session token")
	}
	request("DELETE", path, "guest", "member", token, "", 404)
	request("DELETE", path, "owner", "member", "", "", 204)
	request("GET", path+"/messages", "guest", "viewer", token, "", 404)
	control, token := create("control")
	path = "a/shares/" + control
	request("POST", path+"/commands", "guest", "viewer", token, `{"content":"prompt"}`, 403)
	request("POST", path+"/commands", "guest", "member", token, `{"content":"/execute"}`, 400)
	request("POST", path+"/commands", "guest", "member", token, `{"content":"prompt","type":"slash","sessionId":"b","acceptedBy":"owner"}`, 202)
	if len(sent) != 1 || sent[0].Type != "input" || sent[0].SessionID != "a" || sent[0].AcceptedBy != "guest" || sent[0].Content != "prompt" {
		t.Fatalf("unexpected command: %+v", sent)
	}
	server.shares.mu.Lock()
	expired := server.shares.grants[control]
	expired.expires = time.Now().Add(-time.Second)
	server.shares.grants[control] = expired
	server.shares.mu.Unlock()
	request("GET", path+"/messages", "guest", "member", token, "", 404)
}
