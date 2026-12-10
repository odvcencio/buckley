package model

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestRetryConfig_RetryDelay(t *testing.T) {
	config := DefaultRetryConfig()

	tests := []struct {
		name        string
		attempt     int
		lastErr     error
		expectedMin time.Duration
		expectedMax time.Duration
	}{
		{
			name:        "first_retry",
			attempt:     1,
			lastErr:     nil,
			expectedMin: 1 * time.Second,
			expectedMax: 1200 * time.Millisecond,
		},
		{
			name:        "second_retry",
			attempt:     2,
			lastErr:     nil,
			expectedMin: 2 * time.Second,
			expectedMax: 2400 * time.Millisecond,
		},
		{
			name:        "third_retry",
			attempt:     3,
			lastErr:     nil,
			expectedMin: 4 * time.Second,
			expectedMax: 4800 * time.Millisecond,
		},
		{
			name:        "large_attempt_capped",
			attempt:     10,
			lastErr:     nil,
			expectedMin: 30 * time.Second,
			expectedMax: 30 * time.Second,
		},
		{
			name:    "with_retry_after_header",
			attempt: 1,
			lastErr: &APIError{
				StatusCode: 429,
				RetryAfter: 5 * time.Second,
			},
			expectedMin: 5 * time.Second,
			expectedMax: 5 * time.Second,
		},
		{
			name:    "retry_after_honored_beyond_max_backoff",
			attempt: 1,
			lastErr: &APIError{
				StatusCode: 429,
				RetryAfter: 60 * time.Second,
			},
			expectedMin: 60 * time.Second,
			expectedMax: 60 * time.Second,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			delay := config.retryDelay(tt.attempt, tt.lastErr)
			if delay < tt.expectedMin || delay > tt.expectedMax {
				t.Errorf("retryDelay() = %v, want between %v and %v",
					delay, tt.expectedMin, tt.expectedMax)
			}
		})
	}
}

func TestGoogleRetryDelay_ServiceUnavailableBackoff(t *testing.T) {
	config := NewGoogleProvider("test-key", "", false).transport.retryConfigOrDefault()
	for _, tc := range []struct {
		attempt    int
		status     int
		retryAfter time.Duration
		min, max   time.Duration
	}{
		{1, http.StatusServiceUnavailable, 0, 5 * time.Second, 6 * time.Second},
		{2, http.StatusServiceUnavailable, 0, 10 * time.Second, 12 * time.Second},
		{3, http.StatusServiceUnavailable, 0, 20 * time.Second, 24 * time.Second},
		{4, http.StatusServiceUnavailable, 0, 30 * time.Second, 30 * time.Second},
		{1, http.StatusServiceUnavailable, 45 * time.Second, 45 * time.Second, 45 * time.Second},
		{1, http.StatusTooManyRequests, 0, time.Second, 1200 * time.Millisecond},
	} {
		err := fmt.Errorf("provider overloaded: %w", &APIError{StatusCode: tc.status, RetryAfter: tc.retryAfter})
		if got := config.retryDelay(tc.attempt, err); got < tc.min || got > tc.max {
			t.Errorf("status %d attempt %d Retry-After %s: got %v, want [%v, %v]", tc.status, tc.attempt, tc.retryAfter, got, tc.min, tc.max)
		}
	}
}
