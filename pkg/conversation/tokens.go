package conversation

import (
	"sync"

	"github.com/pkoukk/tiktoken-go"
)

var (
	// tokenEncoder is the global tiktoken encoder
	tokenEncoder *tiktoken.Tiktoken
	encoderOnce  sync.Once
	encoderErr   error
)

// initTokenEncoder initializes the tiktoken encoder (lazy initialization)
func initTokenEncoder() error {
	encoderOnce.Do(func() {
		// Use cl100k_base encoding (GPT-4, GPT-3.5-turbo, text-embedding-ada-002)
		tokenEncoder, encoderErr = tiktoken.GetEncoding("cl100k_base")
	})
	return encoderErr
}

// CountTokens counts the number of tokens in a text using tiktoken
func CountTokens(text string) int {
	if text == "" {
		return 0
	}
	if err := initTokenEncoder(); err != nil {
		// Fallback to estimation if tiktoken fails
		return estimateTokens(text)
	}

	tokens := tokenEncoder.Encode(text, nil, nil)
	return len(tokens)
}

func countTextTokens(text string, useEncoder bool) int {
	if text == "" {
		return 0
	}
	if !useEncoder {
		return estimateTokens(text)
	}
	return len(tokenEncoder.Encode(text, nil, nil))
}

func countMessagePayloadTokens(msg Message, useEncoder bool) int {
	total := countTextTokens(GetContentAsString(msg.Content), useEncoder)

	if msg.Name != "" {
		total += countTextTokens(msg.Name, useEncoder)
	}
	if msg.ToolCallID != "" {
		total += countTextTokens(msg.ToolCallID, useEncoder)
	}
	if msg.Reasoning != "" {
		total += countTextTokens(msg.Reasoning, useEncoder)
	} else if len(msg.ReasoningDetails) > 0 {
		for _, detail := range msg.ReasoningDetails {
			total += countTextTokens(detail.Text, useEncoder)
			total += countTextTokens(detail.Summary, useEncoder)
		}
	}
	for _, tc := range msg.ToolCalls {
		total += 4 // per-tool-call JSON framing overhead
		total += countTextTokens(tc.ID, useEncoder)
		total += countTextTokens(tc.Type, useEncoder)
		total += countTextTokens(tc.Function.Name, useEncoder)
		total += countTextTokens(tc.Function.Arguments, useEncoder)
	}
	return total
}

// CountTokensForMessages counts tokens for a list of messages.
// This accounts for message formatting overhead, plain/multimodal text content,
// tool call declarations, tool metadata, and reasoning content.
func CountTokensForMessages(messages []Message) int {
	useEncoder := initTokenEncoder() == nil

	// Overall message-list framing (2 tokens) + per-message framing (4 tokens).
	// Both the tiktoken path and the offline fallback use the same envelope so
	// offline/sandbox accounting remains comparable to a network-enabled run.
	total := 2
	for _, msg := range messages {
		total += 4
		total += countTextTokens(msg.Role, useEncoder)
		total += countMessagePayloadTokens(msg, useEncoder)
	}

	return total
}

// UpdateMessageTokens updates the token count for a message
func UpdateMessageTokens(msg *Message) {
	if msg == nil {
		return
	}
	useEncoder := initTokenEncoder() == nil
	msg.Tokens = countMessagePayloadTokens(*msg, useEncoder)
}

// UpdateAllTokens updates token counts for all messages in a conversation
func (c *Conversation) UpdateAllTokens() {
	useEncoder := initTokenEncoder() == nil
	total := 0
	for i := range c.Messages {
		c.Messages[i].Tokens = countMessagePayloadTokens(c.Messages[i], useEncoder)
		total += c.Messages[i].Tokens
	}
	c.TokenCount = total
}

// GetAccurateTokenCount returns an accurate token count for the conversation
// This includes message formatting overhead
func (c *Conversation) GetAccurateTokenCount() int {
	return CountTokensForMessages(c.Messages)
}
