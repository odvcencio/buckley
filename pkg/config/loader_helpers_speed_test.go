package config

import "testing"

func TestMergeConfigDataDecodesTypedAndPresenceViewsFromNode(t *testing.T) {
	cfg := &Config{}
	cfg.Encoding.UseToon = true
	cfg.Models.Planning = "keep"
	data := []byte("defaults: &shared\n  use_toon: false\nencoding: *shared\nmodels:\n  planning: null")

	if err := mergeConfigData(cfg, data, "test", false); err != nil {
		t.Fatalf("mergeConfigData: %v", err)
	}
	if cfg.Encoding.UseToon {
		t.Fatal("expected aliased explicit false to override true")
	}
	if cfg.Models.Planning != "" {
		t.Fatalf("expected explicit null to decode as zero value, got %q", cfg.Models.Planning)
	}
}

func BenchmarkMergeConfigData(b *testing.B) {
	data := []byte("models:\n  planning: custom\n  reasoning: high\nencoding:\n  use_toon: false")
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if err := mergeConfigData(DefaultConfig(), data, "benchmark", false); err != nil {
			b.Fatal(err)
		}
	}
}
