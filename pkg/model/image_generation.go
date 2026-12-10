package model

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// DefaultImageModel is Google's Nano Banana 3, served by the Gemini API.
const DefaultImageModel = "google/gemini-nano-banana-3"

// ImageRequest asks an image model to generate or edit an image.
type ImageRequest struct {
	Model  string
	Prompt string
	// References are input images (data: URLs or file URIs) to edit or to
	// draw from.
	References []string
	// AspectRatio is "1:1", "16:9", "9:16", "4:3" and so on; empty leaves
	// the model's default.
	AspectRatio string
	// Size is the output resolution: "1K", "2K", "4K" or "8K".
	Size string
	// Effort is the thinking effort: "minimal", "medium" or "high".
	Effort string
}

// GeneratedImage is one image an image model returned.
type GeneratedImage struct {
	MimeType string
	Data     []byte
}

// ImageResponse is an image model's answer: its images, any text it wrote,
// and the usage to price.
type ImageResponse struct {
	Model  string
	Images []GeneratedImage
	Text   string
	Usage  Usage
}

// ImageGenerator is a provider that generates images.
type ImageGenerator interface {
	GenerateImage(ctx context.Context, req ImageRequest) (*ImageResponse, error)
}

// GenerateImage sends req to the provider that serves its model.
func (m *Manager) GenerateImage(ctx context.Context, req ImageRequest) (*ImageResponse, error) {
	if strings.TrimSpace(req.Model) == "" {
		req.Model = DefaultImageModel
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, fmt.Errorf("image generation needs a prompt")
	}
	selected, provider := m.resolveModel(req.Model)
	generator, ok := provider.(ImageGenerator)
	if !ok || provider == nil {
		return nil, fmt.Errorf("no configured provider generates images with %s; set GEMINI_API_KEY for the Gemini API", req.Model)
	}
	req.Model = selected
	return generator.GenerateImage(ctx, req)
}

// googleImageModels are Gemini image models. They are priced and resolvable
// but take no tools, so tool-using roles do not pick them.
var googleImageModels = []ModelInfo{{
	ID:                  DefaultImageModel,
	Name:                "Nano Banana 3",
	ContextLength:       131072,
	MaxCompletionTokens: 65536,
	Pricing:             ModelPricing{Prompt: 1.5, Completion: 7.5, CacheRead: 0.15},
	PricingKnown:        true,
	Architecture:        Architecture{Modality: "text+image->text+image"},
	SupportedParameters: []string{"reasoning"},
}}

type googleImageConfig struct {
	AspectRatio string `json:"aspectRatio,omitempty"`
	ImageSize   string `json:"imageSize,omitempty"`
}

type googleImageRequest struct {
	Contents         []googleContent `json:"contents"`
	GenerationConfig struct {
		ResponseModalities []string              `json:"responseModalities"`
		ImageConfig        *googleImageConfig    `json:"imageConfig,omitempty"`
		ThinkingConfig     *googleThinkingConfig `json:"thinkingConfig,omitempty"`
	} `json:"generationConfig"`
}

// GenerateImage calls generateContent with image output.
func (p *GoogleProvider) GenerateImage(ctx context.Context, req ImageRequest) (*ImageResponse, error) {
	modelName := normalizeModelForProvider(req.Model, "google")
	parts := []googlePart{{Text: req.Prompt}}
	for _, ref := range req.References {
		parts = append(parts, googleImagePart(ref))
	}
	var payload googleImageRequest
	payload.Contents = []googleContent{{Role: "user", Parts: parts}}
	payload.GenerationConfig.ResponseModalities = []string{"TEXT", "IMAGE"}
	if req.AspectRatio != "" || req.Size != "" {
		payload.GenerationConfig.ImageConfig = &googleImageConfig{AspectRatio: req.AspectRatio, ImageSize: strings.ToUpper(req.Size)}
	}
	if effort := strings.ToLower(strings.TrimSpace(req.Effort)); effort != "" {
		payload.GenerationConfig.ThinkingConfig = &googleThinkingConfig{ThinkingLevel: effort}
	}

	endpoint := fmt.Sprintf("%s/models/%s:generateContent", strings.TrimRight(p.baseURL, "/"), url.PathEscape(modelName))
	data, err := p.transport.Do(ctx, p.httpClient, http.MethodPost, endpoint, payload, p.setAuthHeaders)
	if err != nil {
		return nil, err
	}
	var resp googleResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("decode google image response: %w", err)
	}
	if resp.Error != nil {
		return nil, googleInlineAPIError(resp.Error)
	}
	out := &ImageResponse{Model: "google/" + modelName, Usage: resp.toUsage()}
	var text []string
	for _, cand := range resp.Candidates {
		for _, part := range cand.Content.Parts {
			if part.Thought {
				continue
			}
			if part.InlineData != nil && part.InlineData.Data != "" {
				raw, err := base64.StdEncoding.DecodeString(part.InlineData.Data)
				if err != nil {
					return nil, fmt.Errorf("decode generated image: %w", err)
				}
				out.Images = append(out.Images, GeneratedImage{MimeType: part.InlineData.MimeType, Data: raw})
			} else if part.Text != "" {
				text = append(text, part.Text)
			}
		}
	}
	out.Text = strings.Join(text, "\n")
	if len(out.Images) == 0 {
		reason := ""
		if len(resp.Candidates) > 0 {
			reason = resp.Candidates[0].FinishReason
		}
		return out, fmt.Errorf("%s returned no image (finish reason %q): %s", modelName, reason, boundErrorText(out.Text, 512))
	}
	return out, nil
}
