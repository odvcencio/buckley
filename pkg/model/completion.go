package model

import "strings"

// IsTruncatedFinishReason reports provider finish reasons that mean the
// returned message is incomplete rather than a conclusive assistant answer.
func IsTruncatedFinishReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "length", "max_tokens", "max_output_tokens", "incomplete":
		return true
	default:
		return false
	}
}

// ReasoningText returns the readable reasoning a message carries: its
// reasoning text, or else the text and summaries of its reasoning details.
// Encrypted reasoning is not readable and is skipped.
func ReasoningText(msg Message) string {
	if text := strings.TrimSpace(msg.Reasoning); text != "" {
		return text
	}
	var parts []string
	for _, detail := range msg.ReasoningDetails {
		for _, text := range []string{detail.Text, detail.Summary} {
			if text = strings.TrimSpace(text); text != "" {
				parts = append(parts, text)
			}
		}
	}
	return strings.Join(parts, "\n\n")
}
