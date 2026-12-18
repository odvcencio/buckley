package storage

// GetFirstMessageByRole returns the first appended message for a role in a session.
// It returns nil when the session has no message with that role.
func (s *Store) GetFirstMessageByRole(sessionID, role string) (*Message, error) {
	return singleMessage(s.db.QueryRow(`SELECT `+orderedMessageColumns+` FROM messages
 WHERE session_id = ? AND role = ? ORDER BY id LIMIT 1`, sessionID, role))
}
