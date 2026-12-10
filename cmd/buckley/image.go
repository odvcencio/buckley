package main

import (
	"context"
	"encoding/base64"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/model"
)

// runImageCommand generates or edits an image with Nano Banana 3 through the
// Gemini API and writes it to disk.
func runImageCommand(args []string) error {
	fs := flag.NewFlagSet("image", flag.ContinueOnError)
	output := fs.String("o", "image.png", "Output path; more images get -2, -3 suffixes")
	modelID := fs.String("model", model.DefaultImageModel, "Image model")
	aspect := fs.String("aspect", "", "Aspect ratio, such as 1:1, 16:9 or 9:16")
	size := fs.String("size", "", "Resolution: 1K, 2K, 4K or 8K")
	effort := fs.String("effort", "", "Thinking effort: minimal, medium or high")
	timeout := fs.Duration("timeout", 5*time.Minute, "Request timeout")
	var refs stringListFlag
	fs.Var(&refs, "ref", "Reference image to edit or draw from (repeatable)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	prompt := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if prompt == "" {
		return fmt.Errorf("usage: buckley image [flags] <prompt>")
	}

	references := make([]string, 0, len(refs))
	for _, path := range refs {
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read reference image: %w", err)
		}
		references = append(references, "data:"+http.DetectContentType(data)+";base64,"+base64.StdEncoding.EncodeToString(data))
	}

	cfg, err := loadConfiguredConfig()
	if err != nil {
		return err
	}
	mgr, err := model.NewManager(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	resp, err := mgr.GenerateImage(ctx, model.ImageRequest{
		Model: *modelID, Prompt: prompt, References: references,
		AspectRatio: *aspect, Size: *size, Effort: *effort,
	})
	if err != nil {
		return err
	}

	for i, image := range resp.Images {
		path := imageOutputPath(*output, i, image.MimeType)
		if dir := filepath.Dir(path); dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
		}
		if err := os.WriteFile(path, image.Data, 0o644); err != nil {
			return fmt.Errorf("write image: %w", err)
		}
		fmt.Println(path)
	}
	if resp.Text != "" {
		fmt.Fprintln(os.Stderr, resp.Text)
	}
	if cost, err := mgr.CalculateCost(resp.Model, resp.Usage); err == nil {
		fmt.Fprintf(os.Stderr, "%s: %d input, %d output tokens, $%.4f\n", resp.Model, resp.Usage.PromptTokens, resp.Usage.CompletionTokens, cost)
	}
	return nil
}

// imageOutputPath numbers images after the first and gives each the
// extension of its type.
func imageOutputPath(output string, index int, mimeType string) string {
	ext := filepath.Ext(output)
	base := strings.TrimSuffix(output, ext)
	// The model picks the format (often JPEG), so the extension follows it.
	if want, ok := imageExtensions[mimeType]; ok && !strings.EqualFold(ext, want) && !(want == ".jpg" && strings.EqualFold(ext, ".jpeg")) {
		ext = want
	}
	if index > 0 {
		base = fmt.Sprintf("%s-%d", base, index+1)
	}
	return base + ext
}

var imageExtensions = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp", "image/gif": ".gif"}
