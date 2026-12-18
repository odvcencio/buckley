package rules

import (
	"sync"
	"testing"
)

func TestCompiledDefaults_SharedBytesAndIndependentPrograms(t *testing.T) {
	const workers = 8
	results := make([]map[string]compiledRuleDomain, workers)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var err error
			results[i], err = loadCompiledDefaults()
			if err != nil {
				t.Errorf("load defaults: %v", err)
			}
		}(i)
	}
	wg.Wait()
	sharedBytes := &compiledDefaultsJSON[0]
	for i := 1; i < workers; i++ {
		if len(results[i]) != len(results[0]) {
			t.Fatalf("concurrent loads differ in domain count: %d != %d", len(results[i]), len(results[0]))
		}
		if &compiledDefaultsJSON[0] != sharedBytes {
			t.Fatal("decompressed archive bytes are not shared")
		}
		if &results[i] == &results[0] {
			t.Fatal("decoded archive maps are shared")
		}
	}

	var domain string
	for domain = range results[0] {
		break
	}
	a, err := results[0][domain].program()
	if err != nil {
		t.Fatal(err)
	}
	b, err := results[1][domain].program()
	if err != nil {
		t.Fatal(err)
	}
	if a == b || a.IR == b.IR {
		t.Fatal("per-engine programs or IR indexes are shared")
	}

	t.Logf("shared decompressed archive retained: %d bytes; concurrent decodes completed", len(compiledDefaultsJSON))
}

func BenchmarkLoadCompiledDefaults(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := loadCompiledDefaults(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCompiledArchiveRetainedBytes(b *testing.B) {
	if _, err := loadCompiledDefaults(); err != nil {
		b.Fatal(err)
	}
	b.ReportMetric(float64(len(compiledDefaultsJSON)), "retained-B")
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := loadCompiledDefaults(); err != nil {
			b.Fatal(err)
		}
	}
}
