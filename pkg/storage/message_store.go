package storage

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// Message represents a conversation message stored for a session.
type Message struct {
	ID               int64     `json:"id"`
	SessionID        string    `json:"sessionId"`
	Role             string    `json:"role"`
	Content          string    `json:"content"`
	ContentJSON      string    `json:"contentJson,omitempty"`
	ContentType      string    `json:"contentType,omitempty"`
	ToolCalls        string    `json:"toolCalls,omitempty"`        // JSON-encoded assistant tool calls
	ToolCallID       string    `json:"toolCallId,omitempty"`       // Tool response correlation ID
	Name             string    `json:"name,omitempty"`             // Tool name for tool response messages
	Reasoning        string    `json:"reasoning,omitempty"`        // Reasoning/thinking content for reasoning models
	ReasoningDetails string    `json:"reasoningDetails,omitempty"` // JSON reasoning_details blocks
	Embedding        []byte    `json:"embedding,omitempty"`
	Timestamp        time.Time `json:"timestamp"`
	Tokens           int       `json:"tokens"`
	IsSummary        bool      `json:"isSummary"`
	IsTruncated      bool      `json:"isTruncated"` // True if message was interrupted/incomplete
}

// MessageCursorVersion identifies append-order pagination. Version zero
// continues legacy timestamp/ID cursors without changing their traversal.
const MessageCursorVersion = 1

// Cursor represents a message continuation. Timestamp is retained as metadata
// and for legacy cursors; new cursors seek by ID so clock changes cannot skip turns.
type Cursor struct {
	ID        int64     `json:"id"`
	Timestamp time.Time `json:"timestamp"`
	Version   int       `json:"version,omitempty"`
}

// SessionStats contains aggregated statistics for a session without loading all messages.
type SessionStats struct {
	SessionID    string         `json:"sessionId"`
	MessageCount int            `json:"messageCount"`
	TotalTokens  int            `json:"totalTokens"`
	FirstMessage time.Time      `json:"firstMessage"`
	LastMessage  time.Time      `json:"lastMessage"`
	RoleCounts   map[string]int `json:"roleCounts,omitempty"`
}

// stmtCache stores prepared statements for reuse across transactions.
// This reduces parsing overhead and improves query performance.
type stmtCache struct {
	mu    sync.RWMutex
	stmts map[string]*sql.Stmt
}

// getStmt retrieves or prepares a cached statement for the given query.
// Thread-safe: uses read lock for cache hits, write lock for cache misses.
func (s *Store) getStmt(query string) (*sql.Stmt, error) {
	s.stmtCache.mu.RLock()
	if stmt, ok := s.stmtCache.stmts[query]; ok {
		s.stmtCache.mu.RUnlock()
		return stmt, nil
	}
	s.stmtCache.mu.RUnlock()

	s.stmtCache.mu.Lock()
	defer s.stmtCache.mu.Unlock()

	// Double-check after acquiring write lock
	if stmt, ok := s.stmtCache.stmts[query]; ok {
		return stmt, nil
	}

	stmt, err := s.db.Prepare(query)
	if err != nil {
		return nil, fmt.Errorf("preparing statement: %w", err)
	}

	if s.stmtCache.stmts == nil {
		s.stmtCache.stmts = make(map[string]*sql.Stmt)
	}
	s.stmtCache.stmts[query] = stmt
	return stmt, nil
}

// clearStmtCache closes and removes all cached prepared statements.
// Should be called during store cleanup or when statements may become invalid.
func (s *Store) clearStmtCache() {
	s.stmtCache.mu.Lock()
	defer s.stmtCache.mu.Unlock()

	for _, stmt := range s.stmtCache.stmts {
		_ = stmt.Close()
	}
	s.stmtCache.stmts = make(map[string]*sql.Stmt)
}

// EncodeCursor encodes a cursor to a base64 string for API use.
func EncodeCursor(cursor *Cursor) (string, error) {
	if cursor == nil {
		return "", nil
	}
	if cursor.Version != 0 && cursor.Version != MessageCursorVersion {
		return "", fmt.Errorf("unsupported message cursor version %d", cursor.Version)
	}
	data, err := json.Marshal(cursor)
	if err != nil {
		return "", fmt.Errorf("encoding cursor: %w", err)
	}
	encoded := base64.URLEncoding.EncodeToString(data)
	if cursor.Version == MessageCursorVersion {
		// Older decoders reject the prefix instead of silently changing order.
		encoded = "id." + encoded
	}
	return encoded, nil
}

