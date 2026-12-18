package ipc

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"m31labs.dev/buckley/pkg/ipc/command"
	"m31labs.dev/buckley/pkg/storage"
)

// Grants live only for the lifetime of this server. A grant is bound to a
// named recipient, the original session row and one method set. Its secret
// cannot be used as an API credential or as the owner's session token.
type sessionShares struct {
	mu     sync.Mutex
	grants map[string]sessionGrant
}

type sessionGrant struct {
	sessionID, owner, recipient, access string
	created, expires                    time.Time
	digest                              [sha256.Size]byte
}

func (s *Server) setupShareRoutes(api chi.Router) {
	api.Post("/sessions/{sessionID}/shares", s.handleSessionShare)
	api.Delete("/sessions/{sessionID}/shares/{shareID}", s.handleSessionShare)
	api.Get("/sessions/{sessionID}/shares/{shareID}/messages", s.handleSharedSession)
	api.Post("/sessions/{sessionID}/shares/{shareID}/commands", s.handleSharedSession)
}

func (s *Server) handleSessionShare(w http.ResponseWriter, r *http.Request) {
	p, ok := requireScope(w, r, storage.TokenScopeMember)
	if !ok {
		return
	}
	row, err := s.store.GetSession(chi.URLParam(r, "sessionID"))
	if err != nil || !principalCanAccessSession(p, row) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodDelete {
		id := chi.URLParam(r, "shareID")
		s.shares.mu.Lock()
		grant, exists := s.shares.grants[id]
		if exists && grant.sessionID == row.ID {
			delete(s.shares.grants, id)
		}
		s.shares.mu.Unlock()
		if !exists || grant.sessionID != row.ID {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var body struct {
		Recipient string `json:"recipient"`
		Access    string `json:"access"`
		TTL       int    `json:"ttlSeconds"`
	}
	if status, err := decodeJSONBody(w, r, &body, 4096, false); err != nil {
		respondError(w, status, err)
		return
	}
	body.Recipient = strings.TrimSpace(body.Recipient)
	if body.Recipient == "" || strings.EqualFold(body.Recipient, "anonymous") || len(body.Recipient) > 256 ||
		(body.Access != "view" && body.Access != "control") || body.TTL < 1 || body.TTL > 86400 {
		respondError(w, http.StatusBadRequest, errors.New("provide a named recipient, view or control access, and a lifetime of 1 to 86400 seconds"))
		return
	}
	now := time.Now().UTC()
	id, token := rand.Text(), rand.Text()
	grant := sessionGrant{sessionID: row.ID, owner: row.Principal, recipient: body.Recipient, access: body.Access, created: row.CreatedAt, expires: now.Add(time.Duration(body.TTL) * time.Second), digest: sha256.Sum256([]byte(token))}
	s.shares.mu.Lock()
	if s.shares.grants == nil {
		s.shares.grants = make(map[string]sessionGrant)
	}
	for key, g := range s.shares.grants {
		if !now.Before(g.expires) {
			delete(s.shares.grants, key)
		}
	}
	if len(s.shares.grants) >= 4096 {
		s.shares.mu.Unlock()
		respondError(w, http.StatusTooManyRequests, errors.New("too many active shares"))
		return
	}
	s.shares.grants[id] = grant
	s.shares.mu.Unlock()
	respondJSONStatus(w, http.StatusCreated, map[string]any{"sessionId": row.ID, "shareId": id, "recipient": body.Recipient, "access": body.Access, "expiresAt": grant.expires, "token": token})
}

func (s *Server) handleSharedSession(w http.ResponseWriter, r *http.Request) {
	control := r.Method == http.MethodPost
	required := storage.TokenScopeViewer
	if control {
		required = storage.TokenScopeMember
	}
	p, ok := requireScope(w, r, required)
	if !ok {
		return
	}
	if _, known := scopeRank[strings.ToLower(p.Scope)]; !known || strings.EqualFold(p.Name, "anonymous") {
		http.NotFound(w, r)
		return
	}
	var body struct {
		Content string `json:"content"`
	}
	if control {
		if status, err := decodeJSONBody(w, r, &body, maxBodyBytesCommand, false); err != nil {
			respondError(w, status, err)
			return
		}
	}
	s.shares.mu.Lock()
	grant, exists := s.shares.grants[chi.URLParam(r, "shareID")]
	s.shares.mu.Unlock()
	digest := sha256.Sum256([]byte(r.Header.Get("X-Buckley-Session-Token")))
	if !exists || !time.Now().Before(grant.expires) || grant.sessionID != chi.URLParam(r, "sessionID") ||
		grant.recipient != p.Name || (control && grant.access != "control") || subtle.ConstantTimeCompare(grant.digest[:], digest[:]) != 1 {
		http.NotFound(w, r)
		return
	}
	row, err := s.store.GetSession(grant.sessionID)
	if err != nil || row == nil || row.Principal != grant.owner || !row.CreatedAt.Equal(grant.created) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if control {
		if !commandTargetAvailable(s) {
			respondError(w, http.StatusServiceUnavailable, errors.New("commands not enabled"))
			return
		}
		if strings.HasPrefix(strings.TrimSpace(body.Content), "/") {
			respondError(w, http.StatusBadRequest, errors.New("shared control accepts plain input only"))
			return
		}
		s.submitSessionCommand(w, r, command.SessionCommand{SessionID: row.ID, AcceptedBy: p.Name, Type: "input", Content: body.Content})
		return
	}
	rows, err := s.store.GetLatestMessages(row.ID, 50)
	if err != nil {
		respondError(w, http.StatusInternalServerError, errors.New("unable to read session"))
		return
	}
	type publicMessage struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	messages := make([]publicMessage, 0, len(rows))
	for _, m := range rows {
		if (m.Role == "user" || m.Role == "assistant") && !m.IsSummary && !m.IsTruncated && m.ToolCalls == "" && m.Content != "" {
			messages = append(messages, publicMessage{Role: m.Role, Content: m.Content})
		}
	}
	respondJSON(w, map[string]any{"sessionId": row.ID, "messages": messages})
}
