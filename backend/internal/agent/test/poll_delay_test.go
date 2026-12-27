package agent_test

import (
	"testing"
	"time"

	"hiops/internal/agent"
)

func TestPollDelaySpreadsAndBacksOff(t *testing.T) {
	base := 3 * time.Second
	cases := []struct {
		failures int
		rnd      float64
		want     time.Duration
	}{
		{0, 0, 2400 * time.Millisecond},        // 20% early
		{0, 0.5, 3 * time.Second},              // middle of the spread
		{0, 0.999999, 3600 * time.Millisecond}, // almost 20% late
		{1, 0.5, 6 * time.Second},              // doubled after one failure
		{3, 0.5, 24 * time.Second},             // doubled three times
		{9, 0.5, 30 * time.Second},             // capped at 30 seconds
		{9, 0, 24 * time.Second},               // the cap is spread too
	}
	for _, c := range cases {
		got := agent.PollDelay(base, c.failures, c.rnd)
		if diff := got - c.want; diff < -time.Millisecond || diff > time.Millisecond {
			t.Fatalf("PollDelay(%v, %d, %v) = %v, want %v", base, c.failures, c.rnd, got, c.want)
		}
	}
}
