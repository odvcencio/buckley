package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"strings"

	"m31labs.dev/buckley/pkg/acp"
	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/model"
)

func acpHasVisionModel(cfg *config.Config, mgr *model.Manager) bool {
	if mgr == nil {
		return false
	}
	for _, id := range curatedModelIDs(cfg, mgr) {
		if mgr.SupportsVision(id) {
			return true
		}
	}
	return false
}

// Keep the encoded prompt below the transport's 16 MiB line limit. Inspect
// image headers only and never fetch remote URLs supplied by the editor.
func acpPromptParts(blocks []acp.ContentBlock) ([]model.ContentPart, error) {
	const maxBytes = 4 << 20
	var parts []model.ContentPart
	count, total, start := 0, 0, 0
	appendText := func(until int) {
		if text := extractACPPrompt(blocks[start:until]); text != "" {
			parts = append(parts, model.ContentPart{Type: "text", Text: text})
		}
	}
	for i, block := range blocks {
		if block.Type != "image" {
			continue
		}
		count++
		if count > 4 || len(block.Data) > base64.StdEncoding.EncodedLen(maxBytes) {
			return nil, errors.New("ACP accepts up to four images of at most 4 MiB each")
		}
		b, err := base64.StdEncoding.Strict().DecodeString(block.Data)
		if err != nil || len(b) > maxBytes {
			return nil, errors.New("invalid ACP image data")
		}
		total += len(b)
		if total > 8<<20 {
			return nil, errors.New("ACP images exceed 8 MiB")
		}
		cfg, format, err := image.DecodeConfig(bytes.NewReader(b))
		if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 20_000_000/cfg.Height {
			return nil, errors.New("invalid ACP image or more than 20 megapixels")
		}
		mime := strings.ToLower(strings.TrimSpace(block.MimeType))
		if (mime != "image/png" && mime != "image/jpeg" && mime != "image/gif") || mime != "image/"+format {
			return nil, errors.New("invalid ACP image media type")
		}
		appendText(i)
		start = i + 1
		parts = append(parts, model.ContentPart{Type: "image_url", ImageURL: &model.ImageURL{URL: "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(b)}})
	}
	if count > 0 {
		appendText(len(blocks))
	}
	return parts, nil
}
