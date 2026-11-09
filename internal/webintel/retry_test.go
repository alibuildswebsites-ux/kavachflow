package webintel

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestRetryAtParsesDeltaAndCapsIt(t *testing.T) {
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		value string
		want  time.Duration
	}{
		{value: "17", want: 17 * time.Second},
		{value: "9999999", want: maxRetryAfter},
		{value: "0", want: 0},
		{value: "invalid", want: 0},
	} {
		got := retryAt(test.value, now)
		if test.want == 0 {
			if !got.IsZero() {
				t.Errorf("retryAt(%q) = %s, want zero", test.value, got)
			}
			continue
		}
		if delay := got.Sub(now); delay != test.want {
			t.Errorf("retryAt(%q) delay = %s, want %s", test.value, delay, test.want)
		}
	}
}

func TestRetryAtParsesHTTPDate(t *testing.T) {
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	got := retryAt(now.Add(45*time.Second).Format(http.TimeFormat), now)
	if delay := got.Sub(now); delay != 45*time.Second {
		t.Fatalf("date retry delay = %s, want 45s", delay)
	}
	if got := retryAt(now.Add(-time.Second).Format(http.TimeFormat), now); !got.IsZero() {
		t.Fatalf("past retry date = %s, want zero", got)
	}
}

func TestServicePreservesLongestProviderRetryDelay(t *testing.T) {
	providers := []SearchProvider{
		failingSearchProvider{name: "exa", err: &HTTPStatusError{Provider: "exa", Status: 429, RetryAt: time.Now().Add(2 * time.Minute)}},
		failingSearchProvider{name: "jina", err: &HTTPStatusError{Provider: "jina", Status: 429, RetryAt: time.Now().Add(3 * time.Minute)}},
	}
	_, err := NewService(providers, nil).Search(t.Context(), SearchRequest{Query: "test"})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("error = %v, want ErrUnavailable", err)
	}
	if delay := RetryDelay(err); delay < 2*time.Minute || delay > 3*time.Minute {
		t.Fatalf("retry delay = %s, want around 3m", delay)
	}
}

type failingSearchProvider struct {
	name string
	err  error
}

func (p failingSearchProvider) Name() string { return p.name }
func (p failingSearchProvider) Health(context.Context) ProviderHealth {
	return ProviderHealth{Name: p.name, Kind: ProviderKindSearch, Available: true, Configured: true}
}
func (p failingSearchProvider) Search(context.Context, SearchRequest) (SearchResponse, error) {
	return SearchResponse{}, p.err
}
