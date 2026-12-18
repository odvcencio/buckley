package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"m31labs.dev/buckley/pkg/acp"
	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/storage"
)

// Only ACP-created sessions in the requested project are visible to the editor.
// Other front ends use the same database and may belong to a different principal.
type acpHistory struct {
	store *storage.Store
	cwd   string
}

func (h *acpHistory) workspace(cwd string) (string, error) {
	if cwd == "" {
		cwd = h.cwd
	}
	if !filepath.IsAbs(cwd) {
		return "", errors.New("ACP requires an absolute workspace path")
	}
	dir, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("ACP workspace must be a directory")
	}
	return dir, nil
}

func isACPSession(s *storage.Session, cwd string) bool {
	return s != nil && strings.HasPrefix(s.ID, "acp_") && s.Principal == "" && s.ProjectPath == cwd
}

func (h *acpHistory) List(ctx context.Context, cwd string) ([]acp.SessionInfo, error) {
	dir, err := h.workspace(cwd)
	if err != nil {
		return nil, err
	}
	rows, err := h.store.ListSessionsByRepo(dir)
	if err != nil {
		return nil, err
	}
	sessions := make([]acp.SessionInfo, 0)
	for _, row := range rows {
		if isACPSession(&row, dir) {
			sessions = append(sessions, acp.SessionInfo{SessionID: row.ID, Cwd: dir, UpdatedAt: row.LastActive})
		}
	}
	return sessions, ctx.Err()
}

func (h *acpHistory) Open(ctx context.Context, p acp.LoadSessionParams) (*acp.AgentSession, error) {
	dir, err := h.workspace(p.Cwd)
	if err != nil {
		return nil, err
	}
	row, err := h.store.GetSession(p.SessionID)
	if err != nil || !isACPSession(row, dir) {
		return nil, err
	}
	mode := "normal"
	if row.Model != "" {
		mode = acpModePrefix + row.Model
	}
	return &acp.AgentSession{ID: row.ID, CreatedAt: row.CreatedAt, Mode: mode, WorkingDirectory: dir, McpServers: p.McpServers, MessageCount: row.MessageCount}, ctx.Err()
}

func acpStoredModel(mode string) string {
	id, ok := strings.CutPrefix(mode, acpModePrefix)
	if !ok {
		return ""
	}
	return id
}

func (h *acpHistory) SetMode(id, mode string) error {
	return h.store.UpdateSessionModel(id, acpStoredModel(mode))
}

func (h *acpHistory) Create(ctx context.Context, s *acp.AgentSession, forkFrom string) error {
	cwd, err := h.workspace(s.WorkingDirectory)
	if err != nil {
		return err
	}
	s.WorkingDirectory, s.ID = cwd, "acp_"+s.ID
	row := &storage.Session{ID: s.ID, ProjectPath: cwd, Model: acpStoredModel(s.Mode), CreatedAt: s.CreatedAt, LastActive: s.CreatedAt}
	if forkFrom == "" {
		return h.store.CreateSession(row)
	}
	source, err := h.Open(ctx, acp.LoadSessionParams{SessionID: forkFrom, Cwd: cwd})
	if err != nil {
		return err
	}
	if source == nil {
		return errors.New("unknown ACP session")
	}
	if err := h.store.CreateSessionUnpublished(row); err != nil {
		return err
	}
	err = h.pages(ctx, source, func(page []storage.Message) error {
		copied := make([]*storage.Message, len(page))
		for i := range page {
			page[i].SessionID = s.ID
			page[i].ID = 0
			copied[i] = &page[i]
		}
		return h.store.SaveMessagesBatch(copied)
	})
	if err == nil {
		err = h.store.UpdateSessionActivity(s.ID)
	}
	if err != nil {
		return errors.Join(err, h.store.DeleteSessionUnpublished(s.ID))
	}
	s.MessageCount = source.MessageCount
	row.MessageCount = source.MessageCount
	h.store.PublishSessionCreated(row)
	return nil
}

// Snapshot the message count at Open so a simultaneous turn cannot extend a
// replay or fork indefinitely. Fetch a small page at a time for image prompts.
func (h *acpHistory) pages(ctx context.Context, s *acp.AgentSession, consume func([]storage.Message) error) error {
	var cursor *storage.Cursor
	for offset := 0; offset < s.MessageCount; {
		if err := ctx.Err(); err != nil {
			return err
		}
		page, next, err := h.store.GetMessagesWithCursor(s.ID, cursor, min(8, s.MessageCount-offset))
		if err != nil {
			return err
		}
		if len(page) == 0 || (next == nil && offset+len(page) < s.MessageCount) {
			return errors.New("ACP session changed during replay")
		}
		if err := consume(page); err != nil {
			return err
		}
		offset += len(page)
		cursor = next
	}
	return nil
}

func (h *acpHistory) Replay(ctx context.Context, s *acp.AgentSession, stream acp.StreamFunc) error {
	return h.pages(ctx, s, func(page []storage.Message) error {
		for _, msg := range page {
			if msg.IsSummary || msg.IsTruncated || msg.ToolCalls != "" {
				continue
			}
			switch msg.Role {
			case "user":
				for _, block := range acpReplayBlocks(msg) {
					if err := stream(acp.SessionUpdate{SessionUpdate: acp.SessionUpdateUserMessageChunk, Content: block}); err != nil {
						return err
					}
				}
			case "assistant":
				if msg.Content != "" {
					if err := stream(acp.NewAgentMessageChunk(msg.Content)); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
}

func acpReplayBlocks(msg storage.Message) []acp.ContentBlock {
	if parts, ok := conversation.MaterializeContent(msg.ContentJSON, msg.Content).([]model.ContentPart); ok {
		var blocks []acp.ContentBlock
		for _, part := range parts {
			switch part.Type {
			case "text":
				blocks = append(blocks, acp.NewTextContent(part.Text))
			case "image_url":
				if part.ImageURL == nil {
					continue
				}
				raw, ok := strings.CutPrefix(part.ImageURL.URL, "data:")
				mime, data, found := strings.Cut(raw, ";base64,")
				if ok && found {
					blocks = append(blocks, acp.ContentBlock{Type: "image", MimeType: mime, Data: data})
				}
			}
		}
		return blocks
	}
	return []acp.ContentBlock{acp.NewTextContent(msg.Content)}
}

func (s *acpSessionState) restore(store *storage.Store, session *acp.AgentSession) error {
	if s.historyLoaded || store == nil {
		return nil
	}
	if session.MessageCount > 0 {
		saved := conversation.New(session.ID)
		if err := saved.LoadWorkingSet(store, 32<<20); err != nil {
			return fmt.Errorf("restore ACP working set: %w", err)
		}
		for _, msg := range saved.Messages {
			s.conv.AppendMessage(msg)
		}
		s.lifecycleTurnGeneration = uint64(session.MessageCount)
	}
	s.historyLoaded = true
	return nil
}

// Save only real editor input and accepted model/tool messages. Continuation
// prompts generated by the agent loop and skill system messages are transient.
func saveACPReply(store *storage.Store, conv *conversation.Conversation, start int) error {
	var batch []*storage.Message
	for _, msg := range conv.Messages[start:] {
		if msg.Role != "assistant" && msg.Role != "tool" {
			continue
		}
		row, err := conversation.StorageMessage(conv.SessionID, msg)
		if err != nil {
			return err
		}
		batch = append(batch, &row)
	}
	return store.SaveMessagesBatch(batch)
}
