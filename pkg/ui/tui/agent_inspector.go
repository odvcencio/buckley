package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/tool/builtin"
	"m31labs.dev/buckley/pkg/ui/widgets"
)

func inspectAgentRuns(runs []agentcoord.Run) ([]widgets.ActivityRecord, bool) {
	records := make([]widgets.ActivityRecord, 0, len(runs))
	active := false
	for _, run := range runs {
		name := strings.TrimSpace(run.Task.Agent)
		if name == "" {
			name = "agent"
		}
		title := name + " · " + string(run.State)
		var details strings.Builder
		fmt.Fprintf(&details, "Run %s\n", run.ID)
		if run.ParentRunID != "" {
			fmt.Fprintf(&details, "Parent %s\n", run.ParentRunID)
		}
		if run.Task.Model != "" {
			fmt.Fprintf(&details, "Model %s\n", run.Task.Model)
		}
		if !run.HeartbeatAt.IsZero() {
			fmt.Fprintf(&details, "Last update %s\n", run.HeartbeatAt.Local().Format("15:04:05"))
		}
		if u := run.Result.Usage; u != nil {
			title += fmt.Sprintf(" · %d tok", u.InputTokens+u.OutputTokens)
			fmt.Fprintf(&details, "%d in / %d out · %d tools\n", u.InputTokens, u.OutputTokens, u.ToolCalls)
			if u.CostKnown {
				fmt.Fprintf(&details, "Cost $%.4f\n", u.CostUSD)
			}
		}
		if run.MailboxCount > 0 {
			fmt.Fprintf(&details, "%d queued messages\n", run.MailboxCount)
		}
		if len(run.Claims) > 0 {
			fmt.Fprintf(&details, "Claims\n%s\n", truncatePreview(strings.Join(run.Claims, "\n"), 1600))
		}
		if run.Result.Error != "" {
			details.WriteString(truncatePreview(run.Result.Error, 1200) + "\n")
		}
		answer := run.Result.Summary
		if run.Result.Answer != nil {
			answer = *run.Result.Answer
		}
		if answer != "" {
			details.WriteString("\n" + truncatePreview(answer, 4096) + "\n")
		}
		for _, ref := range run.Result.EvidenceRefs[:min(8, len(run.Result.EvidenceRefs))] {
			fmt.Fprintf(&details, "artifact://%s/%s\n", run.ID, ref)
		}
		records = append(records, widgets.ActivityRecord{ID: run.ID, Kind: "agent", Title: title, Status: widgets.ActivityStatus(run.State), StartedAt: run.StartedAt, FinishedAt: run.FinishedAt, Summary: truncatePreview(run.Task.Task, 512), Detail: details.String()})
		active = active || run.State == agentcoord.RunRunning || run.State == agentcoord.RunQueued
	}
	return records, active
}

// Refresh only the inspected page. The presentation epoch keeps late results
// from a previous session out of the current inspector.
func (c *Controller) inspectAgentPage(sess *SessionState, params map[string]any, runs []agentcoord.Run) {
	c.mu.Lock()
	if c.stopInspection != nil {
		c.stopInspection()
	}
	ctx, stop := context.WithTimeout(c.shutdownContext(), 10*time.Minute)
	c.stopInspection = stop
	c.mu.Unlock()
	records, active := inspectAgentRuns(runs)
	epoch := c.app.presentationEpoch.Load()
	c.app.Post(SetActivitiesMsg{Records: records, SessionID: sess.ID, Epoch: epoch, Reveal: len(records) > 0})
	if !active {
		stop()
		return
	}
	go func() {
		defer stop()
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			if c.app.presentationEpoch.Load() != epoch || c.currentSessionState() != sess {
				return
			}
			result, err := sess.ToolRegistry.ExecuteWithContext(builtin.WithUserInitiatedSubagentCommand(ctx), "spawn_subagent", params)
			if err != nil || result == nil || !result.Success || ctx.Err() != nil {
				return
			}
			runs, _ := result.Data["runs"].([]agentcoord.Run)
			records, active := inspectAgentRuns(runs)
			c.app.Post(SetActivitiesMsg{Records: records, SessionID: sess.ID, Epoch: epoch})
			if !active {
				return
			}
		}
	}()
}
