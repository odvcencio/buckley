package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/acp"
	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/storage"
)

type acpWireMessage struct {
	ID     any             `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *acp.Error      `json:"error"`
}

func acpTestEditor(t *testing.T, agent *acp.Agent) *acp.Transport {
	t.Helper()
	a, b := net.Pipe()
	if err := b.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = agent.Serve(t.Context(), a, a) }()
	t.Cleanup(func() { _ = b.Close(); <-done })
	return acp.NewTransport(b, b)
}

func sendEditorRPC(t *testing.T, peer *acp.Transport, method string, params any) {
	t.Helper()
	if err := peer.WriteMessage(map[string]any{"jsonrpc": "2.0", "id": "editor", "method": method, "params": params}); err != nil {
		t.Fatal(err)
	}
}

func readEditorRPC(t *testing.T, peer *acp.Transport) acpWireMessage {
	t.Helper()
	wire, err := peer.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	var msg acpWireMessage
	if err := json.Unmarshal(wire, &msg); err != nil {
		t.Fatal(err)
	}
	return msg
}

func callEditorRPC(t *testing.T, peer *acp.Transport, method string, params any, out any) {
	t.Helper()
	sendEditorRPC(t, peer, method, params)
	msg := readEditorRPC(t, peer)
	if msg.ID != "editor" || msg.Error != nil {
		t.Fatalf("%s returned %+v, error %+v", method, msg, msg.Error)
	}
	if err := json.Unmarshal(msg.Result, out); err != nil {
		t.Fatal(err)
	}
}

func TestACPHistory_RestartReplayResumeAndFork(t *testing.T) {
	cwd := t.TempDir()
	path := filepath.Join(t.TempDir(), "acp.db")
	open := func() *storage.Store {
		store, err := storage.New(path)
		if err != nil {
			t.Fatal(err)
		}
		return store
	}
	connect := func(store *storage.Store) *acp.Transport {
		peer := acpTestEditor(t, acp.NewAgent("test", "1", acp.AgentHandlers{
			History: &acpHistory{store: store, cwd: cwd},
			OnSessionModes: func(context.Context, *acp.AgentSession) (*acp.SessionModeState, error) {
				return &acp.SessionModeState{CurrentModeID: "model:a", AvailableModes: []acp.SessionMode{{ID: "model:a"}, {ID: "model:b"}}}, nil
			},
		}))
		var init acp.InitializeResult
		callEditorRPC(t, peer, "initialize", acp.InitializeParams{ProtocolVersion: acp.ProtocolVersion}, &init)
		caps := init.AgentCapabilities.SessionCapabilities
		if !init.AgentCapabilities.LoadSession || caps.List == nil || caps.Resume == nil || caps.Fork == nil {
			t.Fatalf("missing history capabilities: %+v", init)
		}
		return peer
	}
	store := open()
	peer := connect(store)
	var session acp.NewSessionResult
	callEditorRPC(t, peer, "session/new", acp.NewSessionParams{Cwd: cwd}, &session)
	callEditorRPC(t, peer, "session/set_mode", acp.SetModeParams{SessionID: session.SessionID, ModeID: "model:b"}, &acp.SetModeResult{})
	if readEditorRPC(t, peer).Method != "session/update" {
		t.Fatal("missing mode notification")
	}
	conv := conversation.New(session.SessionID)
	conv.AddUserMessage("hello")
	if err := conv.SaveMessage(store, conv.Messages[0]); err != nil {
		t.Fatal(err)
	}
	conv.AddUserMessage("internal nudge")
	conv.AddToolResponseMessage("tool-id", "search", "private tool data")
	conv.AddAssistantMessageWithReasoning("hi", "private reasoning")
	if err := saveACPReply(store, conv, 1); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateSession(&storage.Session{ID: "ordinary", ProjectPath: cwd}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store = open()
	t.Cleanup(func() { _ = store.Close() })
	peer = connect(store)
	var list acp.ListSessionsResult
	callEditorRPC(t, peer, "session/list", acp.ListSessionsParams{}, &list)
	if len(list.Sessions) != 1 || list.Sessions[0].SessionID != session.SessionID {
		t.Fatalf("session list: %+v", list)
	}
	for _, p := range []acp.LoadSessionParams{{SessionID: session.SessionID, Cwd: t.TempDir()}, {SessionID: "ordinary", Cwd: cwd}} {
		sendEditorRPC(t, peer, "session/load", p)
		msg := readEditorRPC(t, peer)
		if msg.Error == nil || msg.Error.Code != acp.ErrCodeSessionNotFound {
			t.Fatalf("unexpected session access: %+v", msg)
		}
	}
	params := acp.LoadSessionParams{SessionID: session.SessionID, Cwd: cwd}
	sendEditorRPC(t, peer, "session/load", params)
	for _, text := range []string{"hello", "hi"} {
		line := readEditorRPC(t, peer)
		if line.Method != "session/update" || !bytes.Contains(line.Params, []byte(`"text":"`+text+`"`)) || bytes.Contains(line.Params, []byte("private")) {
			t.Fatalf("replay: %s", line.Params)
		}
	}
	loaded := readEditorRPC(t, peer)
	if loaded.ID != "editor" || !bytes.Contains(loaded.Result, []byte("model:b")) {
		t.Fatalf("load result: %s", loaded.Result)
	}
	var resumed acp.LoadSessionResult
	callEditorRPC(t, peer, "session/resume", params, &resumed)
	var fork acp.NewSessionResult
	callEditorRPC(t, peer, "session/fork", params, &fork)
	if fork.SessionID == session.SessionID || fork.SessionID == "" {
		t.Fatalf("fork id: %s", fork.SessionID)
	}
	if err := store.SaveMessage(&storage.Message{SessionID: fork.SessionID, Role: "user", Content: "fork only"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id    string
		count int
	}{{session.SessionID, 3}, {fork.SessionID, 4}} {
		history := &acpHistory{store: store, cwd: cwd}
		s, err := history.Open(t.Context(), acp.LoadSessionParams{SessionID: tc.id})
		if err != nil || s == nil || s.MessageCount != tc.count {
			t.Fatalf("open %s: %+v, %v", tc.id, s, err)
		}
		state := &acpSessionState{conv: conversation.New(tc.id)}
		if err := state.restore(store, s); err != nil {
			t.Fatal(err)
		}
		if err := state.restore(store, s); err != nil {
			t.Fatal(err)
		}
		if len(state.conv.Messages) != tc.count || state.conv.Messages[0].Content != "hello" || state.conv.Messages[2].Content != "hi" {
			t.Fatalf("restored wrong transcript: %+v", state.conv.Messages)
		}
	}
}

func TestACPPromptParts_BoundedImageRoundTrip(t *testing.T) {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	img := acp.ContentBlock{Type: "image", MimeType: "image/png", Data: base64.StdEncoding.EncodeToString(b.Bytes())}
	blocks := []acp.ContentBlock{acp.NewTextContent("look"), img, acp.NewTextContent("here")}
	parts, err := acpPromptParts(blocks)
	if err != nil || len(parts) != 3 || parts[1].ImageURL == nil || !strings.HasPrefix(parts[1].ImageURL.URL, "data:image/png;base64,") {
		t.Fatalf("parts=%v, err=%v", parts, err)
	}
	row, err := conversation.StorageMessage("test", conversation.Message{Role: "user", Content: parts})
	if err != nil {
		t.Fatal(err)
	}
	if got := acpReplayBlocks(row); !reflect.DeepEqual(got, blocks) {
		t.Fatalf("replay differs: %+v", got)
	}
	if got := conversation.MaterializeContent(row.ContentJSON, row.Content).([]model.ContentPart); !reflect.DeepEqual(got, parts) {
		t.Fatalf("restored parts: %+v", got)
	}
	for _, bad := range [][]acp.ContentBlock{
		{{Type: "image", Data: "!?", MimeType: "image/png"}},
		{{Type: "image", Data: img.Data, MimeType: "image/jpeg"}},
		{{Type: "image", Data: strings.Repeat("a", 6<<20), MimeType: "image/png"}},
		{img, img, img, img, img},
	} {
		if _, err := acpPromptParts(bad); err == nil {
			t.Fatal("accepted invalid image")
		}
	}
}

func TestACPHistory_PromptRestoresModelContext(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	store, err := storage.New(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	requests := make(chan []model.Message, 4)
	cfg, mgr := newACPPartialConsumerManager(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Messages []model.Message `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		requests <- req.Messages
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: "+`{"id":"chatcmpl-test","model":"acp-test/no-tools-model","choices":[{"index":0,"delta":{"content":"saved reply"},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":2,"total_tokens":22}}`+"\n\ndata: [DONE]\n\n")
	})
	history := &acpHistory{store: store, cwd: cwd}
	session := &acp.AgentSession{ID: "context", Mode: acpModePrefix + "acp-test/no-tools-model", WorkingDirectory: cwd, CreatedAt: time.Now()}
	if err := history.Create(t.Context(), session, ""); err != nil {
		t.Fatal(err)
	}
	run := func(prompt string) []model.Message {
		t.Helper()
		handler, cleanup := makePromptHandler(cfg, mgr, store, nil, cwd, func(string, ...interface{}) {}, nil, nil)
		defer cleanup()
		if _, err := handler(t.Context(), session, []acp.ContentBlock{acp.NewTextContent(prompt)}, func(acp.SessionUpdate) error { return nil }); err != nil {
			t.Fatal(err)
		}
		select {
		case req := <-requests:
			return req
		default:
			t.Fatal("missing model call")
			return nil
		}
	}
	run("first question")
	session, err = history.Open(t.Context(), acp.LoadSessionParams{SessionID: session.ID})
	if err != nil || session == nil || session.MessageCount != 2 {
		t.Fatalf("first turn: %+v, %v", session, err)
	}
	req := run("second question")
	var visible []string
	for _, msg := range req {
		if msg.Role == "user" || msg.Role == "assistant" {
			visible = append(visible, model.ExtractTextContentOrEmpty(msg.Content))
		}
	}
	if !reflect.DeepEqual(visible, []string{"first question", "saved reply", "second question"}) {
		t.Fatalf("restored context: %v", visible)
	}
	all, err := store.GetAllMessages(session.ID)
	if err != nil || len(all) != 4 || all[3].Content != "saved reply" {
		t.Fatalf("saved transcript length=%d, err=%v", len(all), err)
	}
}
