package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/buckley/pkg/diffsignal"
	"m31labs.dev/buckley/pkg/model"
)

func asideRequest(modelID, question string, history []conversation.Message) model.ChatRequest {
	recent := make([]model.Message, 0, 6)
	for i := len(history) - 1; i >= 0 && len(recent) < 6; i-- {
		msg := history[i]
		if msg.Role != "user" && msg.Role != "assistant" {
			continue
		}
		if text, ok := msg.Content.(string); ok && text != "" {
			recent = append(recent, model.Message{Role: msg.Role, Content: truncatePreview(text, 1200)})
		}
	}
	messages := []model.Message{{Role: "system", Content: "Answer the side question concisely using recent conversation only. You have no tools. Do not claim to have performed any actions."}}
	for i := len(recent) - 1; i >= 0; i-- {
		messages = append(messages, recent[i])
	}
	messages = append(messages, model.Message{Role: "user", Content: question})
	return model.ChatRequest{Model: modelID, Messages: messages, MaxTokens: 768}
}

func (c *Controller) handleAside(question string) {
	sess := c.currentSessionState()
	if question == "" || len(question) > 4096 {
		c.app.AddMessage("Usage: /btw <question up to 4096 bytes>", "system")
		return
	}
	if sess == nil || sess.Conversation == nil || c.modelMgr == nil {
		c.app.AddMessage("No active model for side questions.", "system")
		return
	}
	c.mu.Lock()
	if sess.asideRunning {
		c.mu.Unlock()
		c.app.AddMessage("A side question is already running.", "system")
		return
	}
	sess.asideRunning = true
	req := asideRequest(c.resolveExecutionModel(), question, sess.Conversation.Messages)
	c.mu.Unlock()
	epoch := c.app.presentationEpoch.Load()
	go func() {
		defer func() { c.mu.Lock(); sess.asideRunning = false; c.mu.Unlock() }()
		ctx, cancel := context.WithTimeout(c.shutdownContext(), 45*time.Second)
		defer cancel()
		resp, err := c.modelMgr.ChatCompletion(ctx, req)
		if c.shutdownContext().Err() != nil {
			return
		}
		answer := "No answer returned."
		if err != nil {
			answer = fmt.Sprintf("Side question failed: %v", err)
		} else if resp != nil && len(resp.Choices) > 0 {
			answer = strings.TrimSpace(model.ExtractTextContentOrEmpty(resp.Choices[0].Message.Content))
		}
		c.app.Post(AddMessageMsg{SessionID: sess.ID, Epoch: epoch, Content: "**Aside**  " + question + "\n\n" + answer, Source: "system"})
	}()
}

func (c *Controller) handleAnnotation(raw string) {
	sess := c.currentSessionState()
	if sess == nil {
		return
	}
	if raw == "clear" {
		sess.reviewNotes = nil
		c.app.AddMessage("Review notes cleared.", "system")
		return
	}
	if raw == "" {
		notes := sess.reviewNotes.Prompt(nil)
		if notes == "" {
			notes = "Use /annotate path:line:note to flag an added line for /review."
		}
		c.app.AddMessage(notes, "system")
		return
	}
	notes := sess.reviewNotes
	if err := notes.Set(raw); err != nil {
		c.app.AddMessage(err.Error(), "system")
		return
	}
	diff, err := c.getGitDiff()
	if err == nil {
		err = notes.Validate(shapeDiff(diff, diffsignal.ReviewDiffBudget))
	}
	if err != nil {
		c.app.AddMessage(err.Error(), "system")
		return
	}
	sess.reviewNotes = notes
	c.app.AddMessage("Note saved for /review. Use /annotate clear to remove the session's notes.", "system")
}
