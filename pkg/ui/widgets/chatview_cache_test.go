package widgets

import (
	"strings"
	"testing"

	"m31labs.dev/fluffyui/backend"
)

func TestChatViewMarkdownCache_HitRetainsOnClearContentAndClone(t *testing.T) {
	c := NewChatView()
	c.SetMemoryBudget(1 << 20)
	c.AddMessage("hello", "user")
	if len(c.mdCache) != 1 {
		t.Fatalf("cache entries = %d, want 1", len(c.mdCache))
	}
	// Poison cached entry: a hit must reuse it verbatim, a miss would overwrite it.
	c.mdCache[0].lines[0].Content = "sentinel-hit"
	origContent := c.mdCache[0].content
	c.ClearContent()
	if len(c.mdCache) != 1 {
		t.Fatalf("ClearContent cleared cache, entries = %d", len(c.mdCache))
	}
	c.AddMessage("hello", "user")
	if len(c.mdCache) != 1 || c.mdCache[0].content != origContent || len(c.mdCache[0].lines) == 0 || c.mdCache[0].lines[0].Content != "sentinel-hit" {
		t.Fatalf("expected cache hit reusing poisoned entry, got %+v", c.mdCache)
	}
	// Returned user lines got a prompt prefix; cached lines must not be mutated.
	for _, line := range c.mdCache[0].lines {
		for _, span := range line.Prefix {
			if strings.Contains(span.Text, "▶") {
				t.Fatal("cached line mutated by user prompt prefix")
			}
		}
	}
}

func TestChatViewMarkdownCache_ClearAndStyleChangeInvalidate(t *testing.T) {
	c := NewChatView()
	c.SetMemoryBudget(1 << 20)
	c.AddMessage("hello", "assistant")
	if len(c.mdCache) != 1 {
		t.Fatalf("cache entries = %d, want 1", len(c.mdCache))
	}
	c.SetStyles(backend.DefaultStyle(), backend.DefaultStyle().Bold(true), backend.DefaultStyle(), backend.DefaultStyle(), backend.DefaultStyle())
	if len(c.mdCache) != 0 || c.mdCacheBytes != 0 {
		t.Fatalf("style change did not invalidate cache: entries=%d bytes=%d", len(c.mdCache), c.mdCacheBytes)
	}
	c.AddMessage("hello", "assistant")
	if len(c.mdCache) != 1 {
		t.Fatalf("cache not repopulated, entries = %d", len(c.mdCache))
	}
	c.Clear()
	if len(c.mdCache) != 0 || c.mdCacheBytes != 0 {
		t.Fatalf("Clear did not invalidate cache: entries=%d bytes=%d", len(c.mdCache), c.mdCacheBytes)
	}
}

func TestChatViewMarkdownCache_BudgetBoundsAndInvalidates(t *testing.T) {
	c := NewChatView()
	c.SetMemoryBudget(4096) // limit = 256 bytes
	c.AddMessage(strings.Repeat("x", 1024), "assistant")
	if len(c.mdCache) != 0 {
		t.Fatalf("oversized entry cached despite budget: entries=%d", len(c.mdCache))
	}
	c.SetMemoryBudget(1 << 20)
	c.AddMessage("hello", "assistant")
	if len(c.mdCache) != 1 {
		t.Fatalf("cache entries = %d, want 1", len(c.mdCache))
	}
	if limit := c.markdownCacheLimit(); limit > 256<<10 || limit != (1<<20)/16 {
		t.Fatalf("cache limit = %d", limit)
	}
	c.SetMemoryBudget(8192)
	if len(c.mdCache) != 0 || c.mdCacheBytes != 0 {
		t.Fatalf("budget change did not invalidate cache: entries=%d bytes=%d", len(c.mdCache), c.mdCacheBytes)
	}
	if limit := c.markdownCacheLimit(); limit != 512 {
		t.Fatalf("cache limit after budget = %d, want 512", limit)
	}
}
