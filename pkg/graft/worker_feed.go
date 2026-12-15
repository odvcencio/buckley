package graft

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

const maxWorkerMessageBytes = 2048
const workerFeedEvent = "buckley_message"

// Message is a message received through the Graft feed.
type Message struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Text     string `json:"text"`
	FeedHash string `json:"feed_hash"`
}

// Peer is an opted-in Buckley worker in the same parent session group.
// Resources are entity-qualified (file::entityKey) when the claim is entity-specific.
type Peer struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	RunID     string   `json:"run_id"`
	Resources []string `json:"resources"`
}

func workerPrefix(group string) string {
	sum := sha256.Sum256([]byte(group))
	return "buckley-" + hex.EncodeToString(sum[:])[:16] + "-"
}

func (w *Worker) workerName() string {
	return workerPrefix(w.group) + w.runID
}

func (w *Worker) validate() error {
	if w == nil || w.c == nil {
		return fmt.Errorf("graft worker: coordinator is nil")
	}
	if strings.TrimSpace(w.runID) == "" {
		return fmt.Errorf("graft worker: run ID is blank")
	}
	if strings.TrimSpace(w.group) == "" {
		return fmt.Errorf("graft worker: group is blank")
	}
	return nil
}

// Send publishes a message to another active worker in the same group, or to "*" for broadcast.
func (w *Worker) Send(to, message string) error {
	if err := w.validate(); err != nil {
		return err
	}
	if !utf8.ValidString(message) {
		return fmt.Errorf("graft worker: message is not valid UTF-8")
	}
	if strings.TrimSpace(message) == "" {
		return fmt.Errorf("graft worker: message is blank")
	}
	if len(message) > maxWorkerMessageBytes {
		return fmt.Errorf("graft worker: message exceeds %d bytes", maxWorkerMessageBytes)
	}
	if strings.TrimSpace(to) == "" {
		return fmt.Errorf("graft worker: recipient is blank")
	}
	if to != "*" {
		if to == w.runID {
			return fmt.Errorf("graft worker: recipient is self")
		}
		peers, err := w.Peers()
		if err != nil {
			return err
		}
		found := false
		for _, p := range peers {
			if p.RunID == to {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("graft worker: recipient %q is not an active worker in this group", to)
		}
	}
	detail := map[string]any{
		"from": w.runID,
		"to":   to,
		"text": message,
	}
	if err := w.c.PublishToFeed(workerFeedEvent, detail); err != nil {
		return fmt.Errorf("graft worker: publishing message: %w", err)
	}
	return nil
}

// Peers lists opted-in Buckley workers in the same group, excluding self.
// Peer Resources preserve entity precision: entity claims report
// file::entityKey, while whole-file claims report just the file.
func (w *Worker) Peers() ([]Peer, error) {
	if err := w.validate(); err != nil {
		return nil, err
	}
	agents, err := w.c.ListAgents()
	if err != nil {
		return nil, fmt.Errorf("graft worker: listing agents: %w", err)
	}
	claims, err := w.c.ListClaims()
	if err != nil {
		return nil, fmt.Errorf("graft worker: listing claims: %w", err)
	}
	prefix := workerPrefix(w.group)
	selfName := w.workerName()
	// Index claims by owning agent once, instead of rescanning the full
	// claim list for every agent.
	claimsByAgent := make(map[string]map[string]bool, len(claims))
	for _, cl := range claims {
		if cl.File == "" || cl.EntityKey == "" {
			continue
		}
		rel := cl.File
		if cl.EntityKey != "file:"+cl.File {
			rel += "::" + cl.EntityKey
		}
		set := claimsByAgent[cl.Agent]
		if set == nil {
			set = make(map[string]bool)
			claimsByAgent[cl.Agent] = set
		}
		set[rel] = true
	}
	peers := make([]Peer, 0)
	for _, a := range agents {
		if !strings.HasPrefix(a.Name, prefix) || a.Name == selfName {
			continue
		}
		runID := strings.TrimPrefix(a.Name, prefix)
		if strings.TrimSpace(runID) == "" || runID == w.runID {
			continue
		}
		resourceSet := claimsByAgent[a.ID]
		resources := make([]string, 0, len(resourceSet))
		for r := range resourceSet {
			resources = append(resources, r)
		}
		sort.Strings(resources)
		peers = append(peers, Peer{ID: a.ID, Name: a.Name, RunID: runID, Resources: resources})
	}
	sort.Slice(peers, func(i, j int) bool { return peers[i].RunID < peers[j].RunID })
	return peers, nil
}

// Status returns workspace-wide agents and claims, including other parent groups.
func (w *Worker) Status() (*Status, error) {
	if w == nil {
		return nil, fmt.Errorf("graft worker: not configured")
	}
	return WorkspaceStatus(w.root)
}

// inboxCursorState caches the leading feed prefix processed by Inbox so
// repeated polls only filter events published since the previous poll.
// headHash/tailHash anchor the cached prefix in WalkFeed's newest-first
// order; if either anchor is absent from a later walk, the cache is
// discarded and the feed is rescanned from scratch.
type inboxCursorState struct {
	headHash  string
	tailHash  string
	processed int
	messages  []Message
}

// Inbox returns the latest messages addressed to this worker. It is non-destructive.
func (w *Worker) Inbox() ([]Message, error) {
	if err := w.validate(); err != nil {
		return nil, err
	}
	w.feedMu.Lock()
	defer w.feedMu.Unlock()
	events, err := w.c.WalkFeed("", 128)
	if err != nil {
		return nil, fmt.Errorf("graft worker: walking feed: %w", err)
	}
	if len(events) == 0 {
		w.feedCursor = inboxCursorState{}
		return []Message{}, nil
	}
	prefix := workerPrefix(w.group)
	selfName := w.workerName()
	matchAt := func(i int) (Message, bool) {
		ev := events[i]
		if ev.Event != workerFeedEvent {
			return Message{}, false
		}
		if !strings.HasPrefix(ev.AgentName, prefix) || ev.AgentName == selfName {
			return Message{}, false
		}
		from := strings.TrimPrefix(ev.AgentName, prefix)
		if strings.TrimSpace(from) == "" || from == w.runID {
			return Message{}, false
		}
		to, _ := ev.Detail["to"].(string)
		if to != w.runID && to != "*" {
			return Message{}, false
		}
		text, _ := ev.Detail["text"].(string)
		if len(text) > maxWorkerMessageBytes {
			return Message{}, false
		}
		return Message{From: from, To: to, Text: text, FeedHash: ev.FeedHash}, true
	}

	// Locate the previously processed prefix in the current walk. Events
	// before freshEnd are newly published; the cached region between
	// freshEnd and tailStart has already been filtered and is reused
	// without rescanning.
	cursor := w.feedCursor
	freshEnd, tailStart := 0, 0
	matched := false
	if cursor.headHash != "" && cursor.processed > 0 {
		for i := range events {
			if events[i].FeedHash != cursor.headHash {
				continue
			}
			candidateTail := i + cursor.processed - 1
			if candidateTail < len(events) && events[candidateTail].FeedHash == cursor.tailHash {
				matched = true
				freshEnd = i
				tailStart = candidateTail + 1
			}
			break
		}
	}

	messages := make([]Message, 0)
	processed := 0
	if matched {
		for i := 0; i < freshEnd; i++ {
			if m, ok := matchAt(i); ok {
				messages = append(messages, m)
			}
		}
		messages = append(messages, cursor.messages...)
		processed = tailStart
		// Fill from the previously unprocessed tail only when the fresh
		// and cached records yield fewer than 16 messages, mirroring the
		// scan-until-16 behaviour of a full rescan.
		for processed < len(events) && len(messages) < 16 {
			if m, ok := matchAt(processed); ok {
				messages = append(messages, m)
			}
			processed++
		}
	} else {
		for processed < len(events) && len(messages) < 16 {
			if m, ok := matchAt(processed); ok {
				messages = append(messages, m)
			}
			processed++
		}
	}

	tailHash := ""
	if processed > 0 {
		tailHash = events[processed-1].FeedHash
	}
	w.feedCursor = inboxCursorState{
		headHash:  events[0].FeedHash,
		tailHash:  tailHash,
		processed: processed,
		messages:  messages,
	}

	result := make([]Message, 0, min(len(messages), 16))
	for _, m := range messages {
		if len(result) >= 16 {
			break
		}
		result = append(result, m)
	}
	return result, nil
}

// RunID returns this worker's run ID.
func (w *Worker) RunID() string {
	if w == nil {
		return ""
	}
	return w.runID
}
