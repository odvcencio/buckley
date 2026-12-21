package rules

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	maxPolicyAuditRing     = 512
	maxPolicyAuditLogBytes = int64(4 << 20)
	maxPolicyAuditLine     = 64 << 10
)

// PolicyAuditEvent records one Arbiter rule or strategy evaluation.
type PolicyAuditEvent struct {
	Timestamp  time.Time `json:"timestamp"`
	Domain     string    `json:"domain"`
	Kind       string    `json:"kind"` // "rule" or "strategy"
	Strategy   string    `json:"strategy,omitempty"`
	Rule       string    `json:"rule,omitempty"`
	Action     string    `json:"action,omitempty"`
	Outcome    string    `json:"outcome,omitempty"`
	Selected   string    `json:"selected,omitempty"`
	Priority   int       `json:"priority,omitempty"`
	MatchCount int       `json:"match_count"`
	Fallback   bool      `json:"fallback,omitempty"`
	DurationUS int64     `json:"duration_us"`
	Error      string    `json:"error,omitempty"`
}

// DomainStatus summarizes one loaded .arb domain and its fact contract.
type DomainStatus struct {
	Domain    string      `json:"domain"`
	Purpose   string      `json:"purpose"`
	Source    string      `json:"source"` // "embedded" or "override"
	FactCount int         `json:"fact_count"`
	Facts     []FactField `json:"facts,omitempty"`
	HasRules  bool        `json:"has_rules"`
	HasStrats bool        `json:"has_strategies"`
}

var (
	auditMu      sync.Mutex
	auditRing    = make([]PolicyAuditEvent, 0, maxPolicyAuditRing)
	auditHead    int
	auditCount   int
	auditLogPath string
)

// EnableAuditLog configures an optional append-only JSONL file for Arbiter
// evaluation events. Passing an empty string disables file logging while
// keeping the in-memory ring buffer active.
func EnableAuditLog(path string) {
	auditMu.Lock()
	auditLogPath = strings.TrimSpace(path)
	auditMu.Unlock()
}

func recordAuditEvent(ev PolicyAuditEvent) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	auditMu.Lock()
	if len(auditRing) < maxPolicyAuditRing {
		auditRing = append(auditRing, ev)
		auditCount = len(auditRing)
		auditHead = 0
	} else {
		auditRing[auditHead] = ev
		auditHead = (auditHead + 1) % maxPolicyAuditRing
	}
	path := auditLogPath
	auditMu.Unlock()

	if path != "" {
		appendAuditJSONL(path, ev)
	}
}

func appendAuditJSONL(path string, ev PolicyAuditEvent) {
	data, err := json.Marshal(ev)
	if err != nil {
		return
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	auditMu.Lock()
	defer auditMu.Unlock()
	if info, err := os.Stat(path); err == nil && info.Size() >= maxPolicyAuditLogBytes {
		trimAuditJSONL(path, maxPolicyAuditLogBytes/2)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(data)
	_ = f.Close()
}

func trimAuditJSONL(path string, keepBytes int64) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	info, err := f.Stat()
	if err != nil || info.Size() <= keepBytes {
		_ = f.Close()
		return
	}
	if _, err := f.Seek(info.Size()-keepBytes, io.SeekStart); err != nil {
		_ = f.Close()
		return
	}
	rest, err := io.ReadAll(f)
	_ = f.Close()
	if err != nil {
		return
	}
	if idx := strings.IndexByte(string(rest), '\n'); idx >= 0 && idx+1 < len(rest) {
		rest = rest[idx+1:]
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, rest, 0o600); err == nil {
		_ = os.Rename(tmp, path)
	}
}

// RecentAuditEvents returns up to limit newest-first events from the live ring buffer.
func RecentAuditEvents(limit int) []PolicyAuditEvent {
	if limit <= 0 {
		limit = maxPolicyAuditRing
	}
	auditMu.Lock()
	n := auditCount
	snapshot := make([]PolicyAuditEvent, n)
	if len(auditRing) < maxPolicyAuditRing {
		copy(snapshot, auditRing)
	} else {
		for i := range n {
			snapshot[i] = auditRing[(auditHead+i)%maxPolicyAuditRing]
		}
	}
	auditMu.Unlock()

	out := make([]PolicyAuditEvent, 0, min(n, limit))
	for i := len(snapshot) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, snapshot[i])
	}
	return out
}

