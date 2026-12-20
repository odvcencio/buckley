package model

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestOpenAISetTimeoutConcurrentRequests(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"test","model":"gpt-4.1","choices":[]}`))
	}))
	defer server.Close()

	provider := NewOpenAIProvider("test-key", server.URL, false)
	const workers = 8
	const requestsPerWorker = 20

	var wg sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < requestsPerWorker; i++ {
				if _, err := provider.invoke(context.Background(), ChatRequest{Model: "gpt-4.1"}); err != nil {
					t.Errorf("invoke: %v", err)
					return
				}
			}
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < workers*requestsPerWorker; i++ {
			provider.SetTimeout(time.Duration(i%2) * time.Second)
		}
	}()
	wg.Wait()
}
