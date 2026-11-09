package queue

import (
	"testing"
	"time"
)

func TestPendingRetryDelayGrowsAndCaps(t *testing.T) {
	base := time.Minute
	first := pendingRetryDelay(base, 1, "event-1")
	second := pendingRetryDelay(base, 2, "event-1")
	third := pendingRetryDelay(base, 3, "event-1")
	if first < base || second <= first || third <= second {
		t.Fatalf("retry delays are not increasing: %s, %s, %s", first, second, third)
	}
	if got := pendingRetryDelay(base, 100, "event-1"); got > 30*time.Minute {
		t.Fatalf("retry delay exceeded cap: %s", got)
	}
	if pendingRetryDelay(base, 2, "event-a") == pendingRetryDelay(base, 2, "event-b") {
		t.Fatal("event-specific jitter was not applied")
	}
}