type auditDedupKey struct {
	ts       int64
	domain   string
	kind     string
	rule     string
	strategy string
	outcome  string
}

// ReadAuditEvents merges persisted JSONL events from path with the live
// in-memory ring buffer, deduplicates them, and returns up to limit events
// sorted newest-first.
func ReadAuditEvents(path string, limit int) []PolicyAuditEvent {
	if limit <= 0 {
		limit = 200
	}
	seen := make(map[auditDedupKey]struct{})
	merged := make([]PolicyAuditEvent, 0, limit)
	add := func(ev PolicyAuditEvent) {
		k := auditDedupKey{
			ts:       ev.Timestamp.UnixNano(),
			domain:   ev.Domain,
			kind:     ev.Kind,
			rule:     ev.Rule,
			strategy: ev.Strategy,
			outcome:  ev.Outcome,
		}
		if _, dup := seen[k]; dup {
			return
		}
		seen[k] = struct{}{}
		merged = append(merged, ev)
	}

	for _, ev := range RecentAuditEvents(maxPolicyAuditRing) {
		add(ev)
	}

	if path = strings.TrimSpace(path); path != "" {
		f, err := os.Open(path)
		if err == nil {
			if info, serr := f.Stat(); serr == nil && info.Size() > maxPolicyAuditLogBytes {
				_, _ = f.Seek(info.Size()-maxPolicyAuditLogBytes, io.SeekStart)
			}
			sc := bufio.NewScanner(f)
			sc.Buffer(make([]byte, 0, 16<<10), maxPolicyAuditLine)
			for sc.Scan() {
				line := strings.TrimSpace(sc.Text())
				if line == "" || line[0] != '{' {
					continue
				}
				var ev PolicyAuditEvent
				if err := json.Unmarshal([]byte(line), &ev); err == nil && ev.Domain != "" {
					add(ev)
				}
			}
			_ = f.Close()
		}
	}

	sort.SliceStable(merged, func(i, j int) bool {
		return merged[i].Timestamp.After(merged[j].Timestamp)
	})
	if len(merged) > limit {
		merged = merged[:limit]
	}
	return merged
}

func (l *Loader) hasOverride(domain string) bool {
	if l == nil || strings.TrimSpace(l.overrideDir) == "" {
		return false
	}
	if err := validateRuleDomain(domain); err != nil {
		return false
	}
	path := filepath.Join(l.overrideDir, filepath.FromSlash(domain+".arb"))
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// DomainStatuses returns metadata for every loaded .arb domain sorted by name.
func (e *Engine) DomainStatuses() []DomainStatus {
	if e == nil {
		return nil
	}
	contracts := make(map[string]FactContract)
	for _, c := range FactContracts() {
		contracts[c.Domain] = c
	}

	e.mu.RLock()
	out := make([]DomainStatus, 0, len(e.compiled))
	for domain, prog := range e.compiled {
		source := "embedded"
		if e.loader.hasOverride(domain) {
			source = "override"
		}
		c := contracts[domain]
		out = append(out, DomainStatus{
			Domain:    domain,
			Purpose:   c.Purpose,
			Source:    source,
			FactCount: len(c.Facts),
			Facts:     c.Facts,
			HasRules:  prog != nil && prog.Ruleset != nil,
			HasStrats: prog != nil && prog.Strategies != nil,
		})
	}
	e.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		return out[i].Domain < out[j].Domain
	})
	return out
}