// DecodeCursor decodes a base64 string to a cursor.
func DecodeCursor(encoded string) (*Cursor, error) {
	if encoded == "" {
		return nil, nil
	}
	appendOrder := strings.HasPrefix(encoded, "id.")
	encoded = strings.TrimPrefix(encoded, "id.")
	data, err := base64.URLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("decoding cursor: %w", err)
	}
	var cursor Cursor
	if err := json.Unmarshal(data, &cursor); err != nil {
		return nil, fmt.Errorf("parsing cursor: %w", err)
	}
	if appendOrder {
		if cursor.Version != MessageCursorVersion {
			return nil, fmt.Errorf("unsupported append-order cursor version %d", cursor.Version)
		}
	} else if cursor.Version != 0 {
		return nil, fmt.Errorf("message cursor version %d requires append-order encoding", cursor.Version)
	}
	return &cursor, nil
}

// SaveMessage persists a message and updates aggregate session stats.
func (s *Store) SaveMessage(msg *Message) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("saving message: begin tx: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	now := time.Now()
	insert := `
		INSERT INTO messages (session_id, role, content, content_json, content_type, tool_calls, tool_call_id, name, reasoning, reasoning_details, timestamp, tokens, is_summary, is_truncated)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`
	result, err := tx.Exec(insert,
		msg.SessionID,
		msg.Role,
		msg.Content,
		nullIfEmpty(msg.ContentJSON),
		defaultContentType(msg.ContentType),
		nullIfEmpty(msg.ToolCalls),
		nullIfEmpty(msg.ToolCallID),
		nullIfEmpty(msg.Name),
		nullIfEmpty(msg.Reasoning),
		nullIfEmpty(msg.ReasoningDetails),
		sqliteTimestamp(msg.Timestamp),
		msg.Tokens,
		msg.IsSummary,
		msg.IsTruncated,
	)
	if err != nil {
		return fmt.Errorf("saving message: insert: %w", err)
	}

	id, err := result.LastInsertId()
	if err != nil {
		return fmt.Errorf("saving message: last insert id: %w", err)
	}
	msg.ID = id

	update := `
		UPDATE sessions
		SET message_count = message_count + 1,
		    total_tokens = total_tokens + ?,
		    last_active = ?
		WHERE session_id = ?
	`
	if _, err := tx.Exec(update, msg.Tokens, sqliteTimestamp(now), msg.SessionID); err != nil {
		return fmt.Errorf("saving message: update session stats: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("saving message: commit: %w", err)
	}
	committed = true

	msgCopy := *msg
	s.notify(newEvent(EventMessageCreated, msg.SessionID, msg.ID, msgCopy))
	s.notify(newEvent(EventSessionUpdated, msg.SessionID, msg.SessionID, map[string]any{
		"lastActive":    now,
		"messageDelta":  1,
		"tokensDelta":   msg.Tokens,
		"latestMessage": msgCopy,
	}))

	return nil
}

// ReplaceMessages replaces all messages for a session with the provided set.
func (s *Store) ReplaceMessages(sessionID string, messages []Message) error {
	return s.ReplaceMessagesAfter(sessionID, 0, messages)
}

// ReplaceMessagesAfter edits only the loaded tail, preserving an unloaded
// historical prefix. A zero boundary retains ReplaceMessages' full replacement.
func (s *Store) ReplaceMessagesAfter(sessionID string, beforeID int64, messages []Message) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("replacing messages: begin tx: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	if _, err = tx.Exec(`DELETE FROM messages WHERE session_id = ? AND id > ?`, sessionID, beforeID); err != nil {
		return fmt.Errorf("replacing messages: delete old: %w", err)
	}

	stmt, err := tx.Prepare(`
		INSERT INTO messages (session_id, role, content, content_json, content_type, tool_calls, tool_call_id, name, reasoning, reasoning_details, timestamp, tokens, is_summary, is_truncated)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return fmt.Errorf("replacing messages: prepare insert: %w", err)
	}
	defer stmt.Close()

	totalTokens := 0
	latest := time.Time{}

	for i, msg := range messages {
		ts := msg.Timestamp
		if ts.IsZero() {
			ts = time.Now()
		}
		if ts.After(latest) {
			latest = ts
		}
		totalTokens += msg.Tokens

		result, err := stmt.Exec(
			sessionID,
			msg.Role,
			msg.Content,
			nullIfEmpty(msg.ContentJSON),
			defaultContentType(msg.ContentType),
			nullIfEmpty(msg.ToolCalls),
			nullIfEmpty(msg.ToolCallID),
			nullIfEmpty(msg.Name),
			nullIfEmpty(msg.Reasoning),
			nullIfEmpty(msg.ReasoningDetails),
			sqliteTimestamp(ts),
			msg.Tokens,
			msg.IsSummary,
			msg.IsTruncated,
		)
		if err != nil {
			return fmt.Errorf("replacing messages: insert: %w", err)
		}
		id, err := result.LastInsertId()
		if err != nil {
			return fmt.Errorf("replacing messages: last insert id: %w", err)
		}
		messages[i].ID = id
	}

	if latest.IsZero() {
		latest = time.Now()
	}

	messageCount := len(messages)
	if beforeID > 0 {
		if err := tx.QueryRow(`SELECT COUNT(*), COALESCE(SUM(tokens), 0) FROM messages WHERE session_id = ?`, sessionID).Scan(&messageCount, &totalTokens); err != nil {
			return fmt.Errorf("replacing message tail: aggregate session stats: %w", err)
		}
	}
	// Update session stats within the same transaction for atomicity
	if _, err := tx.Exec(`
		UPDATE sessions
		SET message_count = ?, total_tokens = ?, last_active = ?
		WHERE session_id = ?
	`, messageCount, totalTokens, sqliteTimestamp(latest), sessionID); err != nil {
		return fmt.Errorf("replacing messages: update session stats: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("replacing messages: commit: %w", err)
	}
	committed = true

	s.notify(newEvent(EventSessionUpdated, sessionID, sessionID, map[string]any{
		"messageCount": messageCount,
		"totalTokens":  totalTokens,
		"lastActive":   latest,
	}))

	return nil
}

// GetMessages retrieves the canonical append sequence using limit/offset pagination.
// Wall-clock timestamps are metadata and may move backward between turns.
//
// Recommended indexes for optimal performance:
//
//	CREATE INDEX idx_messages_session ON messages(session_id);
//	CREATE INDEX idx_messages_session_role ON messages(session_id, role);
func (s *Store) GetMessages(sessionID string, limit int, offset int) ([]Message, error) {
	query := `
		SELECT id, session_id, role, content, content_json, content_type, tool_calls, tool_call_id, name, reasoning, reasoning_details, timestamp, tokens, is_summary, COALESCE(is_truncated, FALSE)
		FROM messages
		WHERE session_id = ?
		ORDER BY id ASC
		LIMIT ? OFFSET ?
	`
	rows, err := s.db.Query(query, sessionID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("querying messages: %w", err)
	}
	defer rows.Close()
	return scanMessages(rows)
}

func (s *Store) GetLatestMessages(sessionID string, limit int) ([]Message, error) {
	return s.getMessagesDescending(sessionID, nil, limit)
}

// GetMessagesBeforeID returns the latest limit messages with ID strictly
// less than beforeID, in chronological (ascending ID) order.
func (s *Store) GetMessagesBeforeID(sessionID string, beforeID int64, limit int) ([]Message, error) {
	if beforeID <= 0 {
		return nil, fmt.Errorf("beforeID must be positive")
	}
	return s.getMessagesDescending(sessionID, &beforeID, limit)
}

func (s *Store) getMessagesDescending(sessionID string, beforeID *int64, limit int) ([]Message, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("limit must be positive")
	}
	where := "session_id = ?"
	args := []any{sessionID}
	if beforeID != nil {
		where += " AND id < ?"
		args = append(args, *beforeID)
	}
	query := `
		SELECT id, session_id, role, content, content_json, content_type, tool_calls, tool_call_id, name, reasoning, reasoning_details, timestamp, tokens, is_summary, COALESCE(is_truncated, FALSE)
		FROM messages
		WHERE ` + where + `
		ORDER BY id DESC
		LIMIT ?
	`
	args = append(args, limit)
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("querying latest messages: %w", err)
	}
	defer rows.Close()
	messages, err := scanMessages(rows)
	if err != nil {
		return nil, err
	}
	slices.Reverse(messages)
	return messages, nil
}

func scanMessages(rows *sql.Rows) ([]Message, error) {
	messages := make([]Message, 0, 64)
	for rows.Next() {
		var msg Message
		var contentJSON sql.NullString
		var contentType sql.NullString
		var toolCalls sql.NullString
		var toolCallID sql.NullString
		var name sql.NullString
		var reasoning sql.NullString
		var reasoningDetails sql.NullString
		if err := rows.Scan(
			&msg.ID,
			&msg.SessionID,
			&msg.Role,
			&msg.Content,
			&contentJSON,
			&contentType,
			&toolCalls,
			&toolCallID,
			&name,
			&reasoning,
			&reasoningDetails,
			&msg.Timestamp,
			&msg.Tokens,
			&msg.IsSummary,
			&msg.IsTruncated,
		); err != nil {
			return nil, fmt.Errorf("scanning message: %w", err)
		}
		msg.ContentJSON = contentJSON.String
		msg.ContentType = defaultContentType(contentType.String)
		msg.ToolCalls = toolCalls.String
		msg.ToolCallID = toolCallID.String
		msg.Name = name.String
		msg.Reasoning = reasoning.String
		msg.ReasoningDetails = reasoningDetails.String
		messages = append(messages, msg)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating messages: %w", err)
	}
	return messages, nil
}

// GetMessagesWithCursor retrieves messages for a session using cursor-based pagination.
// More efficient than offset pagination for large datasets as it uses index seek.
// Pass nil cursor to get the first page.
//
// Recommended indexes for optimal performance:
//
//	CREATE INDEX idx_messages_session ON messages(session_id);
func (s *Store) GetMessagesWithCursor(sessionID string, cursor *Cursor, limit int) ([]Message, *Cursor, error) {
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, 1000) // Cap to prevent excessive memory usage

	version := MessageCursorVersion
	where, order := "session_id = ?", "id ASC"
	args := []any{sessionID}
	if cursor != nil {
		version = cursor.Version
		switch version {
		case 0:
			where += " AND (timestamp > ? OR (timestamp = ? AND id > ?))"
			order = "timestamp ASC, id ASC"
			stamp := sqliteTimestamp(cursor.Timestamp)
			args = append(args, stamp, stamp, cursor.ID)
		case MessageCursorVersion:
			where += " AND id > ?"
			args = append(args, cursor.ID)
		default:
			return nil, nil, fmt.Errorf("unsupported message cursor version %d", version)
		}
	}
	query := `
		SELECT id, session_id, role, content, content_json, content_type, tool_calls, tool_call_id, name, reasoning, reasoning_details, timestamp, tokens, is_summary, COALESCE(is_truncated, FALSE)
		FROM messages WHERE ` + where + ` ORDER BY ` + order + ` LIMIT ?`
	args = append(args, limit+1)

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("querying messages with cursor: %w", err)
	}
	defer rows.Close()

	messages := make([]Message, 0, limit)
	count := 0

	for rows.Next() {
		var msg Message
		var contentJSON sql.NullString
		var contentType sql.NullString
		var toolCalls sql.NullString
		var toolCallID sql.NullString
		var name sql.NullString
		var reasoning sql.NullString
		var reasoningDetails sql.NullString
		if err := rows.Scan(
			&msg.ID,
			&msg.SessionID,
			&msg.Role,
			&msg.Content,
			&contentJSON,
			&contentType,
			&toolCalls,
			&toolCallID,
			&name,
			&reasoning,
			&reasoningDetails,
			&msg.Timestamp,
			&msg.Tokens,
			&msg.IsSummary,
			&msg.IsTruncated,
		); err != nil {
			return nil, nil, fmt.Errorf("scanning message: %w", err)
		}
		msg.ContentJSON = contentJSON.String
		msg.ContentType = defaultContentType(contentType.String)
		msg.ToolCalls = toolCalls.String
		msg.ToolCallID = toolCallID.String
		msg.Name = name.String
		msg.Reasoning = reasoning.String
		msg.ReasoningDetails = reasoningDetails.String

		if count < limit {
			messages = append(messages, msg)
		}
		count++
	}

	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterating messages: %w", err)
	}

	var nextCursor *Cursor
	if count > limit {
		lastReturned := messages[len(messages)-1]
		nextCursor = &Cursor{
			ID:        lastReturned.ID,
			Timestamp: lastReturned.Timestamp,
			Version:   version,
		}
	}

	return messages, nextCursor, nil
}

// GetAllMessages retrieves all messages for a session.
func (s *Store) GetAllMessages(sessionID string) ([]Message, error) {
	return s.GetMessages(sessionID, -1, 0)
}

// GetMessagesWithSessions retrieves messages for multiple sessions in a single query.
// This eliminates N+1 query problems when loading sessions with their messages.
// Returns a map of sessionID -> messages for that session.
//
// Recommended indexes for optimal performance:
//
//	CREATE INDEX idx_messages_session ON messages(session_id);
func (s *Store) GetMessagesWithSessions(sessionIDs []string) (map[string][]Message, error) {
	if len(sessionIDs) == 0 {
		return make(map[string][]Message), nil
	}

	// Build parameterized IN clause
	placeholders := make([]string, len(sessionIDs))
	args := make([]any, len(sessionIDs))
	for i, id := range sessionIDs {
		placeholders[i] = "?"
		args[i] = id
	}

	query := fmt.Sprintf(`
		SELECT id, session_id, role, content, content_json, content_type, tool_calls, tool_call_id, name, reasoning, reasoning_details, timestamp, tokens, is_summary, COALESCE(is_truncated, FALSE)
		FROM messages
		WHERE session_id IN (%s)
		ORDER BY session_id, id ASC
	`, strings.Join(placeholders, ","))

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("querying messages for sessions: %w", err)
	}
	defer rows.Close()

	result := make(map[string][]Message)
	for _, id := range sessionIDs {
		result[id] = make([]Message, 0)
	}

	for rows.Next() {
		var msg Message
		var contentJSON sql.NullString
		var contentType sql.NullString
		var toolCalls sql.NullString
		var toolCallID sql.NullString
		var name sql.NullString
		var reasoning sql.NullString
		var reasoningDetails sql.NullString
		if err := rows.Scan(
			&msg.ID,
			&msg.SessionID,
			&msg.Role,
			&msg.Content,
			&contentJSON,
			&contentType,
			&toolCalls,
			&toolCallID,
			&name,
			&reasoning,
			&reasoningDetails,
			&msg.Timestamp,
			&msg.Tokens,
			&msg.IsSummary,
			&msg.IsTruncated,
		); err != nil {
			return nil, fmt.Errorf("scanning message: %w", err)
		}
		msg.ContentJSON = contentJSON.String
		msg.ContentType = defaultContentType(contentType.String)
		msg.ToolCalls = toolCalls.String
		msg.ToolCallID = toolCallID.String
		msg.Name = name.String
		msg.Reasoning = reasoning.String
		msg.ReasoningDetails = reasoningDetails.String
		result[msg.SessionID] = append(result[msg.SessionID], msg)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating messages: %w", err)
	}

	return result, nil
}

// GetSessionStats retrieves aggregated statistics for a session without loading all messages.
// This is useful for displaying session metadata in list views.
//
// Recommended indexes for optimal performance:
//
//	CREATE INDEX idx_messages_session_time ON messages(session_id, timestamp);
//	CREATE INDEX idx_messages_session_role ON messages(session_id, role);
func (s *Store) GetSessionStats(sessionID string) (*SessionStats, error) {
	query := `
		SELECT 
			COUNT(*) as message_count,
			COALESCE(SUM(tokens), 0) as total_tokens,
			MIN(timestamp) as first_message,
			MAX(timestamp) as last_message
		FROM messages
		WHERE session_id = ?
	`

	var stats SessionStats
	stats.SessionID = sessionID
	stats.RoleCounts = make(map[string]int)

	var firstMsgStr, lastMsgStr sql.NullString
	err := s.db.QueryRow(query, sessionID).Scan(
		&stats.MessageCount,
		&stats.TotalTokens,
		&firstMsgStr,
		&lastMsgStr,
	)
	if err != nil {
		return nil, fmt.Errorf("querying session stats: %w", err)
	}

	if firstMsgStr.Valid && firstMsgStr.String != "" {
		stats.FirstMessage = parseSQLiteTimestamp(firstMsgStr.String)
	}
	if lastMsgStr.Valid && lastMsgStr.String != "" {
		stats.LastMessage = parseSQLiteTimestamp(lastMsgStr.String)
	}

	// Get role distribution
	roleQuery := `
		SELECT role, COUNT(*) as count
		FROM messages
		WHERE session_id = ?
		GROUP BY role
	`
	roleRows, err := s.db.Query(roleQuery, sessionID)
	if err != nil {
		return nil, fmt.Errorf("querying role stats: %w", err)
	}
	defer roleRows.Close()

	for roleRows.Next() {
		var role string
		var count int
		if err := roleRows.Scan(&role, &count); err != nil {
			return nil, fmt.Errorf("scanning role stats: %w", err)
		}
		stats.RoleCounts[role] = count
	}

	if err := roleRows.Err(); err != nil {
		return nil, fmt.Errorf("iterating role stats: %w", err)
	}

	return &stats, nil
}

// GetLatestMessageByRole returns the most recent message for a role in a session.
func (s *Store) GetLatestMessageByRole(sessionID, role string) (*Message, error) {
	query := `
		SELECT id, session_id, role, content, content_json, content_type, tool_calls, tool_call_id, name, reasoning, reasoning_details, timestamp, tokens, is_summary, COALESCE(is_truncated, FALSE)
		FROM messages
		WHERE session_id = ? AND role = ?
		ORDER BY id DESC
		LIMIT 1
	`
	row := s.db.QueryRow(query, sessionID, role)

	var msg Message
	var contentJSON sql.NullString
	var contentType sql.NullString
	var toolCalls sql.NullString
	var toolCallID sql.NullString
	var name sql.NullString
	var reasoning sql.NullString
	var reasoningDetails sql.NullString
	if err := row.Scan(
		&msg.ID,
		&msg.SessionID,
		&msg.Role,
		&msg.Content,
		&contentJSON,
		&contentType,
		&toolCalls,
		&toolCallID,
		&name,
		&reasoning,
		&reasoningDetails,
		&msg.Timestamp,
		&msg.Tokens,
		&msg.IsSummary,
		&msg.IsTruncated,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("scanning latest message by role: %w", err)
	}
	msg.ContentJSON = contentJSON.String
	msg.ContentType = defaultContentType(contentType.String)
	msg.ToolCalls = toolCalls.String
	msg.ToolCallID = toolCallID.String
	msg.Name = name.String
	msg.Reasoning = reasoning.String
	msg.ReasoningDetails = reasoningDetails.String

	return &msg, nil
}

// GetRecentMessagesByRole returns the most recent messages for a role across sessions.
func (s *Store) GetRecentMessagesByRole(role string, limit int) ([]Message, error) {
	query := `
		SELECT id, session_id, role, content, content_json, content_type, tool_calls, tool_call_id, name, reasoning, reasoning_details, timestamp, tokens, is_summary, COALESCE(is_truncated, FALSE)
		FROM messages
		WHERE role = ?
		ORDER BY timestamp DESC
		LIMIT ?
	`
	rows, err := s.db.Query(query, role, limit)
	if err != nil {
		return nil, fmt.Errorf("querying recent messages by role: %w", err)
	}
	defer rows.Close()

	var messages []Message
	for rows.Next() {
		var msg Message
		var contentJSON sql.NullString
		var contentType sql.NullString
		var toolCalls sql.NullString
		var toolCallID sql.NullString
		var name sql.NullString
		var reasoning sql.NullString
		var reasoningDetails sql.NullString
		if err := rows.Scan(
			&msg.ID,
			&msg.SessionID,
			&msg.Role,
			&msg.Content,
			&contentJSON,
			&contentType,
			&toolCalls,
			&toolCallID,
			&name,
			&reasoning,
			&reasoningDetails,
			&msg.Timestamp,
			&msg.Tokens,
			&msg.IsSummary,
			&msg.IsTruncated,
		); err != nil {
			return nil, fmt.Errorf("scanning recent message: %w", err)
		}
		msg.ContentJSON = contentJSON.String
		msg.ContentType = defaultContentType(contentType.String)
		msg.ToolCalls = toolCalls.String
		msg.ToolCallID = toolCallID.String
		msg.Name = name.String
		msg.Reasoning = reasoning.String
		msg.ReasoningDetails = reasoningDetails.String
		messages = append(messages, msg)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating recent messages: %w", err)
	}
	return messages, nil
}

// parseSQLiteTimestamp parses timestamps from SQLite which may be in various formats.
// SQLite stores timestamps in UTC by default but may return them in different formats.
// MIN/MAX aggregates can return Go's time.String() format when the column contains time.Time values.
func parseSQLiteTimestamp(value string) time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}
	}

	// Try common SQLite timestamp formats first
	formats := []string{
		time.RFC3339,                    // 2006-01-02T15:04:05Z
		time.RFC3339Nano,                // 2006-01-02T15:04:05.999999999Z
		"2006-01-02 15:04:05",           // Basic SQLite format
		"2006-01-02 15:04:05.999999999", // With nanoseconds
		"2006-01-02T15:04:05",           // Date-only with T separator
	}

	for _, format := range formats {
		if ts, err := time.ParseInLocation(format, value, time.UTC); err == nil {
			return ts
		}
	}

	// Handle Go's time.String() format which may include monotonic clock reading
	// Format: "2006-01-02 15:04:05.999999999 -0700 MST m=+0.000000000"
	// Strip the monotonic clock reading (" m=+...") if present
	if idx := strings.Index(value, " m="); idx != -1 {
		value = value[:idx]
	}

	// Try parsing the time.String() format without monotonic reading
	if ts, err := time.Parse("2006-01-02 15:04:05.999999999 -0700 MST", value); err == nil {
		return ts
	}

	// Try without nanoseconds
	if ts, err := time.Parse("2006-01-02 15:04:05 -0700 MST", value); err == nil {
		return ts
	}

	return time.Time{}
}

func defaultContentType(value string) string {
	value = strings.TrimSpace(strings.ToLower(value))
	if value == "" {
		return "text"
	}
	return value
}

func nullIfEmpty(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return value
}

// SaveMessagesBatch efficiently saves multiple messages in a single transaction.
// This reduces database round-trips compared to calling SaveMessage for each message.
func (s *Store) SaveMessagesBatch(messages []*Message) error {
	if len(messages) == 0 {
		return nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin batch transaction: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	stmt, err := tx.Prepare(`
		INSERT INTO messages (session_id, role, content, content_json, content_type, tool_calls, tool_call_id, name, reasoning, reasoning_details, timestamp, tokens, is_summary, is_truncated)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return fmt.Errorf("prepare batch insert: %w", err)
	}
	defer stmt.Close()

	now := time.Now()

	type sessionStats struct {
		count  int
		tokens int
		latest time.Time
	}
	perSession := make(map[string]*sessionStats)

	for _, msg := range messages {
		if msg == nil {
			continue
		}
		if msg.Timestamp.IsZero() {
			msg.Timestamp = now
		}

		ss := perSession[msg.SessionID]
		if ss == nil {
			ss = &sessionStats{}
			perSession[msg.SessionID] = ss
		}
		ss.count++
		ss.tokens += msg.Tokens
		if msg.Timestamp.After(ss.latest) {
			ss.latest = msg.Timestamp
		}

		result, err := stmt.Exec(
			msg.SessionID,
			msg.Role,
			msg.Content,
			nullIfEmpty(msg.ContentJSON),
			defaultContentType(msg.ContentType),
			nullIfEmpty(msg.ToolCalls),
			nullIfEmpty(msg.ToolCallID),
			nullIfEmpty(msg.Name),
			nullIfEmpty(msg.Reasoning),
			nullIfEmpty(msg.ReasoningDetails),
			sqliteTimestamp(msg.Timestamp),
			msg.Tokens,
			msg.IsSummary,
			msg.IsTruncated,
		)
		if err != nil {
			return fmt.Errorf("batch insert message: %w", err)
		}

		id, err := result.LastInsertId()
		if err != nil {
			return fmt.Errorf("get last insert id: %w", err)
		}
		msg.ID = id
	}

	// Update session stats for all sessions
	for sid, ss := range perSession {
		update := `
			UPDATE sessions
			SET message_count = message_count + ?,
			    total_tokens = total_tokens + ?,
			    last_active = ?
			WHERE session_id = ?
		`
		if _, err := tx.Exec(update, ss.count, ss.tokens, ss.latest, sid); err != nil {
			return fmt.Errorf("update session stats: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit batch transaction: %w", err)
	}
	committed = true

	// Notify after successful commit
	for _, msg := range messages {
		if msg == nil {
			continue
		}
		msgCopy := *msg
		s.notify(newEvent(EventMessageCreated, msg.SessionID, msg.ID, msgCopy))
	}

	for sid, ss := range perSession {
		s.notify(newEvent(EventSessionUpdated, sid, sid, map[string]any{
			"lastActive":    now,
			"messageDelta":  ss.count,
			"tokensDelta":   ss.tokens,
			"latestMessage": ss.latest,
		}))
	}

	return nil
}
