package ipc

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type uiEventForwarder struct {
	ch chan string
}

func (f *uiEventForwarder) BroadcastEvent(event Event) {
	reason := strings.TrimSpace(event.Type)
	if reason == "" {
		reason = "hub"
	}
	select {
	case f.ch <- reason:
	default:
	}
}

func (f *uiEventForwarder) wantsEvent(Event) bool { return true }

type fileStatSig struct {
	exists bool
	size   int64
	mtime  int64
}

func statSig(path string) fileStatSig {
	if path == "" {
		return fileStatSig{}
	}
	info, err := os.Stat(path)
	if err != nil {
		return fileStatSig{}
	}
	return fileStatSig{exists: true, size: info.Size(), mtime: info.ModTime().UnixNano()}
}

func (s *Server) handleUIEvents(w http.ResponseWriter, r *http.Request) {
	if principalFromContext(r.Context()) == nil {
		httpError(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		httpError(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	fwd := &uiEventForwarder{ch: make(chan string, 16)}
	if s.hub != nil {
		s.hub.AddForwarder(fwd)
		defer s.hub.RemoveForwarder(fwd)
	}

	home, _ := os.UserHomeDir()
	auditPath := strings.TrimSpace(os.Getenv("BUCKLEY_ARBITER_AUDIT_LOG"))
	if auditPath == "" && home != "" {
		auditPath = filepath.Join(home, ".buckley", "arbiter-audit.jsonl")
	}
	if strings.EqualFold(auditPath, "off") || strings.EqualFold(auditPath, "false") || auditPath == "0" {
		auditPath = ""
	}
	var swarmDir string
	if home != "" {
		swarmDir = filepath.Join(home, ".buckley", "swarms")
	}
	lastAudit := statSig(auditPath)
	lastSwarm := statSig(swarmDir)

	statTick := time.NewTicker(1 * time.Second)
	defer statTick.Stop()
	pingTick := time.NewTicker(25 * time.Second)
	defer pingTick.Stop()

	writeRefresh := func(reason string) bool {
		payload, _ := json.Marshal(map[string]string{"reason": reason})
		if _, err := fmt.Fprintf(w, "event: refresh\ndata: %s\n\n", payload); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case reason := <-fwd.ch:
			if !writeRefresh(reason) {
				return
			}
		case <-statTick.C:
			curAudit := statSig(auditPath)
			curSwarm := statSig(swarmDir)
			if curAudit != lastAudit {
				lastAudit = curAudit
				if !writeRefresh("arbiter") {
					return
				}
			} else if curSwarm != lastSwarm {
				lastSwarm = curSwarm
				if !writeRefresh("swarm") {
					return
				}
			}
		case <-pingTick.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) handleSystemPulse(w http.ResponseWriter, r *http.Request) {
	provider := s.systemTelemetryProvider()
	if provider == nil {
		respondJSON(w, map[string]any{"pulse": nil, "swarms": []any{}, "arbiter_events": []any{}})
		return
	}
	ctx := r.Context()
	pulse := provider.SystemPulse(ctx, s.projectRoot)
	swarms, _ := provider.ListSwarms(ctx, 20)
	_, events, _ := provider.ListArbiter(ctx, "", 30)
	respondJSON(w, map[string]any{
		"pulse":          pulse,
		"swarms":         swarms,
		"arbiter_events": events,
	})
}
