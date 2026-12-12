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
	peers := make([]Peer, 0)
	for _, a := range agents {
		if !strings.HasPrefix(a.Name, prefix) || a.Name == selfName {
			continue
		}
		runID := strings.TrimPrefix(a.Name, prefix)
		if strings.TrimSpace(runID) == "" || runID == w.runID {
			continue
		}
		resourceSet := map[string]bool{}
		for _, cl := range claims {
			if cl.Agent == a.ID && cl.File != "" && cl.EntityKey != "" {
				rel := cl.File
				if cl.EntityKey != "file:"+cl.File {
					rel += "::" + cl.EntityKey
				}
				resourceSet[rel] = true
			}
		}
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

// Inbox returns the latest messages addressed to this worker. It is non-destructive.
func (w *Worker) Inbox() ([]Message, error) {
	if err := w.validate(); err != nil {
		return nil, err
	}
	events, err := w.c.WalkFeed("", 128)
	if err != nil {
		return nil, fmt.Errorf("graft worker: walking feed: %w", err)
	}
	prefix := workerPrefix(w.group)
	selfName := w.workerName()
	messages := make([]Message, 0)
	for _, ev := range events {
		if ev.Event != workerFeedEvent {
			continue
		}
		if !strings.HasPrefix(ev.AgentName, prefix) || ev.AgentName == selfName {
			continue
		}
		from := strings.TrimPrefix(ev.AgentName, prefix)
		if strings.TrimSpace(from) == "" || from == w.runID {
			continue
		}
		to, _ := ev.Detail["to"].(string)
		if to != w.runID && to != "*" {
			continue
		}
		text, _ := ev.Detail["text"].(string)
		if len(text) > maxWorkerMessageBytes {
			continue
		}
		messages = append(messages, Message{From: from, To: to, Text: text, FeedHash: ev.FeedHash})
		if len(messages) >= 16 {
			break
		}
	}
	return messages, nil
}

// RunID returns this worker's run ID.
func (w *Worker) RunID() string {
	if w == nil {
		return ""
	}
	return w.runID
}
