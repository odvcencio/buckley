package main

import "testing"

func TestImageOutputPath(t *testing.T) {
	tests := []struct {
		output, mimeType string
		index            int
		want             string
	}{
		{"out.png", "image/png", 0, "out.png"},
		{"out.png", "image/jpeg", 0, "out.jpg"},
		{"out", "image/png", 1, "out-2.png"},
		{"dir/banner.jpg", "image/jpeg", 2, "dir/banner-3.jpg"},
	}
	for _, tt := range tests {
		if got := imageOutputPath(tt.output, tt.index, tt.mimeType); got != tt.want {
			t.Errorf("imageOutputPath(%q, %d, %q) = %q, want %q", tt.output, tt.index, tt.mimeType, got, tt.want)
		}
	}
}
