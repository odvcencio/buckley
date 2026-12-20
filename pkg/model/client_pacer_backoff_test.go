package model

import (
	"fmt"
	"testing"
	"time"
)

func TestFreePacerForModelBoundsModelPacers(t *testing.T) {
	c := &Client{}
	for i := 0; i < 200; i++ {
		c.freePacerForModel(fmt.Sprintf("model-%d:free", i))
	}
	if got := len(c.freePacers); got > maxFreeModelPacers+1 {
		t.Fatalf("free pacer map has %d entries, want at most %d", got, maxFreeModelPacers+1)
	}
}

func TestCalculateBackoffNonPositiveAttemptsValidateInitialInterval(t *testing.T) {
	tests := []struct {
		name    string
		initial time.Duration
		max     time.Duration
		want    time.Duration
	}{
		{name: "negative initial", initial: -time.Second, max: time.Second, want: 0},
		{name: "zero initial", initial: 0, max: time.Second, want: 0},
		{name: "clamp oversized", initial: 3 * time.Second, max: time.Second, want: time.Second},
		{name: "exact normal value", initial: 1500 * time.Millisecond, max: 2 * time.Second, want: 1500 * time.Millisecond},
		{name: "no maximum", initial: 3 * time.Second, want: 3 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &Client{retryConfig: RetryConfig{InitialInterval: tt.initial, MaxInterval: tt.max}}
			for _, attempt := range []int{0, -3} {
				if got := c.calculateBackoff(attempt); got != tt.want {
					t.Errorf("calculateBackoff(%d) = %s, want %s", attempt, got, tt.want)
				}
			}
		})
	}
}
