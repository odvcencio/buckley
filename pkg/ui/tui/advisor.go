package tui

import (
	"context"
	"fmt"
	"strings"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/agentloop"
)

func (c *Controller) setAdvisor(id string) {
	sess := c.currentSessionState()
	if sess == nil {
		return
	}
	if id == "off" {
		id = ""
	} else if len(strings.Fields(id)) != 1 || len(id) > 256 {
		c.app.AddMessage("Usage: /advisor <model> or /advisor off", "system")
		return
	}
	c.mu.Lock()
	sess.advisorModel = id
	c.mu.Unlock()
	text := "Recovery advisor disabled."
	if id != "" {
		text = "Recovery advisor " + id + " enabled for future turns after two failed tool batches. Limit of one tool-free request and $0.10 per turn."
	}
	c.app.AddMessage(text, "system")
}

func (c *Controller) turnAdvisor(sess *SessionState) agentloop.TurnAdvisor {
	if sess == nil || sess.ToolRegistry == nil {
		return nil
	}
	c.mu.Lock()
	id := sess.advisorModel
	c.mu.Unlock()
	if id == "" {
		return nil
	}
	return func(ctx context.Context, failed []string) (string, error) {
		task := ""
		c.mu.Lock()
		if sess.Conversation != nil {
			messages := sess.Conversation.Messages
			for i := len(messages) - 1; i >= 0; i-- {
				if messages[i].Role == "user" {
					task, _ = messages[i].Content.(string)
					break
				}
			}
		}
		c.mu.Unlock()
		params := map[string]any{"action": "spawn", "model": id, "allowed_tools": []string{}, "max_model_requests": 1, "max_cost_usd": 0.10, "timeout_seconds": 25,
			"initial_task": fmt.Sprintf("Suggest a short recovery step for repeated tool failures (%s). Do not execute anything. User task excerpt: %q", strings.Join(failed, ", "), truncatePreview(task, 1200))}
		result, err := sess.ToolRegistry.ExecuteWithContext(ctx, "spawn_subagent", params)
		if err != nil {
			return "", err
		}
		if result == nil || !result.Success {
			return "", fmt.Errorf("advisor unavailable")
		}
		run, ok := result.Data["run"].(agentcoord.Run)
		if !ok || run.ID == "" {
			return "", fmt.Errorf("advisor has no run ID")
		}
		if !run.State.Terminal() {
			wait, err := sess.ToolRegistry.ExecuteWithContext(ctx, "spawn_subagent", map[string]any{"action": "wait", "id": run.ID, "timeout_seconds": 26})
			if err != nil {
				return "", err
			}
			if wait == nil || !wait.Success {
				return "", fmt.Errorf("advisor wait failed")
			}
			run, _ = wait.Data["run"].(agentcoord.Run)
		}
		if run.State != agentcoord.RunCompleted {
			return "", fmt.Errorf("advisor did not complete")
		}
		return formatConsultationAdvisory(id, run), nil
	}
}
