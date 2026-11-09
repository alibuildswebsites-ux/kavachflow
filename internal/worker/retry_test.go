package worker

import (
	"fmt"
	"testing"
	"time"

	"google.golang.org/genai"
)

func TestRetryAfterReadsGeminiRetryInfoThroughWrapping(t *testing.T) {
	err := fmt.Errorf("agent request: %w", genai.APIError{Code: 429, Details: []map[string]any{{"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": "17.5s"}}})
	if got := RetryAfter(err); got != 17500*time.Millisecond {
		t.Fatalf("RetryAfter = %s, want 17.5s", got)
	}
}

func TestRetryAfterIgnoresUnrelatedErrors(t *testing.T) {
	if got := RetryAfter(fmt.Errorf("temporary network error")); got != 0 {
		t.Fatalf("RetryAfter = %s, want zero", got)
	}
}
